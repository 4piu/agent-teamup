package acp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
)

const (
	maximumLine           = 24 << 20
	maximumStderr         = 64 << 10
	maximumListedSessions = 10000
)

var canonicalSessionID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type response struct {
	result json.RawMessage
	fault  *rpcError
	// updates is the number of session/update frames delivered to
	// LaunchOptions.Update before this response was read.
	updates int
}

type rpcError struct {
	Code    int64           `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

type envelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type Controller struct {
	cmd               *nativeprocess.Command
	stdin             io.WriteCloser
	writeMu           sync.Mutex
	mu                sync.Mutex
	nextID            int64
	pending           map[int64]chan response
	updates           []json.RawMessage
	updateSize        int
	update            func(json.RawMessage)
	terminal          error
	faulted           chan struct{}
	tasks             map[string]*PromptTask
	commands          map[string][]adapter.AppCommand
	cancellationGrace time.Duration
	cleanupOnce       sync.Once
	cleanupDone       chan struct{}
	cleanupErr        error
	closing           bool
	done              chan struct{}
	wait              chan error
	stderr            *boundedBuffer
	// exit is how the process ended; set before done is closed.
	exit                  *nativeprocess.ProcessExit
	endedAt               atomic.Int64
	closeGrace            time.Duration
	closeOnce             sync.Once
	closeErr              error
	active                int
	idle                  chan struct{}
	acceptedNotifications map[string]bool
	permissionAnswer      func(json.RawMessage) string
	delivered             int // readLoop only: frames handed to update
}

// ProcessIdentity returns the identity captured at launch.
func (controller *Controller) ProcessIdentity() nativeprocess.Identity {
	if controller == nil {
		return nativeprocess.Identity{}
	}
	return controller.cmd.Identity()
}

// ProcessID returns the launched native controller's PID, or zero before launch.
func (controller *Controller) ProcessID() int {
	if controller == nil || controller.cmd == nil {
		return 0
	}
	return controller.cmd.PID()
}

func Launch(ctx context.Context, options LaunchOptions) (_ *Controller, launchErr error) {
	started := false
	var processIdentity nativeprocess.Identity
	defer func() { launchErr = nativeprocess.WrapLaunchError(launchErr, started, processIdentity) }()
	if options.Executable == "" || !filepath.IsAbs(options.Directory) || filepath.Clean(options.Directory) != options.Directory {
		return nil, errors.New("executable and canonical absolute launch directory are required")
	}
	grace := options.CloseGrace
	if grace <= 0 {
		grace = 2 * time.Second
	}
	if grace > 30*time.Second {
		return nil, errors.New("close grace exceeds 30 seconds")
	}
	acceptedNotifications := make(map[string]bool, len(options.AcceptedNotifications))
	if len(options.AcceptedNotifications) > 16 {
		return nil, errors.New("too many accepted ACP notifications")
	}
	for _, method := range options.AcceptedNotifications {
		if method == "" || len(method) > 128 || strings.TrimSpace(method) != method || !strings.Contains(method, "/") || acceptedNotifications[method] {
			return nil, errors.New("invalid accepted ACP notification")
		}
		acceptedNotifications[method] = true
	}
	command := nativeprocess.NewCommand(options.Executable, options.Args...)
	command.Dir = options.Directory
	if options.Environment != nil {
		command.Env = append([]string(nil), options.Environment...)
	}
	stdin, err := command.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := nativeprocess.OwnStdout(command.Cmd)
	if err != nil {
		return nil, err
	}
	stderrBuffer := &boundedBuffer{limit: maximumStderr}
	stderrCapture, err := nativeprocess.CaptureStderr(command.Cmd, stderrBuffer)
	if err != nil {
		stdout.Abort()
		return nil, err
	}
	controller := &Controller{
		cmd: command, stdin: stdin, nextID: 1, pending: make(map[int64]chan response),
		done: make(chan struct{}), wait: make(chan error, 1), stderr: stderrBuffer, closeGrace: grace,
		idle:                  make(chan struct{}),
		acceptedNotifications: acceptedNotifications, update: options.Update, permissionAnswer: options.PermissionAnswer,
		faulted: make(chan struct{}), tasks: make(map[string]*PromptTask), cleanupDone: make(chan struct{}),
		cancellationGrace: options.CancellationGrace,
	}
	if controller.cancellationGrace <= 0 {
		controller.cancellationGrace = 10 * time.Second
	}
	close(controller.idle)
	if err = command.Start(); err != nil {
		stdout.Abort()
		stderrCapture.Abort()
		return nil, err
	}
	started = true
	stdout.Started()
	stderrCapture.Started()
	processIdentity = command.Identity()
	readDone := make(chan struct{})
	go func() {
		controller.readLoop(stdout.Reader)
		close(readDone)
	}()
	go func() {
		waitErr := command.Wait()
		controller.endedAt.Store(time.Now().UnixNano())
		nativeprocess.Drain([]<-chan struct{}{readDone, stderrCapture.Done()}, stdout.Close, stderrCapture.Close)
		controller.exit = &nativeprocess.ProcessExit{Wait: waitErr, Stderr: controller.stderr.String()}
		nativeprocess.PublishExit(controller.done, controller.wait, waitErr)
	}()
	return controller, nil
}

func (controller *Controller) Initialize(ctx context.Context) (Capabilities, error) {
	var result struct {
		ProtocolVersion int `json:"protocolVersion"`
		AgentInfo       struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"agentInfo"`
		AuthMethods []struct {
			ID string `json:"id"`
		} `json:"authMethods"`
		AgentCapabilities struct {
			LoadSession     bool `json:"loadSession"`
			MCPCapabilities struct {
				HTTP bool `json:"http"`
				SSE  bool `json:"sse"`
			} `json:"mcpCapabilities"`
			PromptCapabilities struct {
				Image           bool `json:"image"`
				Audio           bool `json:"audio"`
				EmbeddedContext bool `json:"embeddedContext"`
			} `json:"promptCapabilities"`
			SessionCapabilities struct {
				Close                 any `json:"close"`
				List                  any `json:"list"`
				Resume                any `json:"resume"`
				Delete                any `json:"delete"`
				Fork                  any `json:"fork"`
				AdditionalDirectories any `json:"additionalDirectories"`
			} `json:"sessionCapabilities"`
			Auth struct {
				Logout any `json:"logout"`
			} `json:"auth"`
		} `json:"agentCapabilities"`
		Metadata struct {
			AgentVersion string `json:"agentVersion"`
			GrokShell    bool   `json:"grokShell"`
			MCPSDK       bool   `json:"x.ai/mcp/sdk"`
			PluginDirs   bool   `json:"x.ai/pluginDirs"`
		} `json:"_meta"`
	}
	err := controller.call(ctx, "initialize", map[string]any{
		"protocolVersion": 1,
		"clientCapabilities": map[string]any{
			"fs":       map[string]bool{"readTextFile": false, "writeTextFile": false},
			"terminal": false,
		},
		"clientInfo": map[string]string{"name": "teamup-session-manager", "version": "1"},
	}, &result, false)
	if err != nil {
		return Capabilities{}, err
	}
	if result.ProtocolVersion != 1 {
		return Capabilities{}, &ControllerError{Kind: ErrorProtocol, Operation: "initialize", Message: "unsupported protocol version", DefiniteNoEffect: true}
	}
	authMethods := make([]string, len(result.AuthMethods))
	for index, method := range result.AuthMethods {
		if method.ID == "" || len(method.ID) > 128 || strings.TrimSpace(method.ID) != method.ID || strings.IndexByte(method.ID, 0) >= 0 {
			return Capabilities{}, &ControllerError{Kind: ErrorProtocol, Operation: "initialize", Message: "invalid authentication method", DefiniteNoEffect: true}
		}
		authMethods[index] = method.ID
	}
	extensions := make(map[string]bool)
	for name, enabled := range map[string]bool{
		"grokShell": result.Metadata.GrokShell, "x.ai/mcp/sdk": result.Metadata.MCPSDK, "x.ai/pluginDirs": result.Metadata.PluginDirs,
	} {
		if enabled {
			extensions[name] = true
		}
	}
	return Capabilities{
		ProtocolVersion: result.ProtocolVersion,
		AgentName:       result.AgentInfo.Name,
		AgentVersion:    result.AgentInfo.Version,
		AuthMethods:     authMethods,
		LoadSession:     result.AgentCapabilities.LoadSession,
		HTTPMCP:         result.AgentCapabilities.MCPCapabilities.HTTP,
		SSEMCP:          result.AgentCapabilities.MCPCapabilities.SSE,
		ImagePrompt:     result.AgentCapabilities.PromptCapabilities.Image,
		AudioPrompt:     result.AgentCapabilities.PromptCapabilities.Audio,
		EmbeddedContext: result.AgentCapabilities.PromptCapabilities.EmbeddedContext,
		CloseSession:    result.AgentCapabilities.SessionCapabilities.Close != nil,
		ListSessions:    result.AgentCapabilities.SessionCapabilities.List != nil,
		ResumeSession:   result.AgentCapabilities.SessionCapabilities.Resume != nil,
		DeleteSession:   result.AgentCapabilities.SessionCapabilities.Delete != nil,
		ForkSession:     result.AgentCapabilities.SessionCapabilities.Fork != nil,
		AdditionalDirs:  result.AgentCapabilities.SessionCapabilities.AdditionalDirectories != nil,
		Logout:          result.AgentCapabilities.Auth.Logout != nil,
		MetadataVersion: result.Metadata.AgentVersion,
		Extensions:      extensions,
	}, nil
}

