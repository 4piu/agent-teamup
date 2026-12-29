package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/usagepoll"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maximumNotifications = 4096
	maximumStderr        = 64 << 10
)

var (
	canonicalID           = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	activeWriterBusy      = regexp.MustCompile(`^thread(?: [0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})? already has an active writer$`)
	activeTurnMismatch    = regexp.MustCompile("^expected active turn id `([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})` but found `([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})`$")
	interruptTurnMismatch = regexp.MustCompile(`^expected active turn id ([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}) but found ([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})$`)
)

type LaunchOptions struct {
	// Usage receives model-free account reads and enables polling for this process.
	Usage func([]RuntimeLimitWindow)
	// UsageUnauthorized is called once when a usage read is refused for sign-in.
	UsageUnauthorized func(error)
	UsageFailure      func(error)
	Executable        string
	Args              []string
	Directory         string
	Environment       []string
	ExpectedVersion   string
	ConnectTimeout    time.Duration
	CloseGrace        time.Duration
}

type rpcResponse struct {
	receivedAt time.Time
	ID         json.RawMessage `json:"id"`
	Result     json.RawMessage `json:"result"`
	Error      *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

type pendingResponse struct {
	response rpcResponse
	err      error
}

type Controller struct {
	usage                func([]RuntimeLimitWindow)
	usageUnauthorized    func(error)
	usageFailure         func(error)
	usagePoll            *usagepoll.Poller
	cmd                  *nativeprocess.Command
	transport            messageTransport
	writeSlot            chan struct{}
	writeSlotSet         sync.Once
	mu                   sync.Mutex
	nextID               int64
	pending              map[string]chan pendingResponse
	runtime              RuntimeObservation
	notificationHistory  []Notification
	notificationSequence uint64
	notify               chan struct{}
	terminalErr          error
	wait                 chan error
	done                 chan struct{}
	closeGrace           time.Duration
	stderr               *boundedBuffer
	// exit is how the process ended; set before done is closed.
	exit      *nativeprocess.ProcessExit
	closeOnce sync.Once
	closeErr  error
	observed  map[string]ControllerObservation
	// loadable keeps, per thread this controller started or resumed, exactly
	// the settings it used, so a thread the server later unloads can be loaded
	// again unchanged.
	loadable         map[string]ResumeOptions
	expectedVersion  string
	transportOnly    bool
	unixSocketPath   string
	terminateOnClose bool
	// The pinned shared App Server broadcasts request_user_input to every
	// connected client, even though only the turn-initiating client may answer
	// it. The attachable manager has no request_user_input tool of its own, so
	// it validates and ignores that foreign request without replying. Dedicated
	// stdio controllers keep the stricter fail-closed behavior.
	ignoreSharedUserInput atomic.Bool
}

// UnixSocketPath returns the ephemeral manager-owned endpoint only for an
// attachable controller. Callers must keep it out of room history and durable
// public results; it ceases to be valid when the controller exits.
func (c *Controller) UnixSocketPath() string {
	if c == nil {
		return ""
	}
	return c.unixSocketPath
}

// ProcessIdentity returns the identity captured at launch.
func (c *Controller) ProcessIdentity() nativeprocess.Identity {
	if c == nil {
		return nativeprocess.Identity{}
	}
	return c.cmd.Identity()
}

// ProcessID returns the manager-owned App Server process identity. It is used
// for private acquisition lifecycle evidence; it is not a conversation or
// member identity and must never be persisted as one.
func (c *Controller) ProcessID() int {
	if c == nil || c.cmd == nil {
		return 0
	}
	return c.cmd.PID()
}

func Launch(ctx context.Context, options LaunchOptions) (_ *Controller, launchErr error) {
	started := false
	var processIdentity nativeprocess.Identity
	defer func() { launchErr = nativeprocess.WrapLaunchError(launchErr, started, processIdentity) }()
	if options.Executable == "" || (options.Directory != "" && !filepath.IsAbs(options.Directory)) {
		return nil, errors.New("executable and absolute launch directory are required")
	}
	if options.CloseGrace <= 0 {
		options.CloseGrace = 2 * time.Second
	}
	if options.CloseGrace > 30*time.Second {
		return nil, errors.New("close grace exceeds 30 seconds")
	}
	expectedVersion := options.ExpectedVersion
	cmd := nativeprocess.NewCommand(options.Executable, options.Args...)
	cmd.Dir = options.Directory
	if len(options.Environment) > 0 {
		cmd.Env = append([]string(nil), options.Environment...)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	controller := newController(newLineTransport(stdout, stdin), expectedVersion, options.CloseGrace, false)
	controller.cmd = cmd
	controller.usage = options.Usage
	controller.usageUnauthorized = options.UsageUnauthorized
	controller.usageFailure = options.UsageFailure
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	started = true
	processIdentity = cmd.Identity()
	go func() { _, _ = io.Copy(controller.stderr, stderr) }()
	go controller.readLoop()
	go func() {
		err := cmd.Wait()
		if err == nil {
			controller.fail(io.EOF)
		} else {
			controller.fail(err)
		}
		nativeprocess.PublishExit(controller.done, controller.wait, err)
	}()
	if err = controller.initialize(ctx); err != nil {
		controller.Close(context.Background())
		return nil, err
	}
	return controller, nil
}

func newController(transport messageTransport, expectedVersion string, closeGrace time.Duration, transportOnly bool) *Controller {
	return &Controller{
		transport: transport, nextID: 1, pending: make(map[string]chan pendingResponse),
		notify: make(chan struct{}), wait: make(chan error, 1), done: make(chan struct{}),
		closeGrace: closeGrace, stderr: &boundedBuffer{limit: maximumStderr},
		observed: make(map[string]ControllerObservation), loadable: make(map[string]ResumeOptions), expectedVersion: expectedVersion,
		transportOnly: transportOnly,
	}
}

func connectTransportController(ctx context.Context, transport messageTransport, expectedVersion string, closeGrace time.Duration) (*Controller, error) {
	if transport == nil {
		return nil, errors.New("transport is required")
	}
	if closeGrace <= 0 {
		closeGrace = 2 * time.Second
	}
	if closeGrace > 30*time.Second {
		return nil, errors.New("close grace exceeds 30 seconds")
	}
	controller := newController(transport, expectedVersion, closeGrace, true)
	go controller.readLoop()
	if err := controller.initialize(ctx); err != nil {
		_ = controller.Close(context.Background())
		return nil, err
	}
	return controller, nil
}

func hostPlatformOS() string {
	if runtime.GOOS == "darwin" {
		return "macos"
	}
	return runtime.GOOS
}

func (c *Controller) initialize(ctx context.Context) error {
	var initialized struct{ UserAgent, PlatformFamily, PlatformOs, CodexHome string }
	if err := c.call(ctx, "initialize", map[string]any{"clientInfo": map[string]string{"name": "teamup-session-manager", "version": "1"}, "capabilities": map[string]any{"experimentalApi": true}}, &initialized, false); err != nil {
		return err
	}
	if initialized.UserAgent == "" || initialized.PlatformOs != hostPlatformOS() || !filepath.IsAbs(initialized.CodexHome) {
		return &ControllerError{Kind: ErrorProtocol, Method: "initialize", Message: "incompatible App Server identity"}
	}
	if err := c.write(ctx, map[string]any{"method": "initialized", "params": map[string]any{}}); err != nil {
		return err
	}
	if c.usage != nil {
		c.startUsageReadings()
	}
	return nil
}

type controllerEnvelope struct {
	Thread          json.RawMessage    `json:"thread"`
	CWD             string             `json:"cwd"`
	Model           string             `json:"model"`
	ReasoningEffort *string            `json:"reasoningEffort"`
	Sandbox         SandboxObservation `json:"sandbox"`
	ApprovalPolicy  string             `json:"approvalPolicy"`
}

func (c *Controller) Start(ctx context.Context, options StartOptions) (ControllerObservation, error) {
	if err := validateControls(options.CWD, options.Model, options.ReasoningEffort, options.Sandbox); err != nil {
		return ControllerObservation{}, err
	}
	config := copyConfig(options.Config)
	if options.ReasoningEffort != "" {
		config["model_reasoning_effort"] = options.ReasoningEffort
	}
	params := map[string]any{"cwd": options.CWD, "ephemeral": options.Ephemeral, "sessionStartSource": "startup", "approvalPolicy": "never", "sandbox": options.Sandbox, "config": config}
	if options.Model != "" {
		params["model"] = options.Model
	}
	if options.BaseInstructions != "" {
		params["baseInstructions"] = options.BaseInstructions
	}
	var envelope controllerEnvelope
	if err := c.call(ctx, "thread/start", params, &envelope, true); err != nil {
		return ControllerObservation{}, err
	}
	observation, err := decodeObservation(envelope, "", options.CWD, options.Model, options.ReasoningEffort, options.Sandbox, c.version(), true)
	if err != nil {
		return ControllerObservation{}, effectProtocolError(err)
	}
	c.mu.Lock()
	c.observed[observation.Thread.ID] = observation
	if !options.Ephemeral {
		c.loadable[observation.Thread.ID] = ResumeOptions{ThreadID: observation.Thread.ID, CWD: options.CWD, Model: options.Model,
			ReasoningEffort: options.ReasoningEffort, Sandbox: options.Sandbox, Config: copyConfig(options.Config)}
	}
	c.mu.Unlock()
	return observation, nil
}

// Compact invokes the app-server's native compaction once. A server that does
// not support this method returns its native refusal; no substitute turn or
// retry is sent.
func (c *Controller) Compact(ctx context.Context, threadID string) (any, error) {
	if !canonicalID.MatchString(threadID) {
		return nil, errors.New("compact requires exact thread ID")
	}
	var result any
	err := c.call(ctx, "thread/compact/start", map[string]any{"threadId": threadID}, &result, true)
	return result, err
}

func (c *Controller) Resume(ctx context.Context, options ResumeOptions) (ControllerObservation, error) {
	if !canonicalID.MatchString(options.ThreadID) {
		return ControllerObservation{}, errors.New("resume requires exact thread ID")
	}
	if err := validateControls(options.CWD, options.Model, options.ReasoningEffort, options.Sandbox); err != nil {
		return ControllerObservation{}, err
	}
	config := copyConfig(options.Config)
	if options.ReasoningEffort != "" {
		config["model_reasoning_effort"] = options.ReasoningEffort
	}
	params := map[string]any{"threadId": options.ThreadID, "cwd": options.CWD, "excludeTurns": false, "approvalPolicy": "never", "sandbox": options.Sandbox, "config": config}
	if options.Model != "" {
		params["model"] = options.Model
	}
	var envelope controllerEnvelope
	if err := c.call(ctx, "thread/resume", params, &envelope, true); err != nil {
		return ControllerObservation{}, err
	}
	observation, err := decodeObservation(envelope, options.ThreadID, options.CWD, options.Model, options.ReasoningEffort, options.Sandbox, c.version(), false)
	if err != nil {
		return ControllerObservation{}, effectProtocolError(err)
	}
	c.mu.Lock()
	c.observed[observation.Thread.ID] = observation
	loaded := options
	loaded.Config = copyConfig(options.Config)
	c.loadable[observation.Thread.ID] = loaded
	c.mu.Unlock()
	return observation, nil
}

func (c *Controller) Read(ctx context.Context, threadID string, includeTurns bool) (Thread, error) {
	if !canonicalID.MatchString(threadID) {
		return Thread{}, errors.New("invalid exact thread ID")
	}
	var envelope struct {
		Thread json.RawMessage `json:"thread"`
	}
	if err := c.call(ctx, "thread/read", map[string]any{"threadId": threadID, "includeTurns": includeTurns}, &envelope, false); err != nil {
		return Thread{}, err
	}
	return decodeThreadVersion(envelope.Thread, threadID, "", c.version())
}

func (c *Controller) version() string {
	return c.expectedVersion
}

// HasDurableUserItem checks the persisted thread projection for the exact
// client correlation submitted with turn/start. A start response or live item
// notification alone is not durable evidence on the pinned Codex version.
func HasDurableUserItem(thread Thread, turnID, correlation string) (bool, error) {
	if !canonicalID.MatchString(thread.ID) || !canonicalID.MatchString(turnID) || !validBounded(correlation, 256) {
		return false, errors.New("invalid durable correlation query")
	}
	for _, turn := range thread.Turns {
		if turn.ID != turnID {
			continue
		}
		var items []struct {
			Type     string  `json:"type"`
			ClientID *string `json:"clientId"`
		}
		if len(turn.Items) == 0 || json.Unmarshal(turn.Items, &items) != nil {
			return false, &ControllerError{Kind: ErrorProtocol, Method: "thread/read", Message: "invalid persisted turn items"}
		}
		matches := 0
		for _, item := range items {
			if item.Type == "userMessage" && item.ClientID != nil && *item.ClientID == correlation {
				matches++
			}
		}
		if matches > 1 {
			return false, &ControllerError{Kind: ErrorProtocol, Method: "thread/read", Message: "duplicate persisted correlation"}
		}
		return matches == 1, nil
	}
	return false, nil
}

// FindDurableUserItem locates one persisted turn by the manager correlation
// when a crash happened before its native turn ID could be journaled.
func FindDurableUserItem(thread Thread, correlation string) (Turn, bool, error) {
	if !canonicalID.MatchString(thread.ID) || !validBounded(correlation, 256) {
		return Turn{}, false, errors.New("invalid durable correlation query")
	}
	var matched Turn
	matches := 0
	for _, turn := range thread.Turns {
		var items []struct {
			Type     string  `json:"type"`
			ClientID *string `json:"clientId"`
		}
		if len(turn.Items) == 0 || json.Unmarshal(turn.Items, &items) != nil {
			return Turn{}, false, &ControllerError{Kind: ErrorProtocol, Method: "thread/read", Message: "invalid persisted turn items"}
		}
		for _, item := range items {
			if item.Type == "userMessage" && item.ClientID != nil && *item.ClientID == correlation {
				matches++
				matched = turn
			}
		}
	}
	if matches > 1 {
		return Turn{}, false, &ControllerError{Kind: ErrorProtocol, Method: "thread/read", Message: "duplicate persisted correlation"}
	}
	return matched, matches == 1, nil
}

func (c *Controller) StartOnboarding(ctx context.Context, threadID, correlation, text string) (Turn, error) {
	return c.StartTurn(ctx, threadID, correlation, text)
}

// StartTurn submits one user message to the exact loaded thread and returns
// once Codex acknowledges a new turn. It does not wait for task completion.
func (c *Controller) StartTurn(ctx context.Context, threadID, correlation, text string) (Turn, error) {
	if !canonicalID.MatchString(threadID) || !validBounded(correlation, 256) || text == "" || strings.ContainsRune(text, '\x00') {
		return Turn{}, errors.New("invalid turn-start input")
	}
	var envelope struct {
		Turn Turn `json:"turn"`
	}
	c.mu.Lock()
	observation, ok := c.observed[threadID]
	c.mu.Unlock()
	if !ok {
		return Turn{}, errors.New("thread controls are not available")
	}
	params := map[string]any{"threadId": threadID, "clientUserMessageId": correlation, "input": []map[string]any{{"type": "text", "text": text}}, "approvalPolicy": "never", "sandboxPolicy": observation.SandboxPolicy}
	if err := c.call(ctx, "turn/start", params, &envelope, true); err != nil {
		return Turn{}, err
	}
	if err := validateTurn(envelope.Turn); err != nil {
		return Turn{}, effectProtocolError(err)
	}
	return envelope.Turn, nil
}

func (c *Controller) WaitTurnTerminal(ctx context.Context, threadID, turnID string) (Turn, error) {
	if !canonicalID.MatchString(threadID) || !canonicalID.MatchString(turnID) {
		return Turn{}, errors.New("invalid thread or turn ID")
	}
	var cursor uint64
	for {
		c.mu.Lock()
		gap := len(c.notificationHistory) > 0 && c.notificationHistory[0].Sequence > cursor+1
		for _, event := range c.notificationHistory {
			if event.Sequence <= cursor {
				continue
			}
			if event.Method != "turn/completed" {
				continue
			}
			var value struct {
				ThreadID string `json:"threadId"`
				Turn     Turn   `json:"turn"`
			}
			if json.Unmarshal(event.Params, &value) == nil && value.ThreadID == threadID && value.Turn.ID == turnID {
				c.mu.Unlock()
				if err := validateTurn(value.Turn); err != nil {
					return Turn{}, effectProtocolError(err)
				}
				if !value.Turn.Terminal() {
					return Turn{}, &ControllerError{Kind: ErrorProtocol, Method: "turn/completed", Message: "notification carried non-terminal turn", OutcomeUnknown: true}
				}
				return value.Turn, nil
			}
		}
		cursor = c.notificationSequence
		terminal := c.terminalErr
		notify := c.notify
		c.mu.Unlock()
		if gap {
			// A retained exact terminal is sufficient even if unrelated earlier
			// events were evicted. Otherwise read the exact native turn, without
			// replaying input or treating thread idleness as turn completion.
			thread, err := c.Read(ctx, threadID, true)
			if err != nil {
				if native, ok := AsControllerError(err); ok {
					failure := *native
					failure.DefiniteNoEffect, failure.OutcomeUnknown = false, true
					failure.Message = "terminal observation gap could not be reconciled: " + native.Message
					return Turn{}, &failure
				}
				return Turn{}, &ControllerError{Kind: ErrorProtocol, Method: "turn/completed", Message: "terminal observation gap could not be reconciled", OutcomeUnknown: true, Cause: err}
			}
			for _, turn := range thread.Turns {
				if turn.ID == turnID && turn.Terminal() {
					return turn, nil
				}
			}
		}
		if terminal != nil {
			return Turn{}, &ControllerError{Kind: ErrorTransport, Method: "turn/completed", Message: "transport ended before terminal observation", OutcomeUnknown: true, Cause: terminal}
		}
		select {
		case <-ctx.Done():
			return Turn{}, &ControllerError{Kind: ErrorTimeout, Method: "turn/completed", Message: ctx.Err().Error(), OutcomeUnknown: true, Cause: ctx.Err()}
		case <-notify:
		}
	}
}

// NotificationCursor returns the latest sequence already observed by this
// controller. WaitNotificationAfter is non-destructive, so a background state
// observer cannot steal terminal notifications from request-specific waiters.
func (c *Controller) NotificationCursor() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.notificationSequence
}

func (c *Controller) WaitNotificationAfter(ctx context.Context, cursor uint64) (Notification, error) {
	for {
		c.mu.Lock()
		if cursor > c.notificationSequence {
			c.mu.Unlock()
			return Notification{}, &ControllerError{Kind: ErrorProtocol, Method: "notification", Message: "notification cursor is ahead of the controller"}
		}
		if len(c.notificationHistory) > 0 && c.notificationHistory[0].Sequence > cursor+1 {
			c.mu.Unlock()
			return Notification{}, &ControllerError{Kind: ErrorProtocol, Method: "notification", Message: "notification history has an observation gap"}
		}
		for _, event := range c.notificationHistory {
			if event.Sequence > cursor {
				c.mu.Unlock()
				return event, nil
			}
		}
		terminal := c.terminalErr
		notify := c.notify
		c.mu.Unlock()
		if terminal != nil {
			return Notification{}, &ControllerError{Kind: ErrorTransport, Method: "notification", Message: "transport ended", Cause: terminal}
		}
		select {
		case <-ctx.Done():
			return Notification{}, &ControllerError{Kind: ErrorTimeout, Method: "notification", Message: ctx.Err().Error(), Cause: ctx.Err()}
		case <-notify:
		}
	}
}

// Exit reports how the process ended once Done is closed, and nil before.
func (c *Controller) Exit() *nativeprocess.ProcessExit {
	select {
	case <-c.done:
		return c.exit
	default:
		return nil
	}
}

// EndedWith returns err as the failure of a process that ended on its own
// (an exit with its standard error), and err unchanged when the process still
// runs or the caller's context ended first. A controller that has already
// failed has a process that is ending, so that exit is waited for briefly.
func (c *Controller) EndedWith(ctx context.Context, err error) error {
	if ctx.Err() != nil || c.cmd == nil {
		return err
	}
	select {
	case <-c.done:
		return c.endedErr(err)
	default:
	}
	wait := time.Duration(0)
	c.mu.Lock()
	if c.terminalErr != nil {
		wait = 2 * nativeprocess.StderrDrainBound
	}
	c.mu.Unlock()
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-c.done:
		return c.endedErr(err)
	case <-timer.C:
	}
	return err
}

