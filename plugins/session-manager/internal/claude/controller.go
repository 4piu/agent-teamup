package claude

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/usagepoll"
)

const (
	maximumLine                = 24 << 20
	maximumStderr              = 64 << 10
	directMessageDispatchBound = 10 * time.Second
)

var canonicalID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type delivery struct {
	sessionID string
	state     string
	queued    bool
	started   bool
	result    *Result
}

type Controller struct {
	commands []adapter.AppCommand
	cmd      *nativeprocess.Command
	// turn is the record of the turn in progress (limit.go), guarded by mu.
	turn  turnRecord
	stdin io.WriteCloser
	// writeSlot admits one writer at a time to stdin. It is a one-slot
	// semaphore rather than a mutex so a control request can stop waiting
	// for it when its context ends (writeControl in configuration.go).
	writeSlot    chan struct{}
	writeSlotSet sync.Once
	mu           sync.Mutex
	deliveries   map[string]*delivery
	controls     map[string]chan controlOutcome
	sessionID    string
	capabilities map[string]bool
	initialized  bool
	// terminated is set when terminate signals the process on purpose after a stream violation.
	terminated atomic.Bool
	nativeTurn bool
	landing    <-chan struct{}
	// configuring is set while SetModel's switch and readback run, so
	// Submit refuses new native input until they end (configuration.go).
	configuring bool
	// nativeCommands holds the command UUIDs Claude opened itself (a cron
	// or ScheduleWakeup turn) that have not yet ended.
	nativeCommands map[string]bool
	// runtime is what this native process's stream reported, recorded by
	// observeInitLocked, observeAssistantLocked and observeResultLocked.
	runtime Runtime
	// freshSample is set when a root sample is accepted and cleared by the
	// next result, so a result joins its window only to a sample taken
	// since the previous result and never re-dates an older one.
	freshSample        bool
	notify             chan struct{}
	terminalErr        error
	failureObservation FailureObservation
	wait               chan error
	done               chan struct{}
	closeGrace         time.Duration
	stderr             *boundedBuffer
	closeOnce          sync.Once
	closeErr           error
	managed            bool
	observe            func(string, error)
	limited            func(LimitedTurn)
	usage              func([]UsageWindow)
	usagePoll          *usagepoll.Poller
	usageFailure       func(error)
	frame              func(json.RawMessage)
	transcript         func(string) string
	idle               func(request, note string)
	failed             func(err error, request, note string)
	taken              func(string)
}

// ProcessIdentity returns the identity captured at launch.
func (c *Controller) ProcessIdentity() nativeprocess.Identity {
	if c == nil {
		return nativeprocess.Identity{}
	}
	return c.cmd.Identity()
}

// ProcessID returns the launched native controller's PID, or zero before launch.
func (c *Controller) ProcessID() int {
	if c == nil || c.cmd == nil {
		return 0
	}
	return c.cmd.PID()
}

type streamEnvelope struct {
	Type            string          `json:"type"`
	Subtype         string          `json:"subtype"`
	State           string          `json:"state"`
	SessionID       string          `json:"session_id"`
	CommandUUID     string          `json:"command_uuid"`
	UUID            string          `json:"uuid"`
	UserMessageUUID messageIDField  `json:"user_message_uuid"`
	Capabilities    []string        `json:"capabilities"`
	TerminalReason  string          `json:"terminal_reason"`
	Result          string          `json:"result"`
	IsError         bool            `json:"is_error"`
	Error           json.RawMessage `json:"error"`
	NumTurns        json.RawMessage `json:"num_turns"`
	Message         json.RawMessage `json:"message"`
	Response        json.RawMessage `json:"response"`
	// An optional init marker. Keep it raw so malformed markers do not end the stream.
	UserMessageUUIDs json.RawMessage `json:"user_message_uuids"`
	// Telemetry stays raw here and is decoded per item by the observe
	// functions below, so a malformed value never fails this decode and
	// ends the stream.
	ParentToolUseID   parentToolUseField `json:"parent_tool_use_id"`
	Model             json.RawMessage    `json:"model"`
	ClaudeCodeVersion json.RawMessage    `json:"claude_code_version"`
	TotalCostUSD      json.RawMessage    `json:"total_cost_usd"`
	ModelUsage        json.RawMessage    `json:"modelUsage"`
	RateLimitInfo     json.RawMessage    `json:"rate_limit_info"`
}

// messageIDField records whether user_message_uuid was present at all, so an
// absent key (a turn Claude started itself) differs from an explicit null.
type messageIDField struct {
	present bool
	value   *string
}

func (field *messageIDField) UnmarshalJSON(data []byte) error {
	field.present = true
	if string(data) == "null" {
		return nil
	}
	var value string
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	field.value = &value
	return nil
}

type controlOutcome struct {
	observedAt time.Time
	subtype    string
	message    string
	// code is the native error_code of an error answer, when it has a
	// valid one; payload is the response object of a success answer.
	code    string
	payload json.RawMessage
	err     error
}

