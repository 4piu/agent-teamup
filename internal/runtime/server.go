//go:build linux

package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/httpapi"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/storage"
)

const (
	DefaultIdleGrace           = 30 * time.Second
	DefaultEffectDrain         = 3 * time.Second
	DefaultChildShutdownBudget = 4 * time.Second
	defaultStreamDrainWait     = 250 * time.Millisecond
)

const (
	childMarkerEnvironment    = "TEAMUP_INTERNAL_SERVER_CHILD"
	childRootEnvironment      = "TEAMUP_INTERNAL_PROJECT_ROOT"
	childProjectEnvironment   = "TEAMUP_INTERNAL_PROJECT_ID"
	childNonceEnvironment     = "TEAMUP_INTERNAL_INSTANCE_NONCE"
	childSocketEnvironment    = "TEAMUP_INTERNAL_SOCKET_PATH"
	childLockEnvironment      = "TEAMUP_INTERNAL_LOCK_PATH"
	childDescEnvironment      = "TEAMUP_INTERNAL_DESCRIPTOR_PATH"
	childManualEnvironment    = "TEAMUP_INTERNAL_MANUAL_HOLD"
	childIdleEnvironment      = "TEAMUP_INTERNAL_IDLE_GRACE"
	childHandshakeEnvironment = "TEAMUP_INTERNAL_HANDSHAKE_FD"
)

type healthDocument struct {
	ProtocolVersion int    `json:"protocol_version"`
	ProjectID       string `json:"project_id"`
	InstanceNonce   string `json:"instance_nonce"`
	State           string `json:"state"`
	ManualHold      bool   `json:"manual_hold"`
	PresenceDemand  bool   `json:"presence_demand"`
}

type childServer struct {
	projectRoot    string
	projectID      string
	nonce          string
	socketPath     string
	lockPath       string
	descriptorPath string
	idleGrace      time.Duration

	mu                   sync.Mutex
	manual               bool
	realDemand           bool
	fixtureDemand        bool
	state                string
	idle                 *time.Timer
	idleDeadline         time.Time
	idleGeneration       uint64
	idleFire             chan uint64
	stop                 chan stopRequest
	repository           *chat.Repository
	plugins              *plugins.ProjectRepository
	pluginHost           *plugins.Host
	api                  *httpapi.Server
	agentBootstrap       httpapi.AgentBootstrapPolicy
	store                *storage.Store
	reapInterval         time.Duration
	effectDrain          time.Duration
	shutdownBudget       time.Duration
	serviceSessionConfig session.Config
	drainOnce            sync.Once
	drainStarted         time.Time
	draining             bool
}

type stopRequest struct {
	external    bool
	unpublished bool
}

// RunServerChild runs the hidden server process using protected inherited
// environment. It is not a general daemon command.
func RunServerChild() error {
	if os.Getenv(childMarkerEnvironment) != "1" {
		return errors.New("internal server child marker is missing")
	}
	idleGrace, err := time.ParseDuration(os.Getenv(childIdleEnvironment))
	if err != nil || idleGrace <= 0 {
		return errors.New("invalid internal idle grace")
	}
	server := &childServer{
		projectRoot:    os.Getenv(childRootEnvironment),
		projectID:      os.Getenv(childProjectEnvironment),
		nonce:          os.Getenv(childNonceEnvironment),
		socketPath:     os.Getenv(childSocketEnvironment),
		lockPath:       os.Getenv(childLockEnvironment),
		descriptorPath: os.Getenv(childDescEnvironment),
		idleGrace:      idleGrace,
		manual:         os.Getenv(childManualEnvironment) == "1",
		state:          "starting",
		idleFire:       make(chan uint64, 1),
		stop:           make(chan stopRequest, 1),
		effectDrain:    DefaultEffectDrain,
		shutdownBudget: DefaultChildShutdownBudget,
	}
	if os.Getenv("TEAMUP_ENABLE_TEST_COMMANDS") == "1" {
		server.effectDrain = testDurationEnvironment("TEAMUP_TEST_EFFECT_DRAIN", server.effectDrain)
		server.shutdownBudget = testDurationEnvironment("TEAMUP_TEST_SHUTDOWN_BUDGET", server.shutdownBudget)
	}
	server.serviceSessionConfig, err = testServiceSessionConfig()
	if err != nil {
		return err
	}
	if server.projectRoot == "" || server.projectID == "" || server.nonce == "" || server.socketPath == "" || server.lockPath == "" || server.descriptorPath == "" {
		return errors.New("incomplete internal server environment")
	}
	if _, err := selectedCoreExecutable(server.projectRoot); err != nil {
		return fmt.Errorf("server child executable selection: %w", err)
	}
	handshakeFD, err := strconv.Atoi(os.Getenv(childHandshakeEnvironment))
	if err != nil || handshakeFD < 3 {
		return errors.New("invalid internal publication handshake")
	}
	handshake := os.NewFile(uintptr(handshakeFD), "publication-handshake")
	if handshake == nil {
		return errors.New("missing internal publication handshake")
	}
	defer handshake.Close()
	return server.run(handshake)
}