// endedErr is err as the end of the process, once done is closed.
func (c *Controller) endedErr(err error) error {
	if c.exit == nil {
		return err
	}
	return &nativeprocess.ProcessExit{Wait: c.exit.Wait, Stderr: c.exit.Stderr, Err: err}
}

// Stderr returns the bounded diagnostic tail captured from the owned process.
// A caller must redact it before including it in a public result.
func (c *Controller) Stderr() string { return c.stderr.String() }

// Done closes when the owned App Server process or transport-only controller
// exits. It carries no liveness inference about the native conversation or
// Teamup member.
func (c *Controller) Done() <-chan struct{} { return c.done }

func (c *Controller) Close(ctx context.Context) error {
	c.closeOnce.Do(func() {
		if c.transport != nil {
			c.closeErr = c.transport.Close()
		}
		if c.transportOnly {
			select {
			case <-c.done:
			case <-ctx.Done():
				c.closeErr = errors.Join(c.closeErr, ctx.Err())
			case <-time.After(c.closeGrace):
				c.closeErr = errors.Join(c.closeErr, errors.New("App Server transport did not close"))
			}
			return
		}
		if c.terminateOnClose && c.cmd.PID() != 0 {
			_ = c.cmd.Terminate()
		}
		timer := time.NewTimer(c.closeGrace)
		defer timer.Stop()
		if nativeprocess.TerminateEndsGroup && c.terminateOnClose {
			c.closeErr = c.awaitJobExit(timer)
			return
		}
		select {
		case err := <-c.wait:
			c.closeErr = normalizeExit(err)
			return
		case <-ctx.Done():
		case <-timer.C:
		}
		if nativeprocess.TerminateEndsGroup {
			_ = c.cmd.Terminate()
			timer.Reset(c.closeGrace)
			c.closeErr = c.awaitJobExit(timer)
			return
		}
		if c.cmd.PID() != 0 {
			_ = c.cmd.Terminate()
		}
		timer.Reset(c.closeGrace)
		select {
		case err := <-c.wait:
			c.closeErr = normalizeExit(err)
			return
		case <-ctx.Done():
		case <-timer.C:
		}
		if c.cmd.PID() != 0 {
			_ = c.cmd.Kill()
		}
		select {
		case err := <-c.wait:
			c.closeErr = normalizeExit(err)
		case <-time.After(c.closeGrace):
			c.closeErr = errors.New("App Server did not exit after SIGKILL")
		}
	})
	return c.closeErr
}