func Launch(ctx context.Context, options LaunchOptions) (_ *Controller, launchErr error) {
	started := false
	var processIdentity nativeprocess.Identity
	defer func() { launchErr = nativeprocess.WrapLaunchError(launchErr, started, processIdentity) }()
	if options.Executable == "" || options.Directory == "" || !filepath.IsAbs(options.Directory) {
		return nil, errors.New("executable and absolute launch directory are required")
	}
	if options.ExpectedSessionID != "" && !canonicalID.MatchString(options.ExpectedSessionID) {
		return nil, errors.New("expected session ID must be an exact lowercase UUID")
	}
	closeGrace := time.Duration(options.CloseGrace)
	if closeGrace <= 0 {
		closeGrace = 2 * time.Second
	}
	if closeGrace > 30*time.Second {
		return nil, errors.New("close grace exceeds 30 seconds")
	}
	cmd := nativeprocess.NewCommand(options.Executable, options.Args...)
	cmd.Dir = options.Directory
	if len(options.Environment) > 0 {
		cmd.Env = append([]string(nil), options.Environment...)
	}
	stdin, releaseInput, err := inputPipe(cmd.Cmd)
	if err != nil {
		return nil, err
	}
	defer releaseInput()
	defer func() {
		if !started {
			_ = stdin.Close()
		}
	}()
	stdout, err := nativeprocess.OwnStdout(cmd.Cmd)
	if err != nil {
		return nil, err
	}
	stderrBuffer := &boundedBuffer{limit: maximumStderr}
	stderrCapture, err := nativeprocess.CaptureStderr(cmd.Cmd, stderrBuffer)
	if err != nil {
		stdout.Abort()
		return nil, err
	}
	c := &Controller{
		cmd: cmd, stdin: stdin, deliveries: make(map[string]*delivery), controls: make(map[string]chan controlOutcome),
		sessionID:    options.ExpectedSessionID,
		capabilities: make(map[string]bool), notify: make(chan struct{}),
		wait: make(chan error, 1), done: make(chan struct{}), closeGrace: closeGrace,
		stderr:  stderrBuffer,
		managed: options.Managed, observe: options.Observe, taken: options.Taken, limited: options.Limited, usage: options.Usage, usageFailure: options.UsageFailure, frame: options.Frame, transcript: options.Transcript, idle: options.Idle, failed: options.Failed, turn: newTurnRecord(),
	}
	if err = c.baselineTranscript(); err != nil {
		stdout.Abort()
		stderrCapture.Abort()
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		stdout.Abort()
		stderrCapture.Abort()
		return nil, err
	}
	started = true
	stdout.Started()
	stderrCapture.Started()
	processIdentity = cmd.Identity()
	if options.Usage != nil {
		c.startUsageReadings()
	}
	if options.StartupContext != nil {
		go c.readStartupContext(options.StartupContext)
	}
	readComplete := make(chan struct{})
	go func() {
		c.readLoop(stdout.Reader)
		close(readComplete)
	}()
	go func() {
		err := cmd.Wait()
		// The lifecycle receipts still buffered are read before the exit is
		// reported; a descendant that keeps a pipe open delays that by at most
		// the drain bound.
		nativeprocess.Drain([]<-chan struct{}{readComplete, stderrCapture.Done()}, stdout.Close, stderrCapture.Close)
		_ = stdin.Close()
		nativeprocess.PublishExit(c.done, c.wait, err)
		if c.observe != nil {
			c.observe("exited", &nativeprocess.ProcessExit{Wait: err, Stderr: c.Stderr(), Err: c.NativeFailure()})
		}
	}()
	return c, nil
}

// Submit writes one caller-identified user message and waits for both Claude's
// queued receipt and its exact-session init event. Once the write begins, any loss
// before that evidence is outcome-unknown and must not be retried automatically.
func (c *Controller) Submit(ctx context.Context, messageID, text string) (Receipt, error) {
	ctx, cancel := boundedWriteContext(ctx)
	defer cancel()
	if !canonicalID.MatchString(messageID) || len(text) == 0 {
		return Receipt{}, &ControllerError{Kind: ErrorProtocol, Operation: "validate", Message: "submit requires an exact message UUID and non-empty text", DefiniteNoEffect: true}
	}
	if err := ctx.Err(); err != nil {
		return Receipt{}, &ControllerError{Kind: ErrorTimeout, Operation: "submit", Message: "submission was cancelled before native input", DefiniteNoEffect: true, Cause: err}
	}
	c.mu.Lock()
	if _, exists := c.deliveries[messageID]; exists {
		c.mu.Unlock()
		return Receipt{}, &ControllerError{Kind: ErrorProtocol, Operation: "submit", Message: "message UUID was already used", DefiniteNoEffect: true}
	}
	if c.terminalErr != nil {
		err := c.terminalErr
		c.mu.Unlock()
		return Receipt{}, &ControllerError{Kind: ErrorTransport, Operation: "submit", Message: "transport is closed", DefiniteNoEffect: true, Cause: err}
	}
	if c.configuring {
		c.mu.Unlock()
		return Receipt{}, &ControllerError{Kind: ErrorProtocol, Operation: "submit", Message: "a model change is in progress", DefiniteNoEffect: true}
	}
	c.deliveries[messageID] = &delivery{}
	c.mu.Unlock()

	frame := map[string]any{
		"type":               "user",
		"message":            map[string]any{"role": "user", "content": text},
		"parent_tool_use_id": nil,
		"session_id":         c.currentSessionID(),
		"uuid":               messageID,
	}
	if err := c.writeBounded(ctx, "submit", frame); err != nil {
		if native, ok := AsControllerError(err); ok && native.DefiniteNoEffect {
			c.mu.Lock()
			delete(c.deliveries, messageID)
			c.mu.Unlock()
		}
		return Receipt{}, err
	}
	for {
		c.mu.Lock()
		d := c.deliveries[messageID]
		if d != nil && d.queued && c.initialized {
			receipt := Receipt{MessageID: messageID, SessionID: d.sessionID, State: "queued"}
			c.mu.Unlock()
			return receipt, nil
		}
		terminal := c.terminalErr
		notify := c.notify
		c.mu.Unlock()
		if terminal != nil {
			return Receipt{}, &ControllerError{Kind: ErrorTransport, Operation: "submit", Message: "transport ended before a validated queued receipt", OutcomeUnknown: true, Cause: terminal}
		}
		select {
		case <-ctx.Done():
			return Receipt{}, &ControllerError{Kind: ErrorTimeout, Operation: "submit", Message: ctx.Err().Error(), OutcomeUnknown: true, Cause: ctx.Err()}
		case <-notify:
		}
	}
}

func (c *Controller) WaitStarted(ctx context.Context, messageID string) (Receipt, error) {
	return c.waitStarted(ctx, messageID)
}