func (server *childServer) run(handshake *os.File) (runErr error) {
	if err := server.initializeDomain(); err != nil {
		return err
	}
	defer server.store.Close()
	domainFinalized := false
	defer func() {
		if domainFinalized {
			return
		}
		server.beginDrain()
		shutdownContext, cancel := context.WithDeadline(context.Background(), server.shutdownDeadline())
		defer cancel()
		runErr = errors.Join(runErr, server.shutdownDomain(shutdownContext))
	}()

	oldUmask := syscall.Umask(0o077)
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: server.socketPath, Net: "unix"})
	syscall.Umask(oldUmask)
	if err != nil {
		return fmt.Errorf("listen on project socket: %w", err)
	}
	defer listener.Close()

	server.mu.Lock()
	server.resetIdleLocked()
	server.mu.Unlock()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", server.health)
	mux.HandleFunc("GET /health/live", server.healthLive)
	mux.HandleFunc("GET /health/ready", server.healthReady)
	mux.HandleFunc("POST /control/manual-hold", server.manualHold)
	mux.HandleFunc("POST /control/shutdown", server.shutdown)
	if os.Getenv("TEAMUP_ENABLE_TEST_COMMANDS") == "1" {
		mux.HandleFunc("POST /_test/presence", server.testPresence)
	}
	policy := server.agentBootstrap
	if policy == nil {
		policy = httpapi.DenyAgentBootstrap{}
	}
	if os.Getenv("TEAMUP_ENABLE_TEST_COMMANDS") == "1" {
		policy = fixtureBootstrapPolicy{production: policy}
	}
	api, err := httpapi.New(httpapi.Config{
		Repository: server.repository, AgentBootstrap: policy,
		PluginAdministration:  server.pluginHost,
		ServiceDirectory:      server.pluginHost,
		ServiceAuthentication: server.plugins,
		ServiceCommands:       server.pluginHost,
		ChannelDeleteBarrier:  server.pluginHost.PrepareChannelDelete,
		Ready:                 server.isReady, OnPresenceChanged: server.refreshDemand,
	})
	if err != nil {
		return err
	}
	server.api = api
	api.Register(mux)
	httpServer := &http.Server{Handler: mux, ReadHeaderTimeout: 2 * time.Second}
	serveResult := make(chan error, 1)
	go func() { serveResult <- httpServer.Serve(&verifiedListener{UnixListener: listener}) }()
	go func() {
		var confirmation [1]byte
		_, readErr := io.ReadFull(handshake, confirmation[:])
		if readErr != nil || confirmation[0] != 1 {
			select {
			case server.stop <- stopRequest{unpublished: true}:
			default:
			}
			return
		}
		server.setState("ready")
		if server.pluginHost != nil {
			go server.pluginHost.StartAutomatic(context.Background())
		}
	}()
	signalContext, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopSignals()
	reaper := time.NewTicker(server.reapInterval)
	defer reaper.Stop()

	stopRequest := stopRequest{}