func (c *Controller) awaitJobExit(timer *time.Timer) error {
	select {
	case <-c.wait:
		return nil
	case <-timer.C:
		return errors.New("App Server did not exit after SIGKILL")
	}
}

func (c *Controller) call(ctx context.Context, method string, params any, target any, effect bool) error {
	id := c.reserve()
	key := fmt.Sprint(id)
	responseChannel := make(chan pendingResponse, 1)
	c.mu.Lock()
	if c.terminalErr != nil {
		err := c.terminalErr
		c.mu.Unlock()
		return &ControllerError{Kind: ErrorTransport, Method: method, Message: "transport is closed", DefiniteNoEffect: true, Cause: err}
	}
	c.pending[key] = responseChannel
	c.mu.Unlock()
	if err := c.write(ctx, map[string]any{"id": id, "method": method, "params": params}); err != nil {
		c.removePending(key)
		kind := ErrorTransport
		if ctx.Err() != nil {
			kind = ErrorTimeout
		}
		return &ControllerError{Kind: kind, Method: method, Message: "request write failed", OutcomeUnknown: effect, Cause: err}
	}
	select {
	case received := <-responseChannel:
		if received.err != nil {
			return &ControllerError{Kind: ErrorTransport, Method: method, Message: "response was lost", OutcomeUnknown: effect, Cause: received.err}
		}
		if received.response.Error != nil {
			return classifyRPCError(method, effect, received.response.Error.Code, received.response.Error.Message)
		}
		if len(received.response.Result) == 0 {
			return &ControllerError{Kind: ErrorProtocol, Method: method, Message: "missing result", OutcomeUnknown: effect}
		}
		if err := json.Unmarshal(received.response.Result, target); err != nil {
			return &ControllerError{Kind: ErrorProtocol, Method: method, Message: "invalid result", OutcomeUnknown: effect, Cause: err}
		}
		if observed, ok := target.(interface{ received(time.Time) }); ok {
			observed.received(received.response.receivedAt)
		}
		return nil
	case <-ctx.Done():
		c.removePending(key)
		return &ControllerError{Kind: ErrorTimeout, Method: method, Message: ctx.Err().Error(), OutcomeUnknown: effect, Cause: ctx.Err()}
	}
}