// Authenticate selects one ACP-advertised authentication method. Provider
// adapters must validate the method against their pinned initialize response;
// this transport intentionally does not infer or initiate a fallback method.
func (controller *Controller) Authenticate(ctx context.Context, methodID string) error {
	if methodID == "" || len(methodID) > 128 || strings.TrimSpace(methodID) != methodID || strings.IndexByte(methodID, 0) >= 0 {
		return errors.New("authenticate requires a bounded exact method ID")
	}
	var result map[string]any
	return controller.call(ctx, "authenticate", map[string]string{"methodId": methodID}, &result, true)
}

// A nil catalog means session/new omitted models. An explicit null still
// carries a models field and is checked as an empty catalog.
type sessionModelCatalog map[string]any

func (catalog *sessionModelCatalog) UnmarshalJSON(data []byte) error {
	if err := json.Unmarshal(data, (*map[string]any)(catalog)); err != nil {
		return err
	}
	if *catalog == nil {
		*catalog = make(sessionModelCatalog)
	}
	return nil
}

func (controller *Controller) NewSession(ctx context.Context, cwd string, servers []MCPServer) (Session, error) {
	if err := validateSessionRequest(cwd, servers); err != nil {
		return Session{}, err
	}
	if servers == nil {
		servers = []MCPServer{}
	}
	var result struct {
		SessionID     string              `json:"sessionId"`
		ConfigOptions []map[string]any    `json:"configOptions"`
		Modes         map[string]any      `json:"modes"`
		Models        sessionModelCatalog `json:"models"`
	}
	if err := controller.call(ctx, "session/new", map[string]any{"cwd": cwd, "mcpServers": servers}, &result, true); err != nil {
		return Session{}, err
	}
	if !canonicalSessionID.MatchString(result.SessionID) {
		return Session{}, &ControllerError{Kind: ErrorProtocol, Operation: "session/new", Message: "response contained an invalid session ID", OutcomeUnknown: true}
	}
	return Session{ID: result.SessionID, ConfigOptions: result.ConfigOptions, Modes: result.Modes, Models: result.Models}, nil
}