func (c *Controller) waitStarted(ctx context.Context, messageID string) (Receipt, error) {
	if !canonicalID.MatchString(messageID) {
		return Receipt{}, errors.New("invalid message UUID")
	}
	for {
		c.mu.Lock()
		d := c.deliveries[messageID]
		if d == nil {
			c.mu.Unlock()
			return Receipt{}, errors.New("unknown message UUID")
		}
		if d.started {
			receipt := Receipt{MessageID: messageID, SessionID: d.sessionID, State: "started"}
			c.mu.Unlock()
			return receipt, nil
		}
		terminal := c.terminalErr
		notify := c.notify
		c.mu.Unlock()
		if terminal != nil {
			return Receipt{}, &ControllerError{Kind: ErrorTransport, Operation: "wait-started", Message: "transport ended before started receipt", OutcomeUnknown: true, Cause: terminal}
		}
		select {
		case <-ctx.Done():
			return Receipt{}, &ControllerError{Kind: ErrorTimeout, Operation: "wait-started", Message: ctx.Err().Error(), OutcomeUnknown: true, Cause: ctx.Err()}
		case <-notify:
		}
	}
}

func (c *Controller) WaitResult(ctx context.Context, messageID string) (Result, error) {
	if !canonicalID.MatchString(messageID) {
		return Result{}, errors.New("invalid message UUID")
	}
	for {
		c.mu.Lock()
		d := c.deliveries[messageID]
		if d == nil {
			c.mu.Unlock()
			return Result{}, errors.New("unknown message UUID")
		}
		if d.result != nil && terminalLifecycle(d.state) {
			result := *d.result
			result.LifecycleState = d.state
			c.mu.Unlock()
			return result, nil
		}
		terminal := c.terminalErr
		notify := c.notify
		c.mu.Unlock()
		if terminal != nil {
			return Result{}, &ControllerError{Kind: ErrorTransport, Operation: "wait-result", Message: "transport ended before correlated terminal result", OutcomeUnknown: true, Cause: terminal}
		}
		select {
		case <-ctx.Done():
			return Result{}, &ControllerError{Kind: ErrorTimeout, Operation: "wait-result", Message: ctx.Err().Error(), OutcomeUnknown: true, Cause: ctx.Err()}
		case <-notify:
		}
	}
}

// Interrupt requests cancellation of the exact queued or running message. A
// successful return means Claude acknowledged the interrupt request; callers
// use WaitResult for the message's terminal outcome.
func (c *Controller) Interrupt(ctx context.Context, messageID string) error {
	ctx, cancel := boundedWriteContext(ctx)
	defer cancel()
	if !canonicalID.MatchString(messageID) {
		return errors.New("invalid message UUID")
	}
	c.mu.Lock()
	d := c.deliveries[messageID]
	if d == nil {
		c.mu.Unlock()
		return errors.New("unknown message UUID")
	}
	if terminalLifecycle(d.state) {
		c.mu.Unlock()
		return &ControllerError{Kind: ErrorProtocol, Operation: "interrupt", Message: "message is already terminal", DefiniteNoEffect: true}
	}
	if !d.queued {
		c.mu.Unlock()
		return &ControllerError{Kind: ErrorProtocol, Operation: "interrupt", Message: "message has no queued receipt", DefiniteNoEffect: true}
	}
	active := 0
	for _, candidate := range c.deliveries {
		if candidate.queued && !terminalLifecycle(candidate.state) {
			active++
		}
	}
	if active != 1 {
		c.mu.Unlock()
		return &ControllerError{Kind: ErrorProtocol, Operation: "interrupt", Message: "native interrupt target is ambiguous", DefiniteNoEffect: true}
	}
	if !c.initialized || !c.capabilities["interrupt_receipt_v1"] {
		c.mu.Unlock()
		return &ControllerError{Kind: ErrorProtocol, Operation: "interrupt", Message: "native interrupt receipt is unavailable", DefiniteNoEffect: true}
	}
	if c.terminalErr != nil {
		err := c.terminalErr
		c.mu.Unlock()
		return &ControllerError{Kind: ErrorTransport, Operation: "interrupt", Message: "transport is closed", DefiniteNoEffect: true, Cause: err}
	}
	requestID, err := randomControlID()
	if err != nil {
		c.mu.Unlock()
		return err
	}
	response := make(chan controlOutcome, 1)
	c.controls[requestID] = response
	c.mu.Unlock()

	frame := map[string]any{"type": "control_request", "request_id": requestID, "request": map[string]any{"subtype": "interrupt"}}
	if err = c.writeBounded(ctx, "interrupt", frame); err != nil {
		if native, ok := AsControllerError(err); ok && native.DefiniteNoEffect {
			c.removeControl(requestID)
		}
		return err
	}
	select {
	case outcome := <-response:
		if outcome.err != nil {
			return &ControllerError{Kind: ErrorTransport, Operation: "interrupt", Message: "control response was lost", OutcomeUnknown: true, Cause: outcome.err}
		}
		if outcome.subtype == "error" {
			return &ControllerError{Kind: ErrorProtocol, Operation: "interrupt", Message: outcome.message, OutcomeUnknown: true}
		}
		if outcome.subtype != "success" {
			return &ControllerError{Kind: ErrorProtocol, Operation: "interrupt", Message: "invalid control response", OutcomeUnknown: true}
		}
		return nil
	case <-ctx.Done():
		return &ControllerError{Kind: ErrorTimeout, Operation: "interrupt", Message: ctx.Err().Error(), OutcomeUnknown: true, Cause: ctx.Err()}
	}
}

func (c *Controller) SessionID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sessionID
}

func (c *Controller) Capabilities() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	result := make([]string, 0, len(c.capabilities))
	for capability := range c.capabilities {
		result = append(result, capability)
	}
	sort.Strings(result)
	return result
}

// Idle reports whether every caller-identified message observed by this
// controller has reached a terminal lifecycle state. It does not infer
// idleness from process liveness or lack of recent output.
func (c *Controller) Idle() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.idleLocked()
}

// Activity values are this controller's own observation for room status.
const (
	ActivityUnknown = "unknown"
	ActivityIdle    = "idle"
	ActivityBusy    = "busy"
)

