package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	maximumLine          = 1 << 20
	maximumNotifications = 4096
	maximumStderr        = 64 << 10
)

var canonicalID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type LaunchOptions struct {
	Executable  string
	Args        []string
	Directory   string
	Environment []string
	CloseGrace  time.Duration
}

type rpcResponse struct {
	ID     json.RawMessage `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

type pendingResponse struct {
	response rpcResponse
	err      error
}

type Controller struct {
	cmd           *exec.Cmd
	stdin         io.WriteCloser
	writeMu       sync.Mutex
	mu            sync.Mutex
	nextID        int64
	pending       map[string]chan pendingResponse
	notifications []Notification
	notify        chan struct{}
	terminalErr   error
	wait          chan error
	closeGrace    time.Duration
	stderr        *boundedBuffer
	closeOnce     sync.Once
}

func Launch(ctx context.Context, options LaunchOptions) (*Controller, error) {
	if options.Executable == "" || (options.Directory != "" && !filepath.IsAbs(options.Directory)) {
		return nil, errors.New("executable and absolute launch directory are required")
	}
	if options.CloseGrace <= 0 {
		options.CloseGrace = 2 * time.Second
	}
	if options.CloseGrace > 30*time.Second {
		return nil, errors.New("close grace exceeds 30 seconds")
	}
	cmd := exec.Command(options.Executable, options.Args...)
	cmd.Dir = options.Directory
	if len(options.Environment) > 0 {
		cmd.Env = append([]string(nil), options.Environment...)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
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
	controller := &Controller{cmd: cmd, stdin: stdin, nextID: 1, pending: make(map[string]chan pendingResponse), notify: make(chan struct{}, 1), wait: make(chan error, 1), closeGrace: options.CloseGrace, stderr: &boundedBuffer{limit: maximumStderr}}
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	go func() { _, _ = io.Copy(controller.stderr, stderr) }()
	go controller.readLoop(stdout)
	go func() {
		err := cmd.Wait()
		if err == nil {
			controller.fail(io.EOF)
		} else {
			controller.fail(err)
		}
		controller.wait <- err
		close(controller.wait)
	}()
	var initialized struct{ UserAgent, PlatformFamily, PlatformOs, CodexHome string }
	if err = controller.call(ctx, "initialize", map[string]any{"clientInfo": map[string]string{"name": "teamup-session-manager", "version": "1"}, "capabilities": map[string]any{"experimentalApi": true}}, &initialized, false); err != nil {
		controller.Close(context.Background())
		return nil, err
	}
	if !strings.Contains(initialized.UserAgent, PinnedVersion) || initialized.PlatformOs != "linux" || !filepath.IsAbs(initialized.CodexHome) {
		controller.Close(context.Background())
		return nil, &ControllerError{Kind: ErrorProtocol, Method: "initialize", Message: "incompatible App Server identity"}
	}
	if err = controller.write(map[string]any{"jsonrpc": "2.0", "method": "initialized", "params": map[string]any{}}); err != nil {
		controller.Close(context.Background())
		return nil, err
	}
	return controller, nil
}

func (c *Controller) Start(ctx context.Context, options StartOptions) (Thread, error) {
	if !filepath.IsAbs(options.CWD) || filepath.Clean(options.CWD) != options.CWD {
		return Thread{}, errors.New("start cwd must be canonical and absolute")
	}
	params := map[string]any{"cwd": options.CWD, "ephemeral": false, "sessionStartSource": "startup"}
	if options.Model != "" {
		params["model"] = options.Model
	}
	if options.Config != nil {
		params["config"] = options.Config
	}
	if options.BaseInstructions != "" {
		params["baseInstructions"] = options.BaseInstructions
	}
	var envelope struct {
		Thread json.RawMessage `json:"thread"`
	}
	if err := c.call(ctx, "thread/start", params, &envelope, true); err != nil {
		return Thread{}, err
	}
	return decodeThread(envelope.Thread, "", options.CWD)
}

func (c *Controller) Resume(ctx context.Context, options ResumeOptions) (Thread, error) {
	if !canonicalID.MatchString(options.ThreadID) || !filepath.IsAbs(options.CWD) || filepath.Clean(options.CWD) != options.CWD {
		return Thread{}, errors.New("resume requires exact thread ID and canonical absolute cwd")
	}
	params := map[string]any{"threadId": options.ThreadID, "cwd": options.CWD, "excludeTurns": false}
	if options.Model != "" {
		params["model"] = options.Model
	}
	if options.Config != nil {
		params["config"] = options.Config
	}
	var envelope struct {
		Thread json.RawMessage `json:"thread"`
	}
	if err := c.call(ctx, "thread/resume", params, &envelope, true); err != nil {
		return Thread{}, err
	}
	return decodeThread(envelope.Thread, options.ThreadID, options.CWD)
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
	return decodeThread(envelope.Thread, threadID, "")
}

func (c *Controller) StartOnboarding(ctx context.Context, threadID, correlation, text string) (Turn, error) {
	if !canonicalID.MatchString(threadID) || !validBounded(correlation, 256) || !validBounded(text, 16<<10) {
		return Turn{}, errors.New("invalid onboarding input")
	}
	var envelope struct {
		Turn Turn `json:"turn"`
	}
	params := map[string]any{"threadId": threadID, "clientUserMessageId": correlation, "input": []map[string]any{{"type": "text", "text": text}}}
	if err := c.call(ctx, "turn/start", params, &envelope, true); err != nil {
		return Turn{}, err
	}
	if err := validateTurn(envelope.Turn); err != nil {
		return Turn{}, err
	}
	return envelope.Turn, nil
}

func (c *Controller) WaitTurnTerminal(ctx context.Context, threadID, turnID string) (Turn, error) {
	if !canonicalID.MatchString(threadID) || !canonicalID.MatchString(turnID) {
		return Turn{}, errors.New("invalid thread or turn ID")
	}
	for {
		c.mu.Lock()
		for index, event := range c.notifications {
			if event.Method != "turn/completed" {
				continue
			}
			var value struct {
				ThreadID string `json:"threadId"`
				Turn     Turn   `json:"turn"`
			}
			if json.Unmarshal(event.Params, &value) == nil && value.ThreadID == threadID && value.Turn.ID == turnID {
				c.notifications = append(c.notifications[:index], c.notifications[index+1:]...)
				c.mu.Unlock()
				if err := validateTurn(value.Turn); err != nil {
					return Turn{}, err
				}
				if !value.Turn.Terminal() {
					return Turn{}, &ControllerError{Kind: ErrorProtocol, Method: "turn/completed", Message: "notification carried non-terminal turn"}
				}
				return value.Turn, nil
			}
		}
		terminal := c.terminalErr
		c.mu.Unlock()
		if terminal != nil {
			return Turn{}, &ControllerError{Kind: ErrorTransport, Method: "turn/completed", Message: "transport ended before terminal observation", OutcomeUnknown: true, Cause: terminal}
		}
		select {
		case <-ctx.Done():
			return Turn{}, &ControllerError{Kind: ErrorTimeout, Method: "turn/completed", Message: ctx.Err().Error(), OutcomeUnknown: true, Cause: ctx.Err()}
		case <-c.notify:
		}
	}
}

func (c *Controller) NextNotification(ctx context.Context) (Notification, error) {
	for {
		c.mu.Lock()
		if len(c.notifications) > 0 {
			event := c.notifications[0]
			c.notifications = c.notifications[1:]
			c.mu.Unlock()
			return event, nil
		}
		terminal := c.terminalErr
		c.mu.Unlock()
		if terminal != nil {
			return Notification{}, terminal
		}
		select {
		case <-ctx.Done():
			return Notification{}, ctx.Err()
		case <-c.notify:
		}
	}
}

// Stderr returns the bounded diagnostic tail captured from the owned process.
// A caller must redact it before including it in a public result.
func (c *Controller) Stderr() string { return c.stderr.String() }

func (c *Controller) Close(ctx context.Context) error {
	var result error
	c.closeOnce.Do(func() {
		_ = c.stdin.Close()
		timer := time.NewTimer(c.closeGrace)
		defer timer.Stop()
		select {
		case err := <-c.wait:
			result = normalizeExit(err)
			return
		case <-ctx.Done():
		case <-timer.C:
		}
		if c.cmd.Process != nil {
			_ = syscall.Kill(-c.cmd.Process.Pid, syscall.SIGTERM)
		}
		timer.Reset(c.closeGrace)
		select {
		case err := <-c.wait:
			result = normalizeExit(err)
			return
		case <-ctx.Done():
		case <-timer.C:
		}
		if c.cmd.Process != nil {
			_ = syscall.Kill(-c.cmd.Process.Pid, syscall.SIGKILL)
		}
		select {
		case err := <-c.wait:
			result = normalizeExit(err)
		case <-time.After(c.closeGrace):
			result = errors.New("App Server did not exit after SIGKILL")
		}
	})
	return result
}

func (c *Controller) call(ctx context.Context, method string, params any, target any, effect bool) error {
	id := c.reserve()
	key := fmt.Sprint(id)
	responseChannel := make(chan pendingResponse, 1)
	c.mu.Lock()
	if c.terminalErr != nil {
		err := c.terminalErr
		c.mu.Unlock()
		return &ControllerError{Kind: ErrorTransport, Method: method, Message: "transport is closed", Cause: err}
	}
	c.pending[key] = responseChannel
	c.mu.Unlock()
	if err := c.write(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		c.removePending(key)
		return &ControllerError{Kind: ErrorTransport, Method: method, Message: "request write failed", OutcomeUnknown: effect, Cause: err}
	}
	select {
	case received := <-responseChannel:
		if received.err != nil {
			return &ControllerError{Kind: ErrorTransport, Method: method, Message: "response was lost", OutcomeUnknown: effect, Cause: received.err}
		}
		if received.response.Error != nil {
			kind := ErrorRPC
			if method == "thread/resume" && received.response.Error.Code == -32600 && strings.Contains(received.response.Error.Message, "active writer") {
				kind = ErrorBusy
			}
			return &ControllerError{Kind: kind, Method: method, Code: received.response.Error.Code, Message: received.response.Error.Message, DefiniteNoEffect: true}
		}
		if len(received.response.Result) == 0 {
			return &ControllerError{Kind: ErrorProtocol, Method: method, Message: "missing result", OutcomeUnknown: effect}
		}
		if err := json.Unmarshal(received.response.Result, target); err != nil {
			return &ControllerError{Kind: ErrorProtocol, Method: method, Message: "invalid result", OutcomeUnknown: effect, Cause: err}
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
func (c *Controller) write(value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if len(data) > maximumLine {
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
		line := append([]byte(nil), scanner.Bytes()...)
		var header struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(line, &header); err != nil {
			c.fail(&ControllerError{Kind: ErrorProtocol, Message: "malformed JSON-RPC", Cause: err})
			return
		}
		if len(header.ID) > 0 {
			if header.Method != "" {
				c.fail(&ControllerError{Kind: ErrorProtocol, Message: "unexpected server request"})
				return
			}
			var response rpcResponse
			if err := json.Unmarshal(line, &response); err != nil {
				c.fail(err)
				return
			}
			key := string(response.ID)
			c.mu.Lock()
			pending := c.pending[key]
			delete(c.pending, key)
			c.mu.Unlock()
			if pending != nil {
				pending <- pendingResponse{response: response}
			}
			continue
		}
		if header.Method == "" {
			c.fail(&ControllerError{Kind: ErrorProtocol, Message: "message has neither ID nor method"})
			return
		}
		c.mu.Lock()
		if len(c.notifications) >= maximumNotifications {
			c.mu.Unlock()
			c.fail(&ControllerError{Kind: ErrorProtocol, Message: "notification queue overflow"})
			return
		}
		c.notifications = append(c.notifications, Notification{Method: header.Method, Params: append(json.RawMessage(nil), header.Params...)})
		c.mu.Unlock()
		select {
		case c.notify <- struct{}{}:
		default:
		}
	}
	err := scanner.Err()
	if err == nil {
		err = io.EOF
	}
	c.fail(err)
}
func (c *Controller) fail(err error) {
	c.mu.Lock()
	if c.terminalErr == nil {
		c.terminalErr = err
	}
	pending := c.pending
	c.pending = make(map[string]chan pendingResponse)
	c.mu.Unlock()
	for _, channel := range pending {
		channel <- pendingResponse{err: err}
	}
	select {
	case c.notify <- struct{}{}:
	default:
	}
}

func decodeThread(raw json.RawMessage, wantedID, wantedCWD string) (Thread, error) {
	var thread Thread
	if len(raw) == 0 || json.Unmarshal(raw, &thread) != nil || !canonicalID.MatchString(thread.ID) || !filepath.IsAbs(thread.CWD) {
		return Thread{}, &ControllerError{Kind: ErrorProtocol, Message: "invalid thread response"}
	}
	if wantedID != "" && thread.ID != wantedID {
		return Thread{}, &ControllerError{Kind: ErrorProtocol, Message: "native thread identity changed"}
	}
	if wantedCWD != "" && filepath.Clean(thread.CWD) != filepath.Clean(wantedCWD) {
		return Thread{}, &ControllerError{Kind: ErrorProtocol, Message: "native cwd changed"}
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