func (c *Controller) reserve() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	id := c.nextID
	c.nextID++
	return id
}
func (c *Controller) removePending(key string) { c.mu.Lock(); delete(c.pending, key); c.mu.Unlock() }
func (c *Controller) writerSlot() chan struct{} {
	c.writeSlotSet.Do(func() { c.writeSlot = make(chan struct{}, 1) })
	return c.writeSlot
}

func (c *Controller) write(ctx context.Context, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	slot := c.writerSlot()
	select {
	case slot <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-slot }()
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.transport == nil {
		return errors.New("App Server transport is unavailable")
	}
	return c.transport.WriteMessage(ctx, data)
}

func (c *Controller) readLoop() {
	if c.transportOnly {
		defer func() {
			c.mu.Lock()
			terminal := c.terminalErr
			c.mu.Unlock()
			nativeprocess.PublishExit(c.done, c.wait, terminal)
		}()
	}
	for {
		if c.transport == nil {
			c.fail(errors.New("App Server transport is unavailable"))
			return
		}
		line, err := c.transport.ReadMessage()
		if err != nil {
			c.fail(err)
			return
		}
		receivedAt := time.Now().UTC()
		var header struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(line, &header); err != nil {
			c.fail(&ControllerError{Kind: ErrorProtocol, Message: "malformed App Server message", Cause: err})
			return
		}
		if len(header.ID) > 0 {
			if header.Method != "" {
				if c.ignoreSharedUserInput.Load() && header.Method == "item/tool/requestUserInput" {
					if valid, reason := validSharedUserInputRequest(header.ID, header.Params); valid {
						continue
					} else {
						c.fail(&ControllerError{Kind: ErrorProtocol, Method: header.Method, Message: "unexpected server request", Cause: errors.New(reason)})
						return
					}
				}
				c.fail(&ControllerError{Kind: ErrorProtocol, Method: header.Method, Message: "unexpected server request"})
				return
			}
			var response rpcResponse
			if err := json.Unmarshal(line, &response); err != nil {
				c.fail(err)
				return
			}
			if !validResponseID(response.ID) || (len(response.Result) > 0) == (response.Error != nil) {
				c.fail(&ControllerError{Kind: ErrorProtocol, Message: "invalid App Server response envelope"})
				return
			}
			key := string(response.ID)
			c.mu.Lock()
			pending := c.pending[key]
			delete(c.pending, key)
			c.mu.Unlock()
			// A response can race a caller-side cancellation after its pending
			// entry is removed. It is syntactically valid but no longer has a
			// waiter, so ignore it without poisoning the shared transport.
			if pending != nil {
				response.receivedAt = receivedAt
				pending <- pendingResponse{response: response}
			}
			continue
		}
		if header.Method == "" {
			c.fail(&ControllerError{Kind: ErrorProtocol, Message: "message has neither ID nor method"})
			return
		}
		c.observeRuntime(header.Method, header.Params, receivedAt)
		c.mu.Lock()
		c.notificationSequence++
		notification := Notification{ObservedAt: receivedAt, Sequence: c.notificationSequence, Method: header.Method, Params: append(json.RawMessage(nil), header.Params...), Raw: append(json.RawMessage(nil), line...)}
		if len(c.notificationHistory) == maximumNotifications {
			copy(c.notificationHistory, c.notificationHistory[1:])
			c.notificationHistory[maximumNotifications-1] = notification
		} else {
			c.notificationHistory = append(c.notificationHistory, notification)
		}
		close(c.notify)
		c.notify = make(chan struct{})
		poller := c.usagePoll
		c.mu.Unlock()
		if header.Method == "turn/completed" {
			poller.Trigger()
		}
	}
}