// Activity reports the controller's current view of its native session:
// unknown before system/init, without a session, or once the stream failed or
// ended; busy while any caller-identified message has not reached a terminal
// lifecycle state (queued or started), or while a turn or command Claude
// started itself is open; otherwise idle. It describes controller
// state at the moment of the call, not a native event time. The checks precede
// idleLocked, which is true for no deliveries even before init.
func (c *Controller) Activity() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.initialized || c.sessionID == "" || c.terminalErr != nil {
		return ActivityUnknown
	}
	select {
	case <-c.done:
		return ActivityUnknown
	default:
	}
	if c.idleLocked() {
		return ActivityIdle
	}
	return ActivityBusy
}

func (c *Controller) WaitIdle(ctx context.Context) error {
	for {
		c.mu.Lock()
		if c.idleLocked() {
			c.mu.Unlock()
			return nil
		}
		terminal := c.terminalErr
		notify := c.notify
		c.mu.Unlock()
		if terminal != nil {
			return &ControllerError{Kind: ErrorTransport, Operation: "wait-idle", Message: "transport ended before native idleness", OutcomeUnknown: true, Cause: terminal}
		}
		select {
		case <-ctx.Done():
			return &ControllerError{Kind: ErrorTimeout, Operation: "wait-idle", Message: ctx.Err().Error(), OutcomeUnknown: true, Cause: ctx.Err()}
		case <-notify:
		}
	}
}

func (c *Controller) idleLocked() bool {
	if c.nativeTurn || len(c.nativeCommands) > 0 {
		return false
	}
	for _, candidate := range c.deliveries {
		if !terminalLifecycle(candidate.state) {
			return false
		}
	}
	return true
}

func (c *Controller) Stderr() string        { return c.stderr.String() }
func (c *Controller) Done() <-chan struct{} { return c.done }

func (c *Controller) Close(ctx context.Context) error {
	c.closeOnce.Do(func() {
		_ = c.stdin.Close()
		if c.waitForExit(ctx, c.closeGrace) {
			return
		}
		if nativeprocess.TerminateEndsGroup {
			c.terminated.Store(true)
			if err := c.cmd.Terminate(); err != nil {
				c.closeErr = err
			} else if !c.waitForExit(context.Background(), c.closeGrace) {
				c.closeErr = errors.New("Claude process did not exit after SIGKILL")
			}
			return
		}
		if c.cmd.PID() != 0 {
			c.terminated.Store(true)
			_ = c.cmd.Terminate()
		}
		if c.waitForExit(ctx, c.closeGrace) {
			return
		}
		if c.cmd.PID() != 0 {
			_ = c.cmd.Kill()
		}
		if !c.waitForExit(context.Background(), c.closeGrace) {
			c.closeErr = errors.New("Claude process did not exit after SIGKILL")
		}
	})
	return c.closeErr
}

func (c *Controller) waitForExit(ctx context.Context, duration time.Duration) bool {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case err := <-c.wait:
		if err != nil {
			var exit *exec.ExitError
			// A signal death is an error for Close, except when terminate ended the process on purpose: that exit is the
			// confirmed end of a failed controller, not a failure to close it.
			if (!errors.As(err, &exit) || !exit.Exited() || nativeprocess.TerminateEndsGroup && exit.ExitCode() != 0) && !c.terminated.Load() {
				c.closeErr = err
			}
		}
		return true
	case <-ctx.Done():
		return false
	case <-timer.C:
		return false
	}
}

func (c *Controller) currentSessionID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sessionID
}

func (c *Controller) writerSlot() chan struct{} {
	c.writeSlotSet.Do(func() { c.writeSlot = make(chan struct{}, 1) })
	return c.writeSlot
}

func (c *Controller) write(value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}

	slot := c.writerSlot()
	slot <- struct{}{}
	defer func() { <-slot }()
	frame := append(data, '\n')
	var count int
	count, err = c.stdin.Write(frame)
	if err == nil && count != len(frame) {
		err = io.ErrShortWrite
	}
	return err
}

func boundedWriteContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, directMessageDispatchBound)
}

// writeBounded serializes a native frame within the caller's deadline. A
// zero-byte cancellation is safe to retry; any partial frame is unknown and
// fails the controller because the stream is no longer framed.
func (c *Controller) writeBounded(ctx context.Context, operation string, value any) error {
	ctx, cancel := boundedWriteContext(ctx)
	defer cancel()
	data, err := json.Marshal(value)
	if err != nil {
		return &ControllerError{Kind: ErrorProtocol, Operation: operation, Message: "the native frame could not be encoded", DefiniteNoEffect: true, Cause: err}
	}
	frame := append(data, '\n')
	slot := c.writerSlot()
	select {
	case slot <- struct{}{}:
	case <-ctx.Done():
		return &ControllerError{Kind: ErrorTimeout, Operation: operation, Message: "cancelled while waiting to write native input", DefiniteNoEffect: true, Cause: ctx.Err()}
	}
	defer func() { <-slot }()
	if err = ctx.Err(); err != nil {
		return &ControllerError{Kind: ErrorTimeout, Operation: operation, Message: "cancelled while waiting to write native input", DefiniteNoEffect: true, Cause: err}
	}
	if deadline, ok := ctx.Deadline(); ok {
		if writer, supported := c.stdin.(interface{ SetWriteDeadline(time.Time) error }); supported {
			if err = writer.SetWriteDeadline(deadline); err != nil {
				return &ControllerError{Kind: ErrorTransport, Operation: operation, Message: "the native input deadline could not be set", DefiniteNoEffect: true, Cause: err}
			}
			defer func() { _ = writer.SetWriteDeadline(time.Time{}) }()
		}
	}
	count, err := c.stdin.Write(frame)
	if err == nil && count == len(frame) {
		return nil
	}
	if err == nil {
		err = io.ErrShortWrite
	}
	if count == 0 {
		kind := ErrorTransport
		message := "native input accepted no bytes"
		if errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(ctx.Err(), context.Canceled) {
			kind, message = ErrorTimeout, "native input did not accept the request in time"
		} else {
			c.violate(&ControllerError{Kind: ErrorTransport, Operation: operation, Message: "native input is unusable", Cause: err})
		}
		return &ControllerError{Kind: kind, Operation: operation, Message: message, DefiniteNoEffect: true, Cause: err}
	}
	failure := &ControllerError{Kind: ErrorTransport, Operation: operation, Message: "the native frame was only partly written", OutcomeUnknown: true, Cause: err}
	c.violate(failure)
	return failure
}