waitForStop:
	for {
		select {
		case stopRequest = <-server.stop:
			break waitForStop
		case generation := <-server.idleFire:
			idleStop, err := server.beginIdleDrain(generation)
			if err != nil {
				server.beginDrain()
				break waitForStop
			}
			if idleStop {
				break waitForStop
			}
		case <-reaper.C:
			if _, err := server.repository.ReapExpiredSessions(context.Background()); err != nil {
				server.beginDrain()
				break waitForStop
			}
			if server.pluginHost != nil {
				if err := server.pluginHost.ReapExpired(context.Background()); err != nil {
					server.beginDrain()
					break waitForStop
				}
			} else if err := server.plugins.ReapExpiredServiceSessions(context.Background()); err != nil {
				server.beginDrain()
				break waitForStop
			}
			server.refreshDemand()
		case <-signalContext.Done():
			break waitForStop
		case err := <-serveResult:
			if !errors.Is(err, http.ErrServerClosed) {
				return err
			}
			return nil
		}
	}

	// Domain and live drain begins before any lifecycle-lock wait. The Unix
	// listener stays available for authenticated delivery finishes until the
	// effect deadline or the final executing delivery commits.
	server.beginDrain()
	drainErr := server.completeDomainDrain()
	domainFinalized = true
	if stopRequest.external || stopRequest.unpublished {
		if stopRequest.external && os.Getenv("TEAMUP_ENABLE_TEST_COMMANDS") == "1" {
			if delay, err := time.ParseDuration(os.Getenv("TEAMUP_TEST_SHUTDOWN_DELAY")); err == nil && delay > 0 {
				if remaining := time.Until(server.shutdownDeadline()); delay > remaining {
					delay = remaining
				}
				if delay > 0 {
					time.Sleep(delay)
				}
			}
		}
		return errors.Join(drainErr, server.shutdownHTTP(httpServer))
	}

	type lockResult struct {
		lock *localruntime.LifecycleLock
		err  error
	}
	lockContext, cancelLock := context.WithDeadline(context.Background(), server.shutdownDeadline())
	result := make(chan lockResult, 1)
	go func() {
		lock, err := localruntime.AcquireLifecycleLock(lockContext, server.lockPath)
		result <- lockResult{lock: lock, err: err}
	}()
	var acquired lockResult
	select {
	case acquired = <-result:
	case pendingStop := <-server.stop:
		if !pendingStop.external {
			acquired = <-result
			break
		}
		cancelLock()
		acquired = <-result
		if acquired.lock == nil {
			return errors.Join(drainErr, server.shutdownHTTP(httpServer))
		}
	}
	cancelLock()
	if acquired.err != nil {
		return errors.Join(drainErr, acquired.err, server.shutdownHTTP(httpServer))
	}
	lock := acquired.lock
	defer lock.Release()
	descriptor, err := localruntime.ReadDescriptor(server.descriptorPath)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOENT) {
		return errors.Join(drainErr, server.shutdownHTTP(httpServer))
	}
	if err != nil || descriptor.PID != os.Getpid() || descriptor.InstanceNonce != server.nonce {
		return errors.New("runtime descriptor no longer identifies server child")
	}
	activator, err := localruntime.NewActivator(localruntime.Paths{
		ProjectID:      server.projectID,
		RuntimeDir:     filepathDir(server.descriptorPath),
		LifecycleLock:  server.lockPath,
		DescriptorPath: server.descriptorPath,
		SocketPath:     server.socketPath,
	}, lock)
	if err != nil {
		return err
	}
	descriptor.State = localruntime.StateStopping
	if err := activator.Publish(descriptor); err != nil {
		return err
	}
	shutdownErr := server.shutdownHTTP(httpServer)
	cleanupErr := cleanupPublishedFiles(server.socketPath, server.descriptorPath)
	return errors.Join(drainErr, shutdownErr, cleanupErr)
}

func (server *childServer) beginDrain() {
	server.drainOnce.Do(func() {
		server.mu.Lock()
		server.drainStarted = time.Now()
		server.draining = true
		server.mu.Unlock()
		if server.repository != nil {
			server.repository.BeginDrain()
		}
		if server.pluginHost != nil {
			server.pluginHost.BeginDrain()
		} else if server.plugins != nil {
			server.plugins.BeginDrain()
		}
		server.setState("stopping")
	})
}

func (server *childServer) shutdownDeadline() time.Time {
	server.mu.Lock()
	started := server.drainStarted
	budget := server.shutdownBudget
	server.mu.Unlock()
	if started.IsZero() {
		started = time.Now()
	}
	return started.Add(budget)
}