func validSharedUserInputRequest(id, params json.RawMessage) (bool, string) {
	if !validServerRequestID(id) {
		return false, "invalid request id"
	}
	var request struct {
		ThreadID  string            `json:"threadId"`
		TurnID    string            `json:"turnId"`
		ItemID    string            `json:"itemId"`
		Questions []json.RawMessage `json:"questions"`
	}
	if json.Unmarshal(params, &request) != nil {
		return false, "invalid params"
	}
	if !canonicalID.MatchString(request.ThreadID) {
		return false, "invalid thread id"
	}
	if !canonicalID.MatchString(request.TurnID) {
		return false, "invalid turn id"
	}
	if request.ItemID == "" || len(request.ItemID) > 256 {
		return false, "invalid item id"
	}
	if len(request.Questions) == 0 {
		return false, "missing questions"
	}
	return true, ""
}

func validServerRequestID(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return false
	}
	var integerID int64
	if json.Unmarshal(trimmed, &integerID) == nil {
		return true
	}
	var id string
	return json.Unmarshal(trimmed, &id) == nil && id != "" && len(id) <= 256
}

func (c *Controller) fail(err error) {
	c.mu.Lock()
	if c.terminalErr == nil {
		c.terminalErr = err
	}
	pending := c.pending
	c.pending = make(map[string]chan pendingResponse)
	close(c.notify)
	c.notify = make(chan struct{})
	c.mu.Unlock()
	for _, channel := range pending {
		channel <- pendingResponse{err: err}
	}
}