func (c *Controller) readLoop(reader io.Reader) {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), maximumLine)
	for scanner.Scan() {
		var event streamEnvelope
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil || event.Type == "" {
			c.violate(&ControllerError{Kind: ErrorProtocol, Operation: "read", Message: "malformed stream event", Cause: err})
			return
		}
		c.traceFrame(event, scanner.Bytes())
		if event.Type == "rate_limit_event" && c.usage != nil {
			c.publishUsage(usageWindows(event.RateLimitInfo), time.Now().UTC(), "claude.stream")
		}
		if c.managed && event.Type == "result" {
			c.mu.Lock()
			landing := c.landing
			c.mu.Unlock()
			if landing != nil {
				<-landing
			}
		}
		if err := c.accept(event); err != nil {
			c.violate(err)
			return
		}
		if event.Type == "result" {
			c.usagePoll.Trigger()
		}
		if c.frame != nil {
			c.frame(append(json.RawMessage(nil), scanner.Bytes()...))
		}
		if event.Type == "result" {
			turn := c.endTurn(event)
			found, reset, note := c.turnLimit(turn)
			if (turn.streamLimited || found) && c.limited != nil {
				c.limited(LimitedTurn{RequestID: turn.request, ResetAt: reset, Frames: turn.frames, TraceNote: note})
				continue
			}
			if note != "" {
				if event.IsError && !event.stopped() {
					if c.failed != nil {
						c.failed(c.NativeFailure(), turn.request, note)
						continue
					}
				} else if c.idle != nil {
					c.idle(turn.request, note)
					continue
				}
			}
		}
		if c.observe != nil && event.Type == "result" {
			if event.IsError && !event.stopped() {
				c.observe("error", c.NativeFailure())
			} else {
				c.observe("idle", nil)
			}
		}
	}
	err := scanner.Err()
	if errors.Is(err, bufio.ErrTooLong) {
		c.violate(&ControllerError{Kind: ErrorProtocol, Operation: "read", Message: "oversized stream event", Cause: err})
		return
	}
	// The stream ended: the process exited or closed its output. Its group
	// is left as Close leaves it.
	if err == nil {
		err = io.EOF
	}
	c.fail(err)
}

// traceFrame adds a frame to the turn in progress.
func (c *Controller) traceFrame(event streamEnvelope, frame []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	limited := false
	if event.Type == "assistant" {
		var code string
		limited = json.Unmarshal(event.Error, &code) == nil && code == "rate_limit"
	}
	c.turn.add(frame, limited)
}

// endTurn takes the finished turn's record and starts the next one.
func (c *Controller) endTurn(result streamEnvelope) endedTurn {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.turn.end(result.UserMessageUUID)
}

// turnLimit reads the transcript bytes written since the previous turn ended
// for this turn's usage-limit record, and moves the boundary to what it saw.
// note is set when the file couldn't be judged: the turn has the stream alone.
func (c *Controller) turnLimit(turn endedTurn) (found bool, reset time.Time, note string) {
	if c.transcript == nil {
		return false, time.Time{}, ""
	}
	c.mu.Lock()
	id := c.sessionID
	c.mu.Unlock()
	scan := scanTranscript(c.transcript(id), turn.offset)
	if scan.err != nil {
		note = "the conversation file couldn't be judged for this turn, only Claude Code's own signal counts: " + scan.err.Error()
	}
	// The next read starts from the file's end as it is now. When even that
	// can't be seen, the boundary is put beyond any file, so the next read
	// is also judged by the stream alone and no record is carried forward.
	boundary := int64(math.MaxInt64)
	if scan.ok {
		boundary = scan.boundary
	}
	c.mu.Lock()
	c.turn.offset, c.turn.offsetKnown = boundary, true
	c.mu.Unlock()
	if scan.err != nil {
		return false, time.Time{}, note
	}
	return scan.found, scan.reset, ""
}

// baselineTranscript fixes the first boundary: what the transcript holds
// before the app has run is older than every turn of this process. Launch
// calls it before it starts the app, so no turn of the app, whether a prompt
// Teamup lands or one the app starts itself, can write a record first.
func (c *Controller) baselineTranscript() error {
	if c.transcript == nil {
		return nil
	}
	path := c.transcript(c.sessionID)
	if path == "" {
		return nil
	}
	size, err := transcriptEnd(path)
	if err != nil {
		return &TranscriptUnreadableError{Err: err}
	}
	c.mu.Lock()
	c.turn.offset, c.turn.offsetKnown = size, true
	c.mu.Unlock()
	return nil
}

// TranscriptUnreadableError is a Launch refused because the end of the
// conversation's transcript couldn't be read: history is never guessed.
type TranscriptUnreadableError struct{ Err error }

func (e *TranscriptUnreadableError) Error() string {
	return "the conversation file couldn't be read: " + e.Err.Error()
}
func (e *TranscriptUnreadableError) Unwrap() error { return e.Err }

// violate fails the stream for something Claude sent, and ends the process
// that sent it.
func (c *Controller) violate(err error) {
	if c.fail(err) {
		go c.terminate()
	}
}

