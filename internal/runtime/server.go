//go:build linux || darwin || windows

package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/4piu/agent-teamup/internal/activity"
	"github.com/4piu/agent-teamup/internal/buildinfo"
	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/configprovider"
	"github.com/4piu/agent-teamup/internal/httpapi"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/logrotate"
	"github.com/4piu/agent-teamup/internal/parentexit"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/4piu/agent-teamup/internal/storage"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

var serverLogOutput io.Writer = os.Stderr

const (
	// maxIdleCheckInterval bounds how late an idle check can run.
	maxIdleCheckInterval       = time.Second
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
	childHandshakeEnvironment = "TEAMUP_INTERNAL_HANDSHAKE_FD"
	profilingEnvironment      = "TEAMUP_PROFILING"
)

type healthDocument struct {
	Version           string `json:"version,omitempty"`
	ProjectRoot       string `json:"project_root"`
	ProjectRootDevice uint64 `json:"project_root_device"`
	ProjectRootInode  uint64 `json:"project_root_inode"`

	ProtocolVersion int     `json:"protocol_version"`
	ProjectID       string  `json:"project_id"`
	InstanceNonce   string  `json:"instance_nonce"`
	State           string  `json:"state"`
	ManualHold      bool    `json:"manual_hold"`
	Phase           *string `json:"phase"`
	LastUseAt       *string `json:"last_use_at"`
	IdleDeadlineAt  *string `json:"idle_deadline_at"`
}

type childServer struct {
	logPolicy         *atomic.Pointer[settings.Holder]
	projectRootDevice uint64
	projectRootInode  uint64
	projectRoot       string
	projectID         string
	nonce             string
	socketPath        string
	lockPath          string
	descriptorPath    string
	idleTimeout       time.Duration

	mu                   sync.Mutex
	manualAtStart        bool
	gate                 *activity.Gate
	fixtureHold          atomic.Bool
	state                string
	stop                 chan stopRequest
	repository           *chat.Repository
	plugins              *plugins.ProjectRepository
	pluginHost           *plugins.Host
	pluginPackages       *httpapi.PluginPackages
	api                  *httpapi.Server
	agentBootstrap       httpapi.AgentBootstrapPolicy
	store                *storage.Store
	reapInterval         time.Duration
	shutdownBudget       time.Duration
	eventBatchWindow     time.Duration
	serviceSessionConfig session.Config
	config               *roomConfig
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
	var policy atomic.Pointer[settings.Holder]
	root := os.Getenv(childRootEnvironment)
	writer := logrotate.New(filepath.Join(root, ".teamup", "logs", serverLog), func() logrotate.Policy {
		s := settings.Defaults()
		if holder := policy.Load(); holder != nil {
			s = holder.Get()
		} else {
			s = configprovider.SavedSettings(root)
		}
		return logrotate.Policy{MaxBytes: s.LogMaxBytes, Keep: int(s.LogKeep)}
	}, os.Stderr)
	writer.RedirectStderr()
	restoreLogging := routeServerLogs(writer)
	defer func() { restoreLogging(); writer.Close() }()

	if os.Getenv(childMarkerEnvironment) != "1" {
		return errors.New("internal server child marker is missing")
	}
	server := &childServer{
		projectRoot:    os.Getenv(childRootEnvironment),
		projectID:      os.Getenv(childProjectEnvironment),
		nonce:          os.Getenv(childNonceEnvironment),
		socketPath:     os.Getenv(childSocketEnvironment),
		lockPath:       os.Getenv(childLockEnvironment),
		descriptorPath: os.Getenv(childDescEnvironment),
		manualAtStart:  os.Getenv(childManualEnvironment) == "1",
		state:          "starting",
		stop:           make(chan stopRequest, 1),
		shutdownBudget: DefaultChildShutdownBudget,
	}
	if os.Getenv("TEAMUP_ENABLE_TEST_COMMANDS") == "1" {
		server.shutdownBudget = testDurationEnvironment("TEAMUP_TEST_SHUTDOWN_BUDGET", server.shutdownBudget)
	}
	var err error
	server.projectRootDevice, server.projectRootInode, err = localruntime.RootFileIdentity(server.projectRoot)
	if err != nil {
		return err
	}
	server.serviceSessionConfig, err = testServiceSessionConfig()
	if err != nil {
		return err
	}
	if server.projectRoot == "" || server.projectID == "" || server.nonce == "" || server.socketPath == "" || server.lockPath == "" || server.descriptorPath == "" {
		return errors.New("incomplete internal server environment")
	}
	if _, err := selectedCoreExecutable(server.projectRoot, server.projectID); err != nil {
		return fmt.Errorf("server child executable selection: %w", err)
	}
	handshake, err := parentexit.ReadInherited(os.Getenv(childHandshakeEnvironment), "publication-handshake")
	if err != nil {
		return errors.New("invalid internal publication handshake")
	}
	if handshake == nil {
		return errors.New("missing internal publication handshake")
	}
	defer handshake.Close()
	server.logPolicy = &policy
	return server.run(handshake)
}