func decodeThread(raw json.RawMessage, wantedID, wantedCWD string) (Thread, error) {
	return decodeThreadVersion(raw, wantedID, wantedCWD, "")
}

func decodeThreadVersion(raw json.RawMessage, wantedID, wantedCWD, expectedVersion string) (Thread, error) {
	var thread Thread
	if len(raw) == 0 || json.Unmarshal(raw, &thread) != nil || !canonicalID.MatchString(thread.ID) || thread.SessionID != thread.ID || !validRootSource(thread.Source) || thread.ParentThreadID != nil {
		return Thread{}, &ControllerError{Kind: ErrorProtocol, Message: "invalid thread response"}
	}
	if wantedID != "" && thread.ID != wantedID {
		return Thread{}, &ControllerError{Kind: ErrorProtocol, Message: "native thread identity changed"}
	}
	if wantedCWD != "" && thread.CWD != wantedCWD {
		return Thread{}, &ControllerError{Kind: ErrorProtocol, Message: "native cwd changed"}
	}
	if thread.Model != nil && !validBounded(*thread.Model, 128) {
		return Thread{}, &ControllerError{Kind: ErrorProtocol, Message: "invalid thread model"}
	}
	if thread.ReasoningEffort != nil && !validBounded(*thread.ReasoningEffort, 64) {
		return Thread{}, &ControllerError{Kind: ErrorProtocol, Message: "invalid thread reasoning effort"}
	}
	switch thread.Status.Type {
	case "idle", "active", "notLoaded", "systemError":
	default:
		return Thread{}, &ControllerError{Kind: ErrorProtocol, Message: "invalid thread status"}
	}
	thread.Raw = append(json.RawMessage(nil), raw...)
	for _, turn := range thread.Turns {
		if err := validateTurn(turn); err != nil {
			return Thread{}, err
		}
	}
	return thread, nil
}