func (controller *Controller) LoadSession(ctx context.Context, cwd, sessionID string, servers []MCPServer) (Session, error) {
	if !canonicalSessionID.MatchString(sessionID) {
		return Session{}, errors.New("load requires an exact lowercase UUID")
	}
	if err := validateSessionRequest(cwd, servers); err != nil {
		return Session{}, err
	}
	var result struct {
		ConfigOptions []map[string]any `json:"configOptions"`
		Modes         map[string]any   `json:"modes"`
		Models        map[string]any   `json:"models"`
	}
	if err := controller.call(ctx, "session/load", map[string]any{"cwd": cwd, "sessionId": sessionID, "mcpServers": servers}, &result, true); err != nil {
		// A remote error proves that the peer replied, not that loading the
		// conversation had no effect. Preserve uncertainty for the reserved
		// binding until an adapter has evidence for a specific native error.
		if native, ok := AsControllerError(err); ok && native.Kind == ErrorRemote {
			native.DefiniteNoEffect = false
			native.OutcomeUnknown = true
		}
		return Session{}, err
	}
	return Session{ID: sessionID, ConfigOptions: result.ConfigOptions, Modes: result.Modes, Models: result.Models}, nil
}

// LoadSessionStdio is LoadSession with client-supplied stdio MCP servers. An
// invalid entry fails before anything is written.
func (controller *Controller) LoadSessionStdio(ctx context.Context, cwd, sessionID string, servers []StdioMCPServer) (Session, error) {
	if !canonicalSessionID.MatchString(sessionID) {
		return Session{}, errors.New("load requires an exact lowercase UUID")
	}
	if err := validateStdioRequest(cwd, servers); err != nil {
		return Session{}, err
	}
	wire := make([]StdioMCPServer, len(servers))
	for index, server := range servers {
		if server.Args == nil {
			server.Args = []string{}
		}
		if server.Env == nil {
			server.Env = []EnvVar{}
		}
		wire[index] = server
	}
	var result struct {
		ConfigOptions []map[string]any `json:"configOptions"`
		Modes         map[string]any   `json:"modes"`
		Models        map[string]any   `json:"models"`
	}
	replayed, err := controller.callCounting(ctx, "session/load", map[string]any{"cwd": cwd, "sessionId": sessionID, "mcpServers": wire}, &result, true)
	if err != nil {
		if native, ok := AsControllerError(err); ok && native.Kind == ErrorRemote {
			native.DefiniteNoEffect = false
			native.OutcomeUnknown = true
		}
		return Session{}, err
	}
	return Session{ID: sessionID, ConfigOptions: result.ConfigOptions, Modes: result.Modes, Models: result.Models, Replayed: replayed}, nil
}