func profilingEnabled() bool {
	return os.Getenv(profilingEnvironment) == "1"
}

func configureProfiling(setBlockProfileRate func(int)) bool {
	if !profilingEnabled() {
		return false
	}
	goruntime.SetMutexProfileFraction(5)
	setBlockProfileRate(10_000)
	return true
}

func (server *childServer) run(handshake *os.File) (runErr error) {
	parentContext, stopParentWatch, err := parentexit.Notify(context.Background())
	if err != nil {
		return err
	}
	defer stopParentWatch()
	if err := server.initializeDomain(); err != nil {
		return err
	}
	defer server.store.Close()
	profiling := configureProfiling(goruntime.SetBlockProfileRate)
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

	listener, err := listenProjectSocket(server.projectID, server.socketPath)
	if err != nil {
		return fmt.Errorf("listen on project socket: %w", err)
	}
	defer listener.Close()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", server.health)
	mux.HandleFunc("GET /health/live", server.healthLive)
	mux.HandleFunc("GET /health/ready", server.healthReady)
	mux.HandleFunc("POST /control/manual-hold", server.manualHold)
	mux.HandleFunc("POST /control/shutdown", server.shutdown)
	if os.Getenv("TEAMUP_ENABLE_TEST_COMMANDS") == "1" {
		mux.HandleFunc("POST /_test/hold", server.testHold)
	}
	policy := server.agentBootstrap
	if policy == nil {
		policy = httpapi.DenyAgentBootstrap{}
	}
	if os.Getenv("TEAMUP_ENABLE_TEST_COMMANDS") == "1" {
		policy = fixtureBootstrapPolicy{production: policy}
	}
	api, err := httpapi.New(httpapi.Config{
		Profiling:  profiling,
		Repository: server.repository, AgentBootstrap: policy,
		PluginAdministration:  server.pluginHost,
		PluginPackages:        server.pluginPackages,
		Config:                server.config,
		SettingsSnapshot:      server.config.snapshot,
		SettingsSnapshotFor:   server.config.snapshotFor,
		ServiceDirectory:      server.pluginHost,
		HostDirectory:         server.pluginHost,
		ServiceAuthentication: server.plugins,
		ServiceCommands:       server.pluginHost,
		Ready:                 server.isReady, Gate: server.gate,
		EventBatchWindow: server.eventBatchWindow,
	})
	if err != nil {
		return err
	}
	server.api = api
	api.Register(mux)
	httpServer := &http.Server{Handler: mux, ReadHeaderTimeout: 2 * time.Second, ErrorLog: newServerHTTPLogger()}
	serveResult := make(chan error, 1)
	go func() { serveResult <- httpServer.Serve(verifiedProjectListener(listener)) }()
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
		if parentContext.Err() != nil {
			return
		}
		if server.pluginHost != nil {
			server.applyPendingPluginEnables(parentContext)
		}
		server.setState("ready")
		server.gate.SetReady()
		if server.pluginHost != nil {
			go server.pluginHost.StartAutomatic(context.Background())
		}
	}()
	signalContext, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopSignals()
	reaper := time.NewTicker(server.reapInterval)
	defer reaper.Stop()
	idleTicker := time.NewTicker(server.idleCheckInterval())
	defer idleTicker.Stop()

	stopRequest := stopRequest{}
