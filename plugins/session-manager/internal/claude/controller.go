package claude

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"sync"
	"syscall"
	"time"
)

const (
	maximumInput  = 16 << 10
	maximumLine   = 24 << 20
	maximumStderr = 64 << 10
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
	cmd          *exec.Cmd
	stdin        io.WriteCloser
	writeMu      sync.Mutex
	mu           sync.Mutex
	deliveries   map[string]*delivery
	sessionID    string
	version      string
	capabilities map[string]bool
	initialized  bool
	notify       chan struct{}
	terminalErr  error
	wait         chan error
	done         chan struct{}
	closeGrace   time.Duration
	stderr       *boundedBuffer
	closeOnce    sync.Once
	closeErr     error
}

type streamEnvelope struct {
	Type            string          `json:"type"`
	Subtype         string          `json:"subtype"`
	State           string          `json:"state"`
	SessionID       string          `json:"session_id"`
	CommandUUID     string          `json:"command_uuid"`
	UUID            string          `json:"uuid"`
	UserMessageUUID string          `json:"user_message_uuid"`
	ClaudeVersion   string          `json:"claude_code_version"`
	Version         string          `json:"version"`
	Capabilities    []string        `json:"capabilities"`
	TerminalReason  string          `json:"terminal_reason"`
	Result          string          `json:"result"`
	IsError         bool            `json:"is_error"`
	Message         json.RawMessage `json:"message"`
}