func (server *childServer) completeDomainDrain() error {
	server.beginDrain()
	totalDeadline := server.shutdownDeadline()
	streamDeadline := time.Now().Add(defaultStreamDrainWait)
	if streamDeadline.After(totalDeadline) {
		streamDeadline = totalDeadline
	}
	if server.api != nil {
		streamContext, cancel := context.WithDeadline(context.Background(), streamDeadline)
		_ = server.api.WaitStreams(streamContext)
		cancel()
	}
	effectDeadline := time.Now().Add(server.effectDrain)
	if effectDeadline.After(totalDeadline) {
		effectDeadline = totalDeadline
	}
	effectContext, cancelEffect := context.WithDeadline(context.Background(), effectDeadline)
	waitErr := server.repository.WaitForNoExecuting(effectContext)
	cancelEffect()
	if errors.Is(waitErr, context.DeadlineExceeded) || errors.Is(waitErr, context.Canceled) {
		waitErr = nil
	}
	finalContext, cancelFinal := context.WithDeadline(context.Background(), totalDeadline)
	shutdownErr := server.shutdownDomain(finalContext)
	cancelFinal()
	return errors.Join(waitErr, shutdownErr)
}

func (server *childServer) shutdownHTTP(httpServer *http.Server) error {
	ctx, cancel := context.WithDeadline(context.Background(), server.shutdownDeadline())
	defer cancel()
	return httpServer.Shutdown(ctx)
}

func (server *childServer) initializeDomain() error {
	paths, err := localruntime.ResolvePaths(server.projectRoot, server.projectID)
	if err != nil {
		return fmt.Errorf("resolve chat paths: %w", err)
	}
	if paths.SocketPath != server.socketPath || paths.LifecycleLock != server.lockPath || paths.DescriptorPath != server.descriptorPath {
		return errors.New("internal server paths do not match resolved project paths")
	}
	config, err := readConfig(filepath.Join(paths.ConfigDir, "config.json"))
	if err != nil {
		return fmt.Errorf("read project config: %w", err)
	}
	store, err := storage.Open(server.projectID, filepath.Join(paths.DataDir, "room.sqlite3"))
	if err != nil {
		return fmt.Errorf("open project chat database: %w", err)
	}
	manager, err := session.NewManager(server.nonce, session.Config{})
	if err != nil {
		_ = store.Close()
		return fmt.Errorf("create logical-session manager: %w", err)
	}
	repository, err := chat.New(context.Background(), store, manager, chat.Config{
		SendWaitTimeout: time.Duration(config.SendWaitTimeoutMS) * time.Millisecond,
		Settings:        config.Settings,
	})
	if err != nil {
		_ = store.Close()
		return fmt.Errorf("create chat repository: %w", err)
	}
	if _, err := repository.BootstrapProject(context.Background(), "Owner", ""); err != nil {
		_ = store.Close()
		return fmt.Errorf("bootstrap project chat: %w", err)
	}
	registry, err := plugins.NewProjectRegistry(server.projectRoot, plugins.NewProjectReferenceChecker(server.projectRoot, server.projectID))
	if err != nil {
		_ = store.Close()
		return fmt.Errorf("open project plugin selection: %w", err)
	}
	var serviceSessions *session.Manager
	if server.serviceSessionConfig.LeaseDuration != 0 {
		serviceSessions, err = session.NewManager(manager.ServerInstanceID(), server.serviceSessionConfig)
		if err != nil {
			_ = store.Close()
			return fmt.Errorf("create test service-session manager: %w", err)
		}
	}
	pluginRepository, err := plugins.NewProjectRepository(store, registry, manager.ServerInstanceID(), plugins.ProjectRepositoryConfig{
		OnDurableEventCommitted: repository.NotifyDurableEventCommitted,
		ServiceSessionManager:   serviceSessions,
		Settings:                config.Settings,
	})
	if err != nil {
		_ = store.Close()
		return fmt.Errorf("create project plugin repository: %w", err)
	}
	pluginHost, err := plugins.NewHost(pluginRepository, plugins.HostConfig{
		ProjectID: server.projectID, SocketPath: server.socketPath,
	})
	if err != nil {
		_ = store.Close()
		return fmt.Errorf("create project plugin host: %w", err)
	}
	server.store = store
	server.repository = repository
	server.plugins = pluginRepository
	server.pluginHost = pluginHost
	server.agentBootstrap = projectAgentBootstrapPolicy{plugins: pluginRepository}
	server.reapInterval = manager.ReapInterval()
	server.refreshDemand()
	return nil
}

func (server *childServer) shutdownDomain(ctx context.Context) error {
	if server.repository == nil {
		return nil
	}
	var pluginErr error
	if server.pluginHost != nil {
		pluginErr = server.pluginHost.Shutdown(ctx)
	} else if server.plugins != nil {
		pluginErr = server.plugins.ShutdownServiceSessions(ctx)
	}
	return errors.Join(pluginErr, server.repository.ShutdownSessions(ctx))
}