func (c *Controller) accept(event streamEnvelope) error {
	// Run callbacks after the unlock below.
	var taken string
	var busy bool
	defer func() {
		if taken != "" && c.taken != nil {
			c.taken(taken)
		}
		if busy && c.observe != nil {
			c.observe("busy", nil)
		}
	}()
	c.mu.Lock()
	defer c.mu.Unlock()
	switch event.Type {
	case "system":
		if event.Subtype != "init" {
			if event.SessionID != "" && (!canonicalID.MatchString(event.SessionID) || !c.acceptSessionLocked(event.SessionID)) {
				return protocolError("system event changed native session identity", true)
			}
			break
		}
		if !canonicalID.MatchString(event.SessionID) {
			return protocolError("invalid system init event", false)
		}
		if !c.acceptSessionLocked(event.SessionID) {
			return protocolError("Claude identity is invalid", true)
		}
		c.observeInitLocked(event, time.Now().UTC())
		for _, capability := range event.Capabilities {
			if capability == "" || len(capability) > 128 {
				return protocolError("invalid capability", true)
			}
			c.capabilities[capability] = true
		}
		// A later init with no identified delivery running opens a turn
		// Claude started itself unless the init names a landed prompt. Land
		// already reported Busy for that prompt, even if a result intervened.
		if c.initialized && !c.callerTurnStartedLocked() {
			busy = c.managed && !c.nativeTurn && !c.initNamesLandedPromptLocked(event)
			c.nativeTurn = true
		}
		c.initialized = true
	case "command_lifecycle":
		if c.managed {
			// Claude took a queued prompt into a turn.
			if event.State == "started" && canonicalID.MatchString(event.CommandUUID) {
				taken = event.CommandUUID
			}
			break
		}
		if !canonicalID.MatchString(event.CommandUUID) || !canonicalID.MatchString(event.SessionID) || !c.acceptSessionLocked(event.SessionID) {
			return protocolError("invalid lifecycle identity", true)
		}
		if d := c.deliveries[event.CommandUUID]; d != nil {
			if err := advance(d, event.State, event.SessionID); err != nil {
				return err
			}
			break
		}
		// Decision: a lifecycle for a command UUID Teamup never submitted is a
		// command Claude started itself (a cron or ScheduleWakeup turn) and is
		// native activity, but only when its first frame is started. Serves:
		// managed Claude survives those self-starts. Evidence: Claude Code
		// 2.1.288 sends started then completed for its own command UUID, with
		// no queued, and failing on it killed the worker (Task 8 recordings,
		// 2026-10-15). Alternative: tolerate every unknown UUID, which would
		// hide real protocol drift. Cost: a queued, a repeated started or any
		// other frame for a UUID not opened by started still fails, and a
		// native command never settles or changes a submitted delivery.
		switch {
		case event.State == "started" && !c.nativeCommands[event.CommandUUID]:
			if c.nativeCommands == nil {
				c.nativeCommands = make(map[string]bool)
			}
			c.nativeCommands[event.CommandUUID] = true
		case c.nativeCommands[event.CommandUUID] && terminalLifecycle(event.State):
			delete(c.nativeCommands, event.CommandUUID)
		default:
			return protocolError("lifecycle event has unknown message UUID", true)
		}
	case "result":
		if !canonicalID.MatchString(event.SessionID) || !c.acceptSessionLocked(event.SessionID) {
			return protocolError("invalid result identity", true)
		}
		c.failureObservation.observe(event)
		if c.managed {
			c.nativeTurn = false
			c.observeResultLocked(event, time.Now().UTC())
			break
		}
		// Decision: a result without user_message_uuid ends a turn Claude
		// started itself (a finished background task, for example) and is
		// native activity, not a violation. Serves: managed Claude stays
		// wakeable after such turns. Evidence: Claude Code 2.1.x omits the
		// key for those turns; failing on it left workers deaf (live misses
		// 2026-10-14). Alternative: treat it as a protocol error, as before.
		// Cost: none for identified input; only an absent key counts, so an
		// explicit null, an empty or a malformed UUID still fails, and no
		// delivery settles.
		if !event.UserMessageUUID.present {
			if event.Subtype == "" || event.TerminalReason == "" {
				return protocolError("invalid native turn result", true)
			}
			c.nativeTurn = false
			c.observeResultLocked(event, time.Now().UTC())
			break
		}
		if event.UserMessageUUID.value == nil {
			return protocolError("invalid result identity", true)
		}
		messageID := *event.UserMessageUUID.value
		if !canonicalID.MatchString(messageID) {
			return protocolError("invalid result identity", true)
		}
		d := c.deliveries[messageID]
		if d == nil || !d.queued || d.result != nil || event.Subtype == "" || event.TerminalReason == "" {
			return protocolError("invalid or duplicate correlated result", true)
		}
		// A queued message Claude took into a running native turn ends that
		// turn with its own result.
		c.nativeTurn = false
		d.result = &Result{MessageID: messageID, SessionID: event.SessionID, Subtype: event.Subtype, TerminalReason: event.TerminalReason, Text: event.Result, IsError: event.IsError}
		c.observeResultLocked(event, time.Now().UTC())
	case "control_response":
		var response struct {
			Subtype   string          `json:"subtype"`
			RequestID string          `json:"request_id"`
			Error     string          `json:"error"`
			ErrorCode string          `json:"error_code"`
			Response  json.RawMessage `json:"response"`
		}
		if len(event.Response) == 0 || json.Unmarshal(event.Response, &response) != nil || response.RequestID == "" || len(response.RequestID) > 128 || len(response.Error) > 1024 || (response.Subtype != "success" && response.Subtype != "error") {
			return protocolError("invalid control response", true)
		}
		pending := c.controls[response.RequestID]
		delete(c.controls, response.RequestID)
		// A response may race caller-side timeout after its pending entry was
		// removed. Ignore that valid late response without poisoning the stream.
		if pending != nil {
			outcome := controlOutcome{subtype: response.Subtype, message: response.Error, observedAt: time.Now().UTC()}
			if response.Subtype == "success" {
				outcome.payload = response.Response
			} else if controlErrorCode.MatchString(response.ErrorCode) {
				outcome.code = response.ErrorCode
			}
			pending <- outcome
		}
	case "control_request", "control_cancel_request":
		return protocolError("unexpected host control request", true)
	case "assistant":
		// Assistant content is transcript data; delivery truth comes only
		// from lifecycle and result events. A root frame of this session
		// carries the context sample (observeAssistantLocked).
		if event.SessionID != "" && (!canonicalID.MatchString(event.SessionID) || !c.acceptSessionLocked(event.SessionID)) {
			return protocolError("assistant event changed native session identity", true)
		}
		c.failureObservation.observe(event)
		if event.SessionID != "" {
			c.observeAssistantLocked(event, time.Now().UTC())
		}
	case "user":
		// Replayed user content is transcript data.
	default:
		// Forward-compatible informational events are ignored. Control
		// requests will be handled explicitly before SDK MCP is enabled.
	}
	c.signalLocked()
	return nil
}