var envVarName = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)

func validateStdioRequest(cwd string, servers []StdioMCPServer) error {
	if !filepath.IsAbs(cwd) || filepath.Clean(cwd) != cwd {
		return errors.New("session cwd must be a canonical absolute path")
	}
	if len(servers) > 8 {
		return errors.New("session requires at most 8 MCP servers")
	}
	seen := make(map[string]bool, len(servers))
	for _, server := range servers {
		if server.Name == "" || len(server.Name) > 128 || seen[server.Name] {
			return errors.New("ACP MCP server name is invalid or duplicated")
		}
		seen[server.Name] = true
		if !filepath.IsAbs(server.Command) || filepath.Clean(server.Command) != server.Command || strings.ContainsAny(server.Command, "\r\n\x00") {
			return errors.New("ACP MCP server command must be a canonical absolute path")
		}
		if len(server.Args) > 16 {
			return errors.New("ACP MCP server takes at most 16 arguments")
		}
		for _, arg := range server.Args {
			if strings.ContainsAny(arg, "\r\n\x00") {
				return errors.New("ACP MCP server argument is invalid")
			}
		}
		if len(server.Env) > 16 {
			return errors.New("ACP MCP server takes at most 16 environment variables")
		}
		names := make(map[string]bool, len(server.Env))
		for _, variable := range server.Env {
			if !envVarName.MatchString(variable.Name) || names[variable.Name] || strings.ContainsAny(variable.Value, "\r\n\x00") {
				return errors.New("ACP MCP server environment variable is invalid")
			}
			names[variable.Name] = true
		}
	}
	return nil
}

// ListSessionCatalog reads one session/list {cwd} answer and applies
// ListSessions' row checks, except that a row's cwd may differ from cwd (it
// must still be canonical and absolute).
func (controller *Controller) ListSessionCatalog(ctx context.Context, cwd string) ([]SessionInfo, error) {
	if !filepath.IsAbs(cwd) || filepath.Clean(cwd) != cwd {
		return nil, errors.New("session list cwd must be canonical and absolute")
	}
	var result struct {
		Sessions []SessionInfo `json:"sessions"`
	}
	if err := controller.call(ctx, "session/list", map[string]string{"cwd": cwd}, &result, false); err != nil {
		return nil, err
	}
	if err := validSessionCatalog(result.Sessions, ""); err != nil {
		return nil, err
	}
	return result.Sessions, nil
}

// ListSessions returns the complete unpaginated session catalog for providers
// such as Cursor whose pinned ACP implementation advertises list but rejects
// pagination cursors. Provider adapters remain responsible for applying exact
// workspace and identity rules to this bounded result.
func (controller *Controller) ListSessions(ctx context.Context, cwd string) ([]SessionInfo, error) {
	if !filepath.IsAbs(cwd) || filepath.Clean(cwd) != cwd {
		return nil, errors.New("session list cwd must be canonical and absolute")
	}
	var result struct {
		Sessions []SessionInfo `json:"sessions"`
	}
	if err := controller.call(ctx, "session/list", map[string]string{"cwd": cwd}, &result, false); err != nil {
		return nil, err
	}
	if err := validSessionCatalog(result.Sessions, cwd); err != nil {
		return nil, err
	}
	return result.Sessions, nil
}

// SessionPage is one session/list page and the cursor for the next, when
// the agent paginates.
type SessionPage struct {
	Sessions   []SessionInfo
	NextCursor *string
}

// ListSessionPage reads one session/list page for cwd, sending cursor only
// when a previous page returned it. It applies ListSessions' row checks.
func (controller *Controller) ListSessionPage(ctx context.Context, cwd string, cursor *string) (SessionPage, error) {
	if !filepath.IsAbs(cwd) || filepath.Clean(cwd) != cwd {
		return SessionPage{}, errors.New("session list cwd must be canonical and absolute")
	}
	params := map[string]string{"cwd": cwd}
	if cursor != nil {
		params["cursor"] = *cursor
	}
	var result struct {
		Sessions   []SessionInfo `json:"sessions"`
		NextCursor *string       `json:"nextCursor"`
	}
	if err := controller.call(ctx, "session/list", params, &result, false); err != nil {
		return SessionPage{}, err
	}
	if err := validSessionCatalog(result.Sessions, cwd); err != nil {
		return SessionPage{}, err
	}
	return SessionPage{Sessions: result.Sessions, NextCursor: result.NextCursor}, nil
}