func Launch(ctx context.Context, options LaunchOptions) (*Controller, error) {
	if options.Executable == "" || options.Directory == "" || !filepath.IsAbs(options.Directory) {
		return nil, errors.New("executable and absolute launch directory are required")
	}
	if options.ExpectedSessionID != "" && !canonicalID.MatchString(options.ExpectedSessionID) {
		return nil, errors.New("expected session ID must be an exact lowercase UUID")
	}
	if options.ExpectedVersion == "" {
		options.ExpectedVersion = PinnedVersion
	}
	closeGrace := time.Duration(options.CloseGrace)
	if closeGrace <= 0 {
		closeGrace = 2 * time.Second
	}
	if closeGrace > 30*time.Second {
		return nil, errors.New("close grace exceeds 30 seconds")
	}
	cmd := exec.Command(options.Executable, options.Args...)
	cmd.Dir = options.Directory
	if len(options.Environment) > 0 {
		cmd.Env = append([]string(nil), options.Environment...)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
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
	c := &Controller{
		cmd: cmd, stdin: stdin, deliveries: make(map[string]*delivery),
		sessionID: options.ExpectedSessionID, version: options.ExpectedVersion,
		capabilities: make(map[string]bool), notify: make(chan struct{}),
		wait: make(chan error, 1), done: make(chan struct{}), closeGrace: closeGrace,
		stderr: &boundedBuffer{limit: maximumStderr},
	}
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	go func() { _, _ = io.Copy(c.stderr, stderr) }()
	go c.readLoop(stdout)
	go func() {
		err := cmd.Wait()
		if err == nil {
			c.fail(io.EOF)
		} else {
			c.fail(err)
		}
		c.wait <- err
		close(c.wait)
		close(c.done)
	}()
	return c, nil
}

// Submit writes one caller-identified user message and waits for both Claude's
// queued receipt and its versioned init event. Once the write begins, any loss
// before that evidence is outcome-unknown and must not be retried automatically.
func (c *Controller) Submit(ctx context.Context, messageID, text string) (Receipt, error) {
	if !canonicalID.MatchString(messageID) || len(text) == 0 || len(text) > maximumInput {
		return Receipt{}, errors.New("submit requires an exact message UUID and bounded non-empty text")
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
	c.deliveries[messageID] = &delivery{}
	c.mu.Unlock()

	frame := map[string]any{
		"type":               "user",
		"message":            map[string]any{"role": "user", "content": text},
		"parent_tool_use_id": nil,
		"session_id":         c.currentSessionID(),
		"uuid":               messageID,
	}
	if err := c.write(frame); err != nil {
		return Receipt{}, &ControllerError{Kind: ErrorTransport, Operation: "submit", Message: "prompt write failed", OutcomeUnknown: true, Cause: err}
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

func (c *Controller) Stderr() string        { return c.stderr.String() }
func (c *Controller) Done() <-chan struct{} { return c.done }

func (c *Controller) Close(ctx context.Context) error {
	c.closeOnce.Do(func() {
		_ = c.stdin.Close()
		if c.waitForExit(ctx, c.closeGrace) {
			return
		}
		if c.cmd.Process != nil {
			_ = syscall.Kill(-c.cmd.Process.Pid, syscall.SIGTERM)
		}
		if c.waitForExit(ctx, c.closeGrace) {
			return
		}
		if c.cmd.Process != nil {
			_ = syscall.Kill(-c.cmd.Process.Pid, syscall.SIGKILL)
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
			if !errors.As(err, &exit) || !exit.Exited() {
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

func (c *Controller) write(value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if len(data) > maximumInput+4096 {
		return errors.New("request too large")
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err = c.stdin.Write(append(data, '\n'))
	return err
}

func (c *Controller) readLoop(reader io.Reader) {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), maximumLine)
	for scanner.Scan() {
		var event streamEnvelope
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil || event.Type == "" {
			c.fail(&ControllerError{Kind: ErrorProtocol, Operation: "read", Message: "malformed stream event", Cause: err})
			return
		}
		if err := c.accept(event); err != nil {
			c.fail(err)
			return
		}
	}
	err := scanner.Err()
	if err == nil {
		err = io.EOF
	}
	c.fail(err)
}

func (c *Controller) accept(event streamEnvelope) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch event.Type {
	case "system":
		if event.Subtype != "init" || !canonicalID.MatchString(event.SessionID) {
			return protocolError("invalid system init event", false)
		}
		version := event.ClaudeVersion
		if version == "" {
			version = event.Version
		}
		if version != c.version || !c.acceptSessionLocked(event.SessionID) {
			return protocolError("Claude identity or version changed", true)
		}
		if c.initialized {
			return protocolError("duplicate system init event", true)
		}
		c.initialized = true
		for _, capability := range event.Capabilities {
			if capability == "" || len(capability) > 128 {
				return protocolError("invalid capability", true)
			}
			c.capabilities[capability] = true
		}
	case "command_lifecycle":
		if !canonicalID.MatchString(event.CommandUUID) || !canonicalID.MatchString(event.SessionID) || !c.acceptSessionLocked(event.SessionID) {
			return protocolError("invalid lifecycle identity", true)
		}
		d := c.deliveries[event.CommandUUID]
		if d == nil {
			return protocolError("lifecycle event has unknown message UUID", true)
		}
		if err := advance(d, event.State, event.SessionID); err != nil {
			return err
		}
	case "result":
		if !canonicalID.MatchString(event.UserMessageUUID) || !canonicalID.MatchString(event.SessionID) || !c.acceptSessionLocked(event.SessionID) {
			return protocolError("invalid result identity", true)
		}
		d := c.deliveries[event.UserMessageUUID]
		if d == nil || !d.queued || d.result != nil || event.Subtype == "" || event.TerminalReason == "" {
			return protocolError("invalid or duplicate correlated result", true)
		}
		d.result = &Result{MessageID: event.UserMessageUUID, SessionID: event.SessionID, Subtype: event.Subtype, TerminalReason: event.TerminalReason, Text: event.Result, IsError: event.IsError}
	case "user", "assistant":
		// Replayed user and assistant content are transcript data. Delivery
		// truth comes only from lifecycle and result events.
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

func (c *Controller) fail(err error) {
	c.mu.Lock()
	if c.terminalErr == nil {
		c.terminalErr = err
		c.signalLocked()
	}
	c.mu.Unlock()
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