func validRootSource(source string) bool {
	switch source {
	case "cli", "vscode", "exec", "appServer":
		return true
	default:
		return false
	}
}

func decodeObservation(envelope controllerEnvelope, wantedID, wantedCWD, wantedModel, wantedEffort, wantedSandbox, expectedVersion string, requireThreadCWD bool) (ControllerObservation, error) {
	threadCWD := ""
	if requireThreadCWD {
		threadCWD = wantedCWD
	}
	thread, err := decodeThreadVersion(envelope.Thread, wantedID, threadCWD, expectedVersion)
	if err != nil {
		return ControllerObservation{}, err
	}
	effectiveSandbox := sandboxModeFromResponse(envelope.Sandbox.Type)
	if (requireThreadCWD && envelope.CWD != thread.CWD) || envelope.CWD != wantedCWD || (wantedModel != "" && envelope.Model != wantedModel) || envelope.ApprovalPolicy != "never" || effectiveSandbox != wantedSandbox {
		return ControllerObservation{}, &ControllerError{Kind: ErrorProtocol, Message: "effective controller settings differ from requested profile", OutcomeUnknown: true}
	}
	if wantedEffort != "" && (envelope.ReasoningEffort == nil || *envelope.ReasoningEffort != wantedEffort) {
		return ControllerObservation{}, &ControllerError{Kind: ErrorProtocol, Message: "effective reasoning effort differs from requested profile", OutcomeUnknown: true}
	}
	if (envelope.Model != "" && !validBounded(envelope.Model, 128)) || (envelope.ReasoningEffort != nil && !validBounded(*envelope.ReasoningEffort, 64)) {
		return ControllerObservation{}, &ControllerError{Kind: ErrorProtocol, Message: "invalid current controller settings", OutcomeUnknown: true}
	}
	return ControllerObservation{Thread: thread, CWD: envelope.CWD, Model: envelope.Model, ReasoningEffort: envelope.ReasoningEffort, Sandbox: effectiveSandbox, SandboxPolicy: envelope.Sandbox, ApprovalPolicy: envelope.ApprovalPolicy}, nil
}
func validateControls(cwd, model, effort, sandbox string) error {
	if err := validateCanonicalDirectory(cwd); err != nil {
		return errors.New("controller cwd must be canonical and absolute")
	}
	if model != "" && !validBounded(model, 128) {
		return errors.New("invalid explicit model")
	}
	if effort != "" && !validBounded(effort, 64) {
		return errors.New("invalid explicit reasoning effort")
	}
	switch sandbox {
	case "danger-full-access", "workspace-write", "read-only":
		return nil
	default:
		return errors.New("explicit sandbox is required")
	}
}
func validateCanonicalDirectory(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("path is not absolute and clean")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return errors.New("path is not canonical")
	}
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return errors.New("path is not an existing directory")
	}
	return nil
}
func sandboxModeFromResponse(responseType string) string {
	switch responseType {
	case "dangerFullAccess":
		return "danger-full-access"
	case "workspaceWrite":
		return "workspace-write"
	case "readOnly":
		return "read-only"
	}
	return ""
}
func copyConfig(source map[string]any) map[string]any {
	result := make(map[string]any, len(source)+1)
	for key, value := range source {
		result[key] = value
	}
	return result
}
func validResponseID(raw json.RawMessage) bool {
	var id int64
	return len(raw) > 0 && json.Unmarshal(raw, &id) == nil && id > 0
}
func classifyRPCError(method string, effect bool, code int, message string) error {
	kind := ErrorRPC
	definite := !effect
	if code == -32601 || code == -32602 {
		definite = true
	}
	if method == "thread/start" && code == -32600 &&
		strings.TrimSpace(message) == "failed to load configuration: invalid transport\nin `mcp_servers.teamup`" {
		kind = ErrorMissingTeamupTransport
		definite = true
	}
	if method == "thread/resume" && code == -32600 && (activeWriterBusy.MatchString(message) || message == "thread not found") {
		definite = true
		if activeWriterBusy.MatchString(message) {
			kind = ErrorBusy
		}
	}
	if method == "turn/start" && code == -32600 && (message == "thread not loaded" || message == "thread already has an active turn") {
		definite = true
	}
	if method == "turn/steer" && code == -32600 && (message == "thread not loaded" || message == "thread has no active turn" || message == "expected turn does not match active turn" || activeTurnMismatch.MatchString(message)) {
		definite = true
	}
	if method == "turn/interrupt" && code == -32600 && (message == "thread not loaded" || message == "thread has no active turn" || message == "turn does not match active turn" || interruptTurnMismatch.MatchString(message)) {
		definite = true
	}
	if method == "thread/settings/update" && code == -32600 && message == "thread not loaded" {
		definite = true
	}
	return &ControllerError{Kind: kind, Method: method, Code: code, Message: message, DefiniteNoEffect: definite, OutcomeUnknown: effect && !definite}
}
func effectProtocolError(err error) error {
	var native *ControllerError
	if errors.As(err, &native) {
		copy := *native
		copy.DefiniteNoEffect = false
		copy.OutcomeUnknown = true
		return &copy
	}
	return &ControllerError{Kind: ErrorProtocol, Message: err.Error(), OutcomeUnknown: true, Cause: err}
}