func validSessionCatalog(sessions []SessionInfo, cwd string) error {
	if len(sessions) > maximumListedSessions {
		return &ControllerError{Kind: ErrorProtocol, Operation: "session/list", Message: "session catalog exceeds adapter bound", DefiniteNoEffect: true}
	}
	seen := make(map[string]bool, len(sessions))
	for _, session := range sessions {
		if !canonicalSessionID.MatchString(session.ID) || (cwd != "" && session.CWD != cwd) || !filepath.IsAbs(session.CWD) ||
			filepath.Clean(session.CWD) != session.CWD || seen[session.ID] || len(session.Title) > 1024 || len(session.UpdatedAt) > 128 {
			return &ControllerError{Kind: ErrorProtocol, Operation: "session/list", Message: "session catalog is invalid", DefiniteNoEffect: true}
		}
		seen[session.ID] = true
	}
	return nil
}

func (controller *Controller) SetMode(ctx context.Context, sessionID, modeID string) error {
	return controller.setSessionValue(ctx, "session/set_mode", sessionID, "modeId", modeID)
}

func (controller *Controller) SetModel(ctx context.Context, sessionID, modelID string) error {
	return controller.setSessionValue(ctx, "session/set_model", sessionID, "modelId", modelID)
}

func (controller *Controller) SetConfigOption(ctx context.Context, sessionID, configID, value string) error {
	if !canonicalSessionID.MatchString(sessionID) || !validSessionValue(configID) || !validSessionValue(value) {
		return errors.New("configuration update requires bounded exact IDs")
	}
	var result map[string]any
	return controller.call(ctx, "session/set_config_option", map[string]string{
		"sessionId": sessionID, "configId": configID, "value": value,
	}, &result, true)
}

// SetConfigOptionChoice supports ACP agents whose typed select value is an
// object rather than a bare string. It remains separate so adapters with the
// older scalar shape cannot silently change wire format.
func (controller *Controller) SetConfigOptionChoice(ctx context.Context, sessionID, configID, value string) error {
	if !canonicalSessionID.MatchString(sessionID) || !validSessionValue(configID) || !validSessionValue(value) {
		return errors.New("configuration update requires bounded exact IDs")
	}
	var result map[string]any
	return controller.call(ctx, "session/set_config_option", map[string]any{
		"sessionId": sessionID, "configId": configID, "value": map[string]string{"value": value},
	}, &result, true)
}

func (controller *Controller) setSessionValue(ctx context.Context, method, sessionID, key, value string) error {
	if !canonicalSessionID.MatchString(sessionID) || !validSessionValue(value) {
		return errors.New("session update requires an exact session ID and bounded value")
	}
	var result map[string]any
	return controller.call(ctx, method, map[string]string{"sessionId": sessionID, key: value}, &result, true)
}

func validSessionValue(value string) bool {
	return value != "" && len(value) <= 512 && strings.TrimSpace(value) == value && strings.IndexByte(value, 0) < 0
}

func (controller *Controller) Prompt(ctx context.Context, sessionID, text string) (PromptResult, error) {
	task, err := controller.StartPrompt(ctx, sessionID, text, PromptOptions{})
	if err != nil {
		return PromptResult{}, err
	}
	return task.Wait(ctx)
}

func (controller *Controller) Idle() bool {
	controller.mu.Lock()
	defer controller.mu.Unlock()
	if controller.terminal != nil || controller.closing {
		return false
	}
	select {
	case <-controller.done:
		return false
	default:
		return controller.active == 0
	}
}