waitForStop:
	for {
		select {
		case stopRequest = <-server.stop:
			break waitForStop
		case <-idleTicker.C:
			if server.checkIdle() {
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
		case <-signalContext.Done():
			break waitForStop
		case <-parentContext.Done():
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
		RuntimeDir:     filepath.Dir(server.descriptorPath),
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
		if server.api != nil {
			// A recording must stop even while the repository waits for a mutation.
			server.api.StopProfiles()
		}
		server.mu.Unlock()
		if server.gate != nil {
			server.gate.BeginDrain()
		}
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
	finalContext, cancelFinal := context.WithDeadline(context.Background(), totalDeadline)
	defer cancelFinal()
	return server.shutdownDomain(finalContext)
}

func (server *childServer) shutdownHTTP(httpServer *http.Server) error {
	ctx, cancel := context.WithDeadline(context.Background(), server.shutdownDeadline())
	defer cancel()
	return httpServer.Shutdown(ctx)
}

// applyPendingPluginEnables runs before the room accepts operator actions and
// before the automatic service scan. The launcher still holds the lifecycle
// lock, so the selected bundle cannot change during this handoff.
func (server *childServer) applyPendingPluginEnables(ctx context.Context) {
	document, err := toolchain.Read(server.projectRoot)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		_, _ = fmt.Fprintf(serverLogOutput, "teamup: read pending plugin enables: %v\n", err)
		return
	}
	var pending []string
	for _, id := range slices.Sorted(maps.Keys(document.Plugins)) {
		if document.Plugins[id].PendingEnable {
			pending = append(pending, id)
		}
	}
	if len(pending) == 0 {
		return
	}

	operator, err := server.repository.IssueOperatorSession(ctx, false)
	if err != nil {
		_, _ = fmt.Fprintf(serverLogOutput, "teamup: open session for pending plugin enables: %v\n", err)
		return
	}
	defer func() { _, _ = server.repository.CloseSession(context.Background(), operator.Handle) }()
	for _, id := range pending {
		if err := server.applyPendingPluginEnable(ctx, operator.Session, id, document.Plugins[id].Revision); err != nil {
			_, _ = fmt.Fprintf(serverLogOutput, "teamup: apply pending enable for %s: %v\n", id, err)
		}
	}
}

func (server *childServer) applyPendingPluginEnable(ctx context.Context, operator session.Session, id string, revision int64) error {
	status, err := server.plugins.Status(ctx, id)
	if err != nil {
		return err
	}
	if _, err := server.plugins.Enable(ctx, operator, id, plugins.EnableRequest{ExpectedRevision: status.EnablementRevision}); err != nil {
		return err
	}
	return toolchain.Update(server.projectRoot, func(document *toolchain.Document) error {
		plugin, exists := document.Plugins[id]
		if exists && plugin.Revision == revision && plugin.PendingEnable {
			plugin.PendingEnable = false
			document.Plugins[id] = plugin
		}
		return nil
	})
}

func (server *childServer) initializeDomain() error {
	// The room process's start, before any command can be created.
	serverStartedAtUS := time.Now().UnixMicro()
	paths, err := localruntime.ResolvePaths(server.projectRoot, server.projectID)
	if err != nil {
		return fmt.Errorf("resolve chat paths: %w", err)
	}
	if paths.SocketPath != server.socketPath || paths.LifecycleLock != server.lockPath || paths.DescriptorPath != server.descriptorPath {
		return errors.New("internal server paths do not match resolved project paths")
	}
	roomConfig, err := openRoomConfig(configFolder(paths.ConfigDir))
	if err != nil {
		return fmt.Errorf("read project configuration:\n%w", err)
	}
	server.config = roomConfig
	if server.logPolicy != nil {
		server.logPolicy.Store(roomConfig.holder)
	}
	running := roomConfig.provider.Running().Room
	store, err := storage.Open(server.projectID, filepath.Join(paths.DataDir, "room.sqlite3"))
	if err != nil {
		return fmt.Errorf("open project chat database: %w", err)
	}
	roomConfig.attachMembers(store)
	// The gate exists before any repository, because every hold creator
	// reserves through it.
	server.idleTimeout = time.Duration(running.IdleTimeoutMS) * time.Millisecond
	server.eventBatchWindow = time.Duration(running.EventBatchWindowMS) * time.Millisecond
	if os.Getenv("TEAMUP_ENABLE_TEST_COMMANDS") == "1" {
		server.idleTimeout = testDurationEnvironment("TEAMUP_TEST_IDLE_TIMEOUT", server.idleTimeout)
	}
	server.gate = activity.New(activity.Config{
		IdleTimeout: server.idleTimeout,
		Recheck:     min(15*time.Second, server.idleTimeout),
	})
	if server.manualAtStart {
		server.gate.SetManual(true)
	}
	connectionTimeout := time.Duration(roomConfig.holder.Get().ConnectionTimeoutMS) * time.Millisecond
	manager, err := session.NewManager(server.nonce, session.Config{
		LeaseDuration: connectionTimeout, HeartbeatRecommendation: connectionTimeout / 3,
		ReapInterval: min(time.Second, connectionTimeout/10),
	})
	if err != nil {
		_ = store.Close()
		return fmt.Errorf("create logical-session manager: %w", err)
	}
	repository, err := chat.New(context.Background(), store, manager, chat.Config{
		SettingsHolder:    roomConfig.holder,
		Instructions:      providerInstructions{provider: roomConfig.provider},
		Gate:              server.gate,
		OnMemberDismissed: roomConfig.memberDismissed,
	})
	if err != nil {
		_ = store.Close()
		return fmt.Errorf("create chat repository: %w", err)
	}
	repository.SetAllowDismissedRejoin(roomConfig.provider.Current().Room.AllowDismissedRejoin)
	roomConfig.repository = repository
	roomConfig.setConnectionTimeout = manager.SetConnectionTimeout
	if missing := repository.MissingAttachmentFiles(); missing > 0 {
		// Lands in the server's stderr log; the rows stay and read as missing.
		_, _ = fmt.Fprintf(serverLogOutput, "teamup: warning: %d attachments have no file in .teamup/data/attachments; they read as unavailable\n", missing)
	}
	if _, err := repository.BootstrapProject(context.Background(), "Owner", ""); err != nil {
		_ = store.Close()
		return fmt.Errorf("bootstrap project chat: %w", err)
	}
	if err := repository.SyncInstructions(context.Background()); err != nil {
		_ = store.Close()
		return fmt.Errorf("record instruction revisions: %w", err)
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
	onHostSessionEnded := func(hostID, sessionID string) {
		if err := repository.ExpireHostCommands(context.Background(), hostID, sessionID); err != nil {
			_, _ = fmt.Fprintf(serverLogOutput, "teamup: reconcile ended host session %s: %v\n", sessionID, err)
		}
	}
	pluginRepository, err := plugins.NewProjectRepository(store, registry, manager.ServerInstanceID(), plugins.ProjectRepositoryConfig{
		OnDurableEventCommitted: repository.NotifyDurableEventCommitted,
		OnHostSessionEnded:      onHostSessionEnded,
		ServiceSessionManager:   serviceSessions,
		Sessions:                manager,
		SettingsHolder:          roomConfig.holder,
		Gate:                    server.gate,
		PluginConfig:            roomConfig.pluginConfig,
		ServerStartedAtUS:       serverStartedAtUS,
	})
	if err != nil {
		_ = store.Close()
		return fmt.Errorf("create project plugin repository: %w", err)
	}
	roomConfig.serviceTargets = pluginRepository.ConfigTargets
	pluginHost, err := plugins.NewHost(pluginRepository, plugins.HostConfig{
		BeforeStart: roomConfig.loadPlugin, ProjectID: server.projectID, SocketPath: server.socketPath, SchemaProblem: roomConfig.provider.HostSchemaProblem,
		OnHostSessionEnded: onHostSessionEnded,
	})
	if err != nil {
		_ = store.Close()
		return fmt.Errorf("create project plugin host: %w", err)
	}
	server.store = store
	server.repository = repository
	server.plugins = pluginRepository
	server.pluginHost = pluginHost
	server.pluginPackages = httpapi.NewPluginPackages(server.projectRoot, buildinfo.Version, pluginHost, registry)
	server.pluginPackages.ConfigInstalled = roomConfig.loadInstalledPlugin
	if err := server.pluginPackages.Start(); err != nil {
		_ = store.Close()
		return fmt.Errorf("prepare plugin packages: %w", err)
	}
	roomConfig.retryBlocked = pluginHost.RetryBlocked
	server.agentBootstrap = projectAgentBootstrapPolicy{plugins: pluginRepository}
	server.reapInterval = manager.ReapInterval()
	return nil
}

func (server *childServer) shutdownDomain(ctx context.Context) error {
	if server.repository == nil {
		return nil
	}
	var pluginErr error
	if server.pluginPackages != nil {
		pluginErr = server.pluginPackages.Close()
	}
	if server.plugins != nil {
		// One choice, captured as shutdown begins, classifies every session
		// this shutdown closes.
		if server.pluginHost != nil {
			pluginErr = errors.Join(pluginErr, server.pluginHost.Shutdown(ctx))
		} else {
			pluginErr = errors.Join(pluginErr, server.plugins.ShutdownServiceSessions(ctx))
		}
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
		Version:     buildinfo.Version,
		ProjectRoot: server.projectRoot, ProjectRootDevice: server.projectRootDevice, ProjectRootInode: server.projectRootInode,
		ProtocolVersion: localruntime.ProtocolVersion,
		ProjectID:       server.projectID,
		InstanceNonce:   server.nonce,
		State:           server.state,
	}
	server.mu.Unlock()
	if server.gate != nil {
		snapshot := server.gate.Snapshot()
		document.ManualHold = snapshot.Manual
		phase := string(snapshot.Phase)
		if snapshot.Manual {
			phase = "held"
		}
		document.Phase = &phase
		document.LastUseAt = formatOptionalTime(snapshot.LastUse)
		document.IdleDeadlineAt = formatOptionalTime(snapshot.Deadline)

	}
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
	server.gate.SetManual(true)
	if server.gate.Draining() {
		http.Error(writer, "server is stopping", http.StatusServiceUnavailable)
		return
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

func (server *childServer) testHold(writer http.ResponseWriter, request *http.Request) {
	active, err := strconv.ParseBool(request.URL.Query().Get("active"))
	if err != nil {
		http.Error(writer, "invalid active value", http.StatusBadRequest)
		return
	}
	server.fixtureHold.Store(active)
	writeJSON(writer, map[string]bool{"hold": active})
}

// idleCheckInterval is a quarter of the idle timeout, between 10 ms and
// one second. Each tick is cheap unless the gate closes.
func (server *childServer) idleCheckInterval() time.Duration {
	return max(min(server.idleTimeout, 4*maxIdleCheckInterval)/4, 10*time.Millisecond)
}

// checkIdle runs one idle decision and reports whether it
// began idle drain.
func (server *childServer) checkIdle() bool {
	closing, ok := server.gate.TryClose()
	if !ok {
		return false
	}
	counts := activity.HoldCounts{}
	if server.fixtureHold.Load() {
		counts.Fixture = 1
	}
	workers, readErr := server.repository.WorkerHoldCount(context.Background())
	counts.Workers = workers
	if !closing.Decide(counts, readErr) {
		return false
	}
	server.beginDrain()
	return true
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
	server.mu.Unlock()
	if changed && server.repository != nil && (state == "ready" || state == "stopping") {
		_ = server.repository.SetLiveRuntime(state)
	}
	if changed && state == "ready" && server.repository != nil {
		server.repository.StartPruning()
	}
	if state == "stopping" && server.api != nil {
		server.api.StopStreams()
	}
}

func (server *childServer) publishRuntime() {
	server.mu.Lock()
	state := server.state
	server.mu.Unlock()
	if server.repository != nil && (state == "ready" || state == "stopping") {
		_ = server.repository.SetLiveRuntime(state)
	}
}

func formatOptionalTime(value time.Time) *string {
	if value.IsZero() {
		return nil
	}
	formatted := value.UTC().Format(time.RFC3339Nano)
	return &formatted
}

func writeJSON(writer http.ResponseWriter, value any) {
	writer.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(writer).Encode(value)
}

func routeServerLogs(writer io.Writer) func() {
	previous := serverLogOutput
	previousStandard := log.Writer()
	serverLogOutput = writer
	log.SetOutput(writer)
	return func() { log.SetOutput(previousStandard); serverLogOutput = previous }
}

func newServerHTTPLogger() *log.Logger { return log.New(serverLogOutput, "", log.LstdFlags) }