func advance(d *delivery, state, sessionID string) error {
	valid := false
	switch state {
	case "queued":
		valid = d.state == ""
		d.queued = valid
	case "started":
		valid = d.state == "queued"
		d.started = valid
	case "completed", "failed", "cancelled", "interrupted":
		valid = d.state == "started" || d.state == "queued"
	default:
		return protocolError("unknown lifecycle state", true)
	}
	if !valid {
		return protocolError("invalid lifecycle transition", true)
	}
	d.state = state
	d.sessionID = sessionID
	return nil
}

func (c *Controller) initNamesLandedPromptLocked(event streamEnvelope) bool {
	if len(c.turn.pending) == 0 || len(event.UserMessageUUIDs) == 0 {
		return false
	}
	var ids []string
	if json.Unmarshal(event.UserMessageUUIDs, &ids) != nil {
		return false
	}
	for _, id := range ids {
		if c.turn.pending[id] {
			return true
		}
	}
	return false
}

// callerTurnStartedLocked reports whether an identified delivery is running,
// so a system/init belongs to its turn rather than to one Claude started.
func (c *Controller) callerTurnStartedLocked() bool {
	for _, candidate := range c.deliveries {
		if candidate.state == "started" {
			return true
		}
	}
	return false
}

func terminalLifecycle(state string) bool {
	return state == "completed" || state == "failed" || state == "cancelled" || state == "interrupted"
}

func (c *Controller) acceptSessionLocked(sessionID string) bool {
	if c.sessionID == "" {
		c.sessionID = sessionID
		return true
	}
	return c.sessionID == sessionID
}

func protocolError(message string, unknown bool) *ControllerError {
	return &ControllerError{Kind: ErrorProtocol, Operation: "read", Message: message, OutcomeUnknown: unknown}
}

func (c *Controller) signalLocked() {
	close(c.notify)
	c.notify = make(chan struct{})
}

// fail records the stream's terminal error once and reports whether this call
// recorded it.
func (c *Controller) fail(err error) bool {
	c.mu.Lock()
	first := c.terminalErr == nil
	var controls map[string]chan controlOutcome
	if first {
		c.terminalErr = err
		controls = c.controls
		c.controls = make(map[string]chan controlOutcome)
		c.signalLocked()
	}
	c.mu.Unlock()
	for _, pending := range controls {
		pending <- controlOutcome{err: err}
	}
	return first
}