func (controller *Controller) WaitIdle(ctx context.Context) error {
	controller.mu.Lock()
	idle := controller.idle
	terminal := controller.terminal
	closing := controller.closing
	controller.mu.Unlock()
	if terminal != nil || closing {
		return &ControllerError{Kind: ErrorTransport, Operation: "wait_idle", Message: "controller communication failed", Cause: terminal}
	}
	select {
	case <-idle:
		if !controller.Idle() {
			return &ControllerError{Kind: ErrorTransport, Operation: "wait_idle", Message: "controller is unavailable", Cause: controller.terminalError()}
		}
		return nil
	case <-controller.faulted:
		return &ControllerError{Kind: ErrorTransport, Operation: "wait_idle", Message: "controller communication failed", Cause: controller.terminalError()}
	case <-controller.done:
		return &ControllerError{Kind: ErrorTransport, Operation: "wait_idle", Message: "controller stopped", Cause: controller.terminalError()}
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (controller *Controller) Cancel(ctx context.Context, sessionID string) (PromptResult, error) {
	if !canonicalSessionID.MatchString(sessionID) {
		return PromptResult{}, errors.New("cancel requires an exact session ID")
	}
	controller.mu.Lock()
	task := controller.tasks[sessionID]
	controller.mu.Unlock()
	if task == nil {
		return PromptResult{}, &ControllerError{Kind: ErrorProtocol, Operation: "session/cancel", Message: "no active prompt task", DefiniteNoEffect: true}
	}
	return task.Cancel(ctx)
}

func (controller *Controller) CloseSession(ctx context.Context, sessionID string) error {
	if !canonicalSessionID.MatchString(sessionID) {
		return errors.New("close requires an exact session ID")
	}
	var result map[string]any
	return controller.call(ctx, "session/close", map[string]string{"sessionId": sessionID}, &result, true)
}

func (controller *Controller) Done() <-chan struct{} { return controller.done }

// Faulted signals loss of ACP communication, independently of native exit.
func (controller *Controller) Faulted() <-chan struct{} { return controller.faulted }

// Updates returns a bounded copy of structured session/update notifications.
// It is intended for adapter observation and test diagnostics, not transcript
// reconstruction.
func (controller *Controller) Updates() []json.RawMessage {
	controller.mu.Lock()
	defer controller.mu.Unlock()
	result := make([]json.RawMessage, len(controller.updates))
	for index, update := range controller.updates {
		result[index] = append(json.RawMessage(nil), update...)
	}
	return result
}

func (controller *Controller) Stderr() string { return controller.stderr.String() }

// EndedAt reports when the process ended, which is before Done closes (the
// output drain follows it); false while the process runs.
func (controller *Controller) EndedAt() (time.Time, bool) {
	ns := controller.endedAt.Load()
	if ns == 0 {
		return time.Time{}, false
	}
	return time.Unix(0, ns), true
}

// Exit reports how the process ended once Done is closed, and nil before.
func (controller *Controller) Exit() *nativeprocess.ProcessExit {
	select {
	case <-controller.done:
		return controller.exit
	default:
		return nil
	}
}

// EndedWith returns err as the failure of a process that ended on its own (an
// exit with its standard error), and err unchanged when the process still
// runs or the caller's context ended first. A controller whose transport has
// ended has a process that is ending, so that exit is waited for briefly.
func (controller *Controller) EndedWith(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return err
	}
	select {
	case <-controller.done:
		return controller.endedErr(err)
	default:
	}
	wait := time.Duration(0)
	if native, ok := AsControllerError(err); ok && native.Kind == ErrorTransport {
		wait = 2 * nativeprocess.StderrDrainBound
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-controller.done:
		return controller.endedErr(err)
	case <-timer.C:
	}
	return err
}

// endedErr is err as the end of the process, once done is closed.
func (controller *Controller) endedErr(err error) error {
	if controller.exit == nil {
		return err
	}
	return &nativeprocess.ProcessExit{Wait: controller.exit.Wait, Stderr: controller.exit.Stderr, Err: err}
}

func (controller *Controller) Close(ctx context.Context) error {
	controller.mu.Lock()
	controller.closing = true
	controller.mu.Unlock()
	controller.closeOnce.Do(func() {
		// Closing a pipe must not hold process escalation behind a blocked write.
		go func() { _ = controller.stdin.Close() }()
		select {
		case err := <-controller.wait:
			controller.closeErr = normalizeExit(err)
		case <-time.After(controller.closeGrace):
			if nativeprocess.TerminateEndsGroup {
				controller.closeErr = controller.killAndWait(ctx)
				return
			}
			_ = controller.cmd.Terminate()
			select {
			case err := <-controller.wait:
				controller.closeErr = normalizeExit(err)
			case <-time.After(controller.closeGrace):
				controller.closeErr = controller.killAndWait(ctx)
			case <-ctx.Done():
				controller.closeErr = controller.killAndWait(ctx)
			}
		}
	})
	return controller.closeErr
}

func (controller *Controller) killAndWait(ctx context.Context) error {
	if err := controller.cmd.Kill(); err != nil {
		select {
		case waitErr := <-controller.wait:
			return errors.Join(ctx.Err(), err, normalizeExit(waitErr))
		default:
			return errors.Join(ctx.Err(), err)
		}
	}
	// A successful process-group SIGKILL followed by Wait is positive stop
	// evidence. The expected signal exit is not a shutdown failure.
	<-controller.wait
	return nil
}

func (controller *Controller) call(ctx context.Context, method string, params any, target any, effectful bool) error {
	_, err := controller.callCounting(ctx, method, params, target, effectful)
	return err
}

// callCounting is call that also returns the number of session/update frames
// delivered to LaunchOptions.Update before the answer was read.
func (controller *Controller) callCounting(ctx context.Context, method string, params any, target any, effectful bool) (int, error) {
	controller.mu.Lock()
	if controller.terminal != nil || controller.closing {
		terminal := controller.terminal
		controller.mu.Unlock()
		return 0, &ControllerError{Kind: ErrorTransport, Operation: method, Message: "controller is closed", DefiniteNoEffect: true, Cause: terminal}
	}
	id := controller.nextID
	controller.nextID++
	responses := make(chan response, 1)
	controller.pending[id] = responses
	controller.mu.Unlock()

	written := false
	defer func() {
		controller.mu.Lock()
		delete(controller.pending, id)
		controller.mu.Unlock()
	}()
	if err := controller.write(envelope{JSONRPC: "2.0", ID: mustJSON(id), Method: method, Params: mustJSON(params)}); err != nil {
		return 0, &ControllerError{Kind: ErrorTransport, Operation: method, Message: "request write failed", DefiniteNoEffect: !effectful, OutcomeUnknown: effectful, Cause: err}
	}
	written = true
	select {
	case outcome := <-responses:
		if outcome.fault != nil {
			message := strings.TrimSpace(outcome.fault.Message)
			if message == "" || len(message) > 512 {
				message = "ACP request was rejected"
			}
			return 0, &ControllerError{Kind: ErrorRemote, Operation: method, Message: message, Code: outcome.fault.Code, DefiniteNoEffect: true}
		}
		if target == nil {
			return outcome.updates, nil
		}
		if err := json.Unmarshal(outcome.result, target); err != nil {
			return 0, &ControllerError{Kind: ErrorProtocol, Operation: method, Message: "response result is invalid", OutcomeUnknown: effectful, DefiniteNoEffect: !effectful, Cause: err}
		}
		return outcome.updates, nil
	case <-ctx.Done():
		return 0, &ControllerError{Kind: ErrorTimeout, Operation: method, Message: ctx.Err().Error(), DefiniteNoEffect: !effectful && !written, OutcomeUnknown: effectful && written, Cause: ctx.Err()}
	case <-controller.done:
		return 0, &ControllerError{Kind: ErrorTransport, Operation: method, Message: "controller stopped before the response", DefiniteNoEffect: !effectful && !written, OutcomeUnknown: effectful && written, Cause: controller.terminalError()}
	case <-controller.faulted:
		return 0, &ControllerError{Kind: ErrorTransport, Operation: method, Message: "controller communication failed", OutcomeUnknown: effectful && written, Cause: controller.terminalError()}
	}
}

func (controller *Controller) readLoop(reader io.Reader) {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 32<<10), maximumLine)
	for scanner.Scan() {
		var message envelope
		decoder := json.NewDecoder(bytes.NewReader(scanner.Bytes()))
		if err := decoder.Decode(&message); err != nil || message.JSONRPC != "2.0" {
			controller.fail(errors.New("invalid ACP JSON-RPC frame"))
			return
		}
		if len(message.ID) > 0 && message.Method == "" {
			var id int64
			if err := json.Unmarshal(message.ID, &id); err != nil || id <= 0 || (len(message.Result) == 0) == (message.Error == nil) {
				controller.fail(errors.New("invalid ACP response frame"))
				return
			}
			controller.mu.Lock()
			pending := controller.pending[id]
			delete(controller.pending, id)
			controller.mu.Unlock()
			if pending != nil {
				pending <- response{result: message.Result, fault: message.Error, updates: controller.delivered}
			}
			continue
		}
		if len(message.ID) > 0 && message.Method != "" {
			go controller.handleRequest(message)
			continue
		}
		if message.Method == "session/update" {
			controller.recordUpdate(message.Params)
			continue
		}
		if controller.acceptedNotifications[message.Method] {
			continue
		}
		if strings.HasPrefix(message.Method, "$/") {
			continue
		}
		controller.fail(errors.New("unexpected ACP frame"))
		return
	}
	if err := scanner.Err(); err != nil {
		controller.fail(err)
	} else {
		controller.fail(io.EOF)
	}
}