func (s *SandboxObservation) UnmarshalJSON(data []byte) error {
	var shape struct {
		Type string `json:"type"`
	}
	if len(data) == 0 || json.Unmarshal(data, &shape) != nil || shape.Type == "" {
		return errors.New("invalid sandbox observation")
	}
	s.Type = shape.Type
	s.Raw = append(s.Raw[:0], data...)
	return nil
}

func (s SandboxObservation) MarshalJSON() ([]byte, error) {
	if len(s.Raw) != 0 {
		return append([]byte(nil), s.Raw...), nil
	}
	return json.Marshal(struct {
		Type string `json:"type"`
	}{Type: s.Type})
}
func validateTurn(turn Turn) error {
	if !canonicalID.MatchString(turn.ID) {
		return &ControllerError{Kind: ErrorProtocol, Message: "invalid turn ID"}
	}
	switch turn.Status {
	case "completed", "interrupted", "failed", "inProgress":
		return nil
	default:
		return &ControllerError{Kind: ErrorProtocol, Message: "invalid turn status"}
	}
}
func validBounded(value string, maximum int) bool {
	return value != "" && len(value) <= maximum && strings.TrimSpace(value) == value && !strings.ContainsRune(value, 0)
}
func normalizeExit(err error) error {
	if err == nil {
		return nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ProcessState.ExitCode() == 0 {
		return nil
	}
	return err
}

type boundedBuffer struct {
	mu    sync.Mutex
	data  []byte
	limit int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.data = append(b.data, p...)
	if len(b.data) > b.limit {
		b.data = append([]byte(nil), b.data[len(b.data)-b.limit:]...)
	}
	return len(p), nil
}
func (b *boundedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(append([]byte(nil), b.data...))
}