// terminate ends the native process after its stream violated the protocol.
//
// Decision: a stream violation (a malformed, oversized or rejected event)
// ends its process; a stream that simply ends does not, so an exit leaves its
// process group as Close leaves it. Limit: end of stream does not prove an
// exit. A child that closes stdout and stays alive is still the existing
// "stream ended, process alive" case, outside this decision; only violations
// lead to recovery here. Serves: "recover, not unknown": Done fires when the
// leader is reaped, which enables the manager's existing unexpected-exit
// recovery instead of keeping a live process that refuses every input. That
// recovery still runs only after its captured process-group absence checks
// pass; a group member that survives keeps cleanup and recovery blocked.
// Evidence: a stream failure left managed Claude alive, attached and deaf
// (2026-10-14). Alternative: a separate health signal for the manager, which
// is more surface for the same effect. Cost: a violation now costs the native
// process and its group, as a crash would. It runs once, off c.mu and off the
// read loop: cmd.Wait waits for the reader, so waiting here inside it would
// deadlock. It stops once Done shows the leader was reaped. Outcomes stay as
// they were: an exit does not prove that Claude had no effect.
func (c *Controller) terminate() {
	if c.cmd == nil || c.cmd.PID() == 0 {
		return
	}
	c.terminated.Store(true)
	for _, stop := range []func() error{c.cmd.Terminate, c.cmd.Kill} {
		select {
		case <-c.done:
			return
		default:
		}
		_ = stop()
		if nativeprocess.TerminateEndsGroup {
			return
		}
		timer := time.NewTimer(c.closeGrace)
		select {
		case <-c.done:
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (c *Controller) removeControl(requestID string) {
	c.mu.Lock()
	delete(c.controls, requestID)
	c.mu.Unlock()
}

func randomControlID() (string, error) {
	var value [12]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	const hex = "0123456789abcdef"
	encoded := make([]byte, len(value)*2+7)
	copy(encoded, "teamup-")
	for index, item := range value {
		encoded[7+index*2] = hex[item>>4]
		encoded[8+index*2] = hex[item&15]
	}
	return string(encoded), nil
}

type boundedBuffer struct {
	mu    sync.Mutex
	data  []byte
	limit int
}

func (b *boundedBuffer) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.data = append(b.data, data...)
	if len(b.data) > b.limit {
		b.data = append([]byte(nil), b.data[len(b.data)-b.limit:]...)
	}
	return len(data), nil
}

func (b *boundedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(append([]byte(nil), b.data...))
}

// Runtime is what the native stream itself reported for the root session,
// each item at the time the controller accepted the frame that carried it.
// A nil item was not reported. It never holds a launch or profile value.
type Runtime struct {
	Harness *RuntimeText
	Model   *RuntimeText
	Context *RuntimeContext
	Cost    *RuntimeCost
}

type RuntimeText struct {
	Value      string
	ObservedAt time.Time
}

// RuntimeContext is the last root call's input plus cache tokens and, when
// a result reported it for that same model, the model's window.
type RuntimeContext struct {
	Model        string
	UsedTokens   int64
	UsedAt       time.Time
	WindowTokens *int64
	WindowAt     time.Time
}

type RuntimeCost struct {
	USD        float64
	ObservedAt time.Time
}

// Bounds of a reported value, in runes: the core's runtime validation
// limits, so the producer adds no stricter limit of its own.
const (
	maximumRuntimeModel   = 128
	maximumRuntimeVersion = 128
)

// parentToolUseField is parent_tool_use_id with its three states: an
// explicit null is a root frame, an ID a child frame, and an absent key is
// not a root frame. The value stays raw so a malformed one never fails the
// envelope decode.
type parentToolUseField struct {
	present bool
	value   json.RawMessage
}

func (field *parentToolUseField) UnmarshalJSON(data []byte) error {
	field.present = true
	field.value = append(json.RawMessage(nil), data...)
	return nil
}

func (field parentToolUseField) root() bool {
	return field.present && bytes.Equal(bytes.TrimSpace(field.value), []byte("null"))
}

// Runtime returns a copy of the current observation.
func (c *Controller) Runtime() Runtime {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.runtime.clone()
}

func (r Runtime) clone() Runtime {
	copied := Runtime{}
	if r.Harness != nil {
		item := *r.Harness
		copied.Harness = &item
	}
	if r.Model != nil {
		item := *r.Model
		copied.Model = &item
	}
	if r.Context != nil {
		item := *r.Context
		if item.WindowTokens != nil {
			window := *item.WindowTokens
			item.WindowTokens = &window
		}
		copied.Context = &item
	}
	if r.Cost != nil {
		item := *r.Cost
		copied.Cost = &item
	}
	return copied
}

// Telemetry is decoded per field, apart from the lifecycle decode: a value
// of the wrong type, out of range or too long drops only that item.

func runtimeString(raw json.RawMessage, maximum int) (string, bool) {
	var value string
	if len(raw) == 0 || json.Unmarshal(raw, &value) != nil || value == "" || !utf8.ValidString(value) || utf8.RuneCountInString(value) > maximum {
		return "", false
	}
	return value, true
}

func runtimeCount(raw json.RawMessage) (int64, bool) {
	text := string(bytes.TrimSpace(raw))
	value, err := strconv.ParseInt(text, 10, 64)
	if err != nil || value < 0 {
		return 0, false
	}
	return value, true
}

// runtimeUSD accepts only a JSON number: null (which json.Unmarshal would
// leave as zero) and a quoted number are wrong types, and one beyond float64
// range fails the decode.
func runtimeUSD(raw json.RawMessage) (float64, bool) {
	var value float64
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) || json.Unmarshal(raw, &value) != nil || math.IsInf(value, 0) || math.IsNaN(value) || value < 0 {
		return 0, false
	}
	return value, true
}

// observeInitLocked records the root model and harness version from
// system/init, which accept has already matched to the session.
func (c *Controller) observeInitLocked(event streamEnvelope, at time.Time) {
	if model, ok := runtimeString(event.Model, maximumRuntimeModel); ok {
		c.runtime.Model = &RuntimeText{Value: model, ObservedAt: at}
	}
	if version, ok := runtimeString(event.ClaudeCodeVersion, maximumRuntimeVersion); ok {
		c.runtime.Harness = &RuntimeText{Value: version, ObservedAt: at}
	}
}

// observeAssistantLocked records a root call's context sample: only a root
// frame whose usage has all three input counts. Anything else changes
// nothing, so a child or a broken frame never replaces or re-dates it.
func (c *Controller) observeAssistantLocked(event streamEnvelope, at time.Time) {
	if !event.ParentToolUseID.root() || len(event.Message) == 0 {
		return
	}
	var message struct {
		Model json.RawMessage `json:"model"`
		Usage json.RawMessage `json:"usage"`
	}
	var usage map[string]json.RawMessage
	if json.Unmarshal(event.Message, &message) != nil || json.Unmarshal(message.Usage, &usage) != nil {
		return
	}
	model, ok := runtimeString(message.Model, maximumRuntimeModel)
	if !ok {
		return
	}
	var used int64
	for _, field := range []string{"input_tokens", "cache_creation_input_tokens", "cache_read_input_tokens"} {
		count, ok := runtimeCount(usage[field])
		if !ok || count > math.MaxInt64-used {
			return
		}
		used += count
	}
	sample := &RuntimeContext{Model: model, UsedTokens: used, UsedAt: at}
	// A window joins only its own model: another model's earlier window
	// is never carried over to this sample.
	if previous := c.runtime.Context; previous != nil && previous.Model == model && previous.WindowTokens != nil {
		sample.WindowTokens, sample.WindowAt = previous.WindowTokens, previous.WindowAt
	}
	c.runtime.Context = sample
	c.freshSample = true
	c.runtime.Model = &RuntimeText{Value: model, ObservedAt: at}
}

// observeResultLocked records the session cost and, for a root sample taken
// since the previous result, that sample's model's window. A result with no
// fresh sample (none yet, or the turn's root usage was missing) updates the
// cost alone: an older sample keeps its time and is never published as new.
func (c *Controller) observeResultLocked(event streamEnvelope, at time.Time) {
	if cost, ok := runtimeUSD(event.TotalCostUSD); ok {
		c.runtime.Cost = &RuntimeCost{USD: cost, ObservedAt: at}
	}
	fresh := c.freshSample
	c.freshSample = false
	sample := c.runtime.Context
	if !fresh || sample == nil || len(event.ModelUsage) == 0 {
		return
	}
	var models map[string]json.RawMessage
	if json.Unmarshal(event.ModelUsage, &models) != nil {
		return
	}
	var entry map[string]json.RawMessage
	if json.Unmarshal(models[sample.Model], &entry) != nil {
		return
	}
	window, ok := runtimeCount(entry["contextWindow"])
	if !ok || window == 0 {
		return
	}
	sample.WindowTokens, sample.WindowAt = &window, at
}