func (controller *Controller) recordUpdate(value json.RawMessage) {
	defer func() {
		if controller.update != nil && len(value) > 0 && len(value) <= 256<<10 {
			controller.delivered++
			controller.update(append(json.RawMessage(nil), value...))
		}
	}()
	if len(value) == 0 {
		return
	}
	var frame conversationUpdate
	decoded := json.Unmarshal(value, &frame) == nil
	if !decoded && len(value) <= 256<<10 {
		// Prompt start depends on the envelope even if its specific update
		// is not a catalog or a text chunk we understand.
		var header struct {
			SessionID string `json:"sessionId"`
		}
		if json.Unmarshal(value, &header) == nil {
			frame.SessionID = header.SessionID
		}
	}
	controller.mu.Lock()
	defer controller.mu.Unlock()
	task := controller.tasks[frame.SessionID]
	if decoded {
		controller.captureConversationUpdateLocked(frame, task)
	}
	if task != nil && task.submitted && !task.startedClosed && len(value) <= 256<<10 {
		task.startedClosed = true
		close(task.started)
	}
	if len(value) > 256<<10 {
		return
	}
	for (len(controller.updates) >= 256 || controller.updateSize+len(value) > 1<<20) && len(controller.updates) > 0 {
		controller.updateSize -= len(controller.updates[0])
		controller.updates = controller.updates[1:]
	}
	if controller.updateSize+len(value) <= 1<<20 {
		controller.updates = append(controller.updates, append(json.RawMessage(nil), value...))
		controller.updateSize += len(value)
	}
}