func testDurationEnvironment(name string, fallback time.Duration) time.Duration {
	value, err := time.ParseDuration(os.Getenv(name))
	if err != nil || value <= 0 {
		return fallback
	}
	return value
}

func testServiceSessionConfig() (session.Config, error) {
	if os.Getenv("TEAMUP_ENABLE_TEST_COMMANDS") != "1" {
		return session.Config{}, nil
	}
	names := []string{"TEAMUP_TEST_SERVICE_LEASE", "TEAMUP_TEST_SERVICE_HEARTBEAT", "TEAMUP_TEST_SERVICE_REAP"}
	values := make([]time.Duration, len(names))
	configured := 0
	for _, name := range names {
		if os.Getenv(name) != "" {
			configured++
		}
	}
	if configured == 0 {
		return session.Config{}, nil
	}
	if configured != len(names) {
		return session.Config{}, errors.New("all TEAMUP_TEST_SERVICE_* durations must be provided together")
	}
	for index, name := range names {
		text := os.Getenv(name)
		value, err := time.ParseDuration(text)
		if err != nil || value < 10*time.Millisecond || value > 5*time.Minute {
			return session.Config{}, fmt.Errorf("%s must be between 10ms and 5m", name)
		}
		values[index] = value
	}
	if values[1] >= values[0] {
		return session.Config{}, errors.New("TEAMUP_TEST_SERVICE_HEARTBEAT must be shorter than TEAMUP_TEST_SERVICE_LEASE")
	}
	return session.Config{LeaseDuration: values[0], HeartbeatRecommendation: values[1], ReapInterval: values[2]}, nil
}

func (server *childServer) health(writer http.ResponseWriter, request *http.Request) {
	server.mu.Lock()
	document := healthDocument{
		ProtocolVersion: localruntime.ProtocolVersion,
		ProjectID:       server.projectID,
		InstanceNonce:   server.nonce,
		State:           server.state,
		ManualHold:      server.manual,
		PresenceDemand:  server.effectiveDemandLocked(),
	}
	server.mu.Unlock()
	writeJSON(writer, document)
}

func (server *childServer) healthLive(writer http.ResponseWriter, _ *http.Request) {
	writeJSON(writer, map[string]bool{"live": true})
}

func (server *childServer) healthReady(writer http.ResponseWriter, _ *http.Request) {
	ready := server.isReady()
	status := http.StatusOK
	if !ready {
		status = http.StatusServiceUnavailable
	}
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(status)
	_ = json.NewEncoder(writer).Encode(map[string]bool{"ready": ready})
}

func (server *childServer) manualHold(writer http.ResponseWriter, request *http.Request) {
	admit := func() {
		server.mu.Lock()
		defer server.mu.Unlock()
		server.manual = true
		server.resetIdleLocked()
	}
	if server.repository != nil {
		if err := server.repository.AdmitRuntimeHold(admit); err != nil {
			http.Error(writer, "server is stopping", http.StatusServiceUnavailable)
			return
		}
	} else {
		server.mu.Lock()
		if server.draining {
			server.mu.Unlock()
			http.Error(writer, "server is stopping", http.StatusServiceUnavailable)
			return
		}
		server.manual = true
		server.resetIdleLocked()
		server.mu.Unlock()
	}
	server.publishRuntime()
	writeJSON(writer, map[string]bool{"manual_hold": true})
}

func (server *childServer) shutdown(writer http.ResponseWriter, request *http.Request) {
	external := request.Header.Get("X-Teamup-Lifecycle-Lock") == "held"
	server.beginDrain()
	writeJSON(writer, map[string]string{"state": "stopping"})
	select {
	case server.stop <- stopRequest{external: external}:
	default:
	}
}

func (server *childServer) testPresence(writer http.ResponseWriter, request *http.Request) {
	active, err := strconv.ParseBool(request.URL.Query().Get("active"))
	if err != nil {
		http.Error(writer, "invalid active value", http.StatusBadRequest)
		return
	}
	admit := func() {
		server.mu.Lock()
		defer server.mu.Unlock()
		server.fixtureDemand = active
		server.resetIdleLocked()
	}
	if server.repository != nil {
		if err := server.repository.AdmitRuntimeHold(admit); err != nil {
			http.Error(writer, "server is stopping", http.StatusServiceUnavailable)
			return
		}
	} else {
		admit()
	}
	server.publishRuntime()
	writeJSON(writer, map[string]bool{"presence_demand": active})
}