// handleRequest answers agent-to-client requests. Without a PermissionAnswer
// a permission request is refused with the protocol's generic cancelled
// outcome, never an allow option; the Antigravity adapter chooses its own.
func (controller *Controller) handleRequest(request envelope) {
	controller.writeMu.Lock()
	defer controller.writeMu.Unlock()
	if request.Method == "session/request_permission" {
		type permissionOutcome struct {
			Outcome  string `json:"outcome"`
			OptionID string `json:"optionId,omitempty"`
		}
		outcome := permissionOutcome{Outcome: "cancelled"}
		if controller.permissionAnswer != nil {
			if optionID := controller.permissionAnswer(request.Params); optionID != "" {
				outcome = permissionOutcome{Outcome: "selected", OptionID: optionID}
			}
		}
		_ = controller.writeLocked(envelope{JSONRPC: "2.0", ID: request.ID, Result: mustJSON(map[string]any{"outcome": outcome})})
		return
	}
	_ = controller.writeLocked(envelope{JSONRPC: "2.0", ID: request.ID, Error: &rpcError{Code: -32601, Message: "client method is not supported"}})
}

func (controller *Controller) write(message envelope) error {
	controller.writeMu.Lock()
	defer controller.writeMu.Unlock()
	return controller.writeLocked(message)
}

func (controller *Controller) writeLocked(message envelope) error {
	encoded, err := json.Marshal(message)
	if err != nil {
		return err
	}
	if len(encoded)+1 > maximumLine {
		return errors.New("ACP frame exceeds size limit")
	}
	encoded = append(encoded, '\n')
	for len(encoded) > 0 {
		written, writeErr := controller.stdin.Write(encoded)
		if writeErr != nil {
			controller.fail(writeErr)
			return writeErr
		}
		if written <= 0 || written > len(encoded) {
			controller.fail(io.ErrShortWrite)
			return io.ErrShortWrite
		}
		encoded = encoded[written:]
	}
	return nil
}

func (controller *Controller) fail(err error) {
	controller.mu.Lock()
	if controller.terminal == nil {
		controller.terminal = err
		close(controller.faulted)
	}
	controller.mu.Unlock()
}

func (controller *Controller) terminalError() error {
	controller.mu.Lock()
	defer controller.mu.Unlock()
	return controller.terminal
}

func validateSessionRequest(cwd string, servers []MCPServer) error {
	if !filepath.IsAbs(cwd) || filepath.Clean(cwd) != cwd {
		return errors.New("session cwd must be a canonical absolute path")
	}
	if len(servers) > 8 {
		return errors.New("session requires at most 8 MCP servers")
	}
	seen := make(map[string]bool, len(servers))
	for _, server := range servers {
		if server.Type != "http" && server.Type != "sse" {
			return errors.New("ACP MCP server must use HTTP or SSE")
		}
		if server.Name == "" || len(server.Name) > 128 || seen[server.Name] {
			return errors.New("ACP MCP server name is invalid or duplicated")
		}
		seen[server.Name] = true
		parsed, err := url.Parse(server.URL)
		if err != nil || parsed.Scheme != "http" || parsed.Hostname() != "127.0.0.1" || parsed.User != nil || parsed.Fragment != "" {
			return errors.New("ACP MCP server must use exact IPv4 loopback HTTP")
		}
		if len(server.Headers) == 0 || len(server.Headers) > 8 {
			return errors.New("ACP MCP server requires bounded authentication headers")
		}
		for _, header := range server.Headers {
			if header.Name == "" || header.Value == "" || strings.ContainsAny(header.Name+header.Value, "\r\n\x00") {
				return errors.New("ACP MCP server header is invalid")
			}
		}
	}
	return nil
}

func mustJSON(value any) json.RawMessage {
	encoded, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return encoded
}

func normalizeExit(err error) error {
	var exit *exec.ExitError
	if err == nil || errors.As(err, &exit) && exit.ProcessState != nil && exit.ProcessState.Exited() {
		return nil
	}
	return err
}

type boundedBuffer struct {
	mu    sync.Mutex
	data  []byte
	limit int
}

// Write keeps the last limit bytes written.
func (buffer *boundedBuffer) Write(value []byte) (int, error) {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	buffer.data = append(buffer.data, value...)
	if len(buffer.data) > buffer.limit {
		buffer.data = append([]byte(nil), buffer.data[len(buffer.data)-buffer.limit:]...)
	}
	return len(value), nil
}

func (buffer *boundedBuffer) String() string {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	return fmt.Sprintf("%s", buffer.data)
}