func (server *childServer) resetIdleLocked() {
	shouldIdle := !server.manual && !server.effectiveDemandLocked()
	if shouldIdle && server.idle != nil {
		return // An unchanged absence does not restart its grace period.
	}
	if !shouldIdle && server.idle == nil {
		return
	}
	if server.idle != nil {
		server.idle.Stop()
		server.idle = nil
	}
	server.idleDeadline = time.Time{}
	server.idleGeneration++
	// A previous expiry may already have been queued when demand returned.
	select {
	case <-server.idleFire:
	default:
	}
	if shouldIdle {
		generation := server.idleGeneration
		server.idleDeadline = time.Now().Add(server.idleGrace)
		server.idle = time.AfterFunc(server.idleGrace, func() {
			server.mu.Lock()
			defer server.mu.Unlock()
			if server.idleExpiryAppliesLocked(generation) {
				select {
				case server.idleFire <- generation:
				default:
				}
			}
		})
	}
}

func (server *childServer) idleExpiryAppliesLocked(generation uint64) bool {
	return server.idle != nil && generation == server.idleGeneration &&
		!server.manual && !server.effectiveDemandLocked() &&
		!time.Now().Before(server.idleDeadline)
}

func (server *childServer) effectiveDemandLocked() bool {
	return server.realDemand || server.fixtureDemand
}

func (server *childServer) refreshDemand() {
	if server.repository == nil {
		return
	}
	err := server.repository.RefreshPresenceDemand(context.Background(), func(demand bool) {
		server.mu.Lock()
		server.realDemand = demand
		server.resetIdleLocked()
		server.mu.Unlock()
	})
	if err != nil {
		server.beginDrain()
		select {
		case server.stop <- stopRequest{}:
		default:
		}
		return
	}
	server.publishRuntime()
}

func (server *childServer) beginIdleDrain(generation uint64) (bool, error) {
	if server.repository == nil {
		return false, errors.New("idle drain requires a chat repository")
	}
	accepted, err := server.repository.BeginIdleDrain(context.Background(), func() bool {
		server.mu.Lock()
		defer server.mu.Unlock()
		if !server.idleExpiryAppliesLocked(generation) {
			return false
		}
		server.idle = nil
		server.idleDeadline = time.Time{}
		return true
	})
	if err != nil || !accepted {
		return accepted, err
	}
	// BeginIdleDrain already closed repository mutation admission. Complete the
	// runtime/plugin state transition after leaving the repository callback.
	server.beginDrain()
	return true, nil
}

func (server *childServer) isReady() bool {
	server.mu.Lock()
	defer server.mu.Unlock()
	return server.state == "ready" && !server.draining
}

func (server *childServer) setState(state string) {
	server.mu.Lock()
	if state == "ready" && server.draining {
		server.mu.Unlock()
		return
	}
	changed := server.state != state
	server.state = state
	idleGraceActive := server.idle != nil
	server.mu.Unlock()
	if changed && server.repository != nil && (state == "ready" || state == "stopping") {
		_ = server.repository.SetLiveRuntime(state, idleGraceActive)
	}
	if state == "stopping" && server.api != nil {
		server.api.StopStreams()
	}
}

func (server *childServer) publishRuntime() {
	server.mu.Lock()
	state := server.state
	idleGraceActive := server.idle != nil
	server.mu.Unlock()
	if server.repository != nil && (state == "ready" || state == "stopping") {
		_ = server.repository.SetLiveRuntime(state, idleGraceActive)
	}
}

type verifiedListener struct{ *net.UnixListener }

func (listener *verifiedListener) Accept() (net.Conn, error) {
	for {
		connection, err := listener.AcceptUnix()
		if err != nil {
			return nil, err
		}
		if err := localruntime.VerifyAcceptedPeer(connection); err != nil {
			connection.Close()
			continue
		}
		return connection, nil
	}
}

func writeJSON(writer http.ResponseWriter, value any) {
	writer.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(writer).Encode(value)
}

func filepathDir(path string) string {
	for index := len(path) - 1; index >= 0; index-- {
		if path[index] == '/' {
			if index == 0 {
				return "/"
			}
			return path[:index]
		}
	}
	return "."
}
