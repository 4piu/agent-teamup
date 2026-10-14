package pirpc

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
	maximumLine   = 24 << 20
	maximumStderr = 64 << 10
	maximumEvents = 256
)

var canonicalSessionID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type response struct {
	success bool
	message string
	data    json.RawMessage
}

type envelope struct {
	Type    string          `json:"type"`
	ID      string          `json:"id"`
	Command string          `json:"command"`
	Success bool            `json:"success"`
	Error   string          `json:"error"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

type Controller struct {
	cmd         *exec.Cmd
	stdin       io.WriteCloser
	writeMu     sync.Mutex
	mu          sync.Mutex
	nextID      uint64
	pending     map[string]chan response
	events      []Event
	eventSeq    uint64
	eventChange chan struct{}
	terminal    error
	done        chan struct{}
	wait        chan error
	stderr      *boundedBuffer
	closeGrace  time.Duration
	closeOnce   sync.Once
	closeErr    error
}

func Launch(ctx context.Context, options LaunchOptions) (*Controller, error) {
	if options.Executable == "" || !filepath.IsAbs(options.Directory) || filepath.Clean(options.Directory) != options.Directory {
		return nil, errors.New("Pi executable and canonical absolute launch directory are required")
	}
	if !canonicalSessionID.MatchString(options.SessionID) {
		return nil, errors.New("Pi managed session ID must be an exact lowercase UUID")
	}
	arguments, err := managedArguments(options)
	if err != nil {
		return nil, err
	}
	grace := options.CloseGrace
	if grace <= 0 {
		grace = 2 * time.Second
	}
	if grace > 30*time.Second {
		return nil, errors.New("Pi close grace exceeds 30 seconds")
	}
	command := exec.Command(options.Executable, arguments...)
	command.Dir = options.Directory
	if options.Environment != nil {
		command.Env = append([]string(nil), options.Environment...)
	}
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	stdin, err := command.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := command.StderrPipe()
	if err != nil {
		return nil, err
	}
	controller := &Controller{
		cmd: command, stdin: stdin, nextID: 1, pending: make(map[string]chan response),
		eventChange: make(chan struct{}), done: make(chan struct{}), wait: make(chan error, 1),
		stderr: &boundedBuffer{limit: maximumStderr}, closeGrace: grace,
	}
	if err = command.Start(); err != nil {
		return nil, err
	}
	go func() { _, _ = io.Copy(controller.stderr, stderr) }()
	readDone := make(chan struct{})
	go func() { controller.readLoop(stdout); close(readDone) }()
	go func() {
		<-readDone
		waitErr := command.Wait()
		controller.mu.Lock()
		if controller.terminal == nil {
			if waitErr == nil {
				controller.terminal = io.EOF
			} else {
				controller.terminal = fmt.Errorf("Pi exited: %w", waitErr)
			}
		}
		controller.mu.Unlock()
		// Close returns once it receives from wait, and callers then treat
		// Done as proof of exit, so done is closed before the buffered send.
		close(controller.done)
		controller.wait <- waitErr
		close(controller.wait)
	}()

	state, err := controller.GetState(ctx)
	if err != nil {
		_ = controller.stopAfterFailedLaunch()
		return nil, err
	}
	if state.SessionID != options.SessionID {
		_ = controller.stopAfterFailedLaunch()
		return nil, &ControllerError{Kind: ErrorProtocol, Operation: "launch", Message: "Pi returned a different native session ID", DefiniteNoEffect: true}
	}
	return controller, nil
}

func managedArguments(options LaunchOptions) ([]string, error) {
	for _, value := range append(append([]string(nil), options.ArgumentPrefix...), options.Provider, options.Model, options.Thinking) {
		if len(value) > 512 || strings.IndexByte(value, 0) >= 0 || strings.TrimSpace(value) != value {
			return nil, errors.New("Pi managed argument contains an invalid value")
		}
	}
	arguments := append([]string(nil), options.ArgumentPrefix...)
	arguments = append(arguments, "--mode", "rpc", "--approve", "--offline")
	if options.Existing {
		arguments = append(arguments, "--session", options.SessionID)
	} else {
		arguments = append(arguments, "--session-id", options.SessionID)
	}
	if options.Provider != "" {
		arguments = append(arguments, "--provider", options.Provider)
	}
	if options.Model != "" {
		arguments = append(arguments, "--model", options.Model)
	}
	if options.Thinking != "" {
		arguments = append(arguments, "--thinking", options.Thinking)
	}
	if len(options.Extensions) > 16 {
		return nil, errors.New("Pi managed launch has too many extensions")
	}
	for _, extension := range options.Extensions {
		if !filepath.IsAbs(extension) || filepath.Clean(extension) != extension {
			return nil, errors.New("Pi extension paths must be canonical and absolute")
		}
		arguments = append(arguments, "--extension", extension)
	}
	return arguments, nil
}

func (controller *Controller) GetState(ctx context.Context) (State, error) {
	var state State
	if err := controller.call(ctx, "get_state", nil, &state, false); err != nil {
		return State{}, err
	}
	if !canonicalSessionID.MatchString(state.SessionID) || len(state.SteeringMode) > 128 || len(state.FollowUpMode) > 128 {
		return State{}, &ControllerError{Kind: ErrorProtocol, Operation: "get_state", Message: "invalid Pi state", DefiniteNoEffect: true}
	}
	return state, nil
}

func (controller *Controller) AvailableThinkingLevels(ctx context.Context) ([]string, error) {
	var result struct {
		Levels []string `json:"levels"`
	}
	if err := controller.call(ctx, "get_available_thinking_levels", nil, &result, false); err != nil {
		return nil, err
	}
	if len(result.Levels) > 32 {
		return nil, &ControllerError{Kind: ErrorProtocol, Operation: "get_available_thinking_levels", Message: "too many thinking levels", DefiniteNoEffect: true}
	}
	for _, level := range result.Levels {
		if level == "" || len(level) > 64 || strings.TrimSpace(level) != level {
			return nil, &ControllerError{Kind: ErrorProtocol, Operation: "get_available_thinking_levels", Message: "invalid thinking level", DefiniteNoEffect: true}
		}
	}
	return append([]string(nil), result.Levels...), nil
}

// PromptAndWaitSettled starts one Pi turn and returns only after Pi emits its
// terminal agent_settled event and confirms that the native session is idle.
// This is deliberately stronger than the prompt command's acceptance reply.
// The caller must serialize native turn submission for this controller.
func (controller *Controller) PromptAndWaitSettled(ctx context.Context, text string) (Event, error) {
	if text == "" || len(text) > 64<<10 {
		return Event{}, errors.New("Pi prompt must be bounded and non-empty")
	}
	state, err := controller.GetState(ctx)
	if err != nil {
		return Event{}, err
	}
	if state.IsStreaming {
		return Event{}, &ControllerError{Kind: ErrorRemote, Operation: "prompt", Message: "Pi already has an active turn", DefiniteNoEffect: true}
	}
	after := controller.EventSequence()
	if err = controller.call(ctx, "prompt", map[string]string{"message": text}, nil, true); err != nil {
		return Event{}, err
	}
	settled, err := controller.WaitForEventAfter(ctx, after, "agent_settled")
	if err != nil {
		kind := ErrorTransport
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			kind = ErrorTimeout
		}
		return Event{}, &ControllerError{Kind: kind, Operation: "prompt", Message: "Pi turn settlement was not observed", OutcomeUnknown: true, Cause: err}
	}
	state, err = controller.GetState(ctx)
	if err != nil {
		return Event{}, &ControllerError{Kind: ErrorTransport, Operation: "prompt", Message: "Pi idleness after settlement could not be confirmed", OutcomeUnknown: true, Cause: err}
	}
	if state.IsStreaming {
		return Event{}, &ControllerError{Kind: ErrorProtocol, Operation: "prompt", Message: "Pi remained active after agent_settled", OutcomeUnknown: true}
	}
	return settled, nil
}

// FollowUp returns when Pi has accepted the instruction into its native
// follow-up queue. It does not claim that the instruction has executed.
func (controller *Controller) FollowUp(ctx context.Context, text string) error {
	return controller.messageCommand(ctx, "follow_up", text)
}

// SteerQueued returns only Pi's native queue acknowledgement. Teamup must not
// advertise this as its stronger executed-steer method until a correlated
// receiver-side execution receipt is proven.
func (controller *Controller) SteerQueued(ctx context.Context, text string) error {
	return controller.messageCommand(ctx, "steer", text)
}

func (controller *Controller) messageCommand(ctx context.Context, command, text string) error {
	if text == "" || len(text) > 64<<10 {
		return errors.New("Pi instruction must be bounded and non-empty")
	}
	return controller.call(ctx, command, map[string]string{"message": text}, nil, true)
}

func (controller *Controller) Abort(ctx context.Context) error {
	return controller.call(ctx, "abort", nil, nil, true)
}

func (controller *Controller) SetModel(ctx context.Context, provider, model string) error {
	if provider == "" || model == "" || len(provider) > 256 || len(model) > 256 || strings.TrimSpace(provider) != provider || strings.TrimSpace(model) != model {
		return errors.New("Pi model selection requires bounded exact provider and model")
	}
	return controller.call(ctx, "set_model", map[string]string{"provider": provider, "modelId": model}, nil, true)
}

func (controller *Controller) SetThinking(ctx context.Context, level string) error {
	if level == "" || len(level) > 64 || strings.TrimSpace(level) != level {
		return errors.New("Pi thinking selection requires a bounded exact level")
	}
	return controller.call(ctx, "set_thinking_level", map[string]string{"level": level}, nil, true)
}

func (controller *Controller) EventsAfter(sequence uint64) []Event {
	controller.mu.Lock()
	defer controller.mu.Unlock()
	result := make([]Event, 0, len(controller.events))
	for _, event := range controller.events {
		if event.Sequence > sequence {
			copyEvent := event
			copyEvent.Raw = append([]byte(nil), event.Raw...)
			result = append(result, copyEvent)
		}
	}
	return result
}

// EventSequence returns the latest native event cursor observed by this
// controller. It can be passed to WaitForEventAfter to exclude older turns.
func (controller *Controller) EventSequence() uint64 {
	controller.mu.Lock()
	defer controller.mu.Unlock()
	return controller.eventSeq
}

// WaitForEventAfter waits for an exact Pi event type newer than sequence.
// Events remain bounded; callers should capture the cursor immediately before
// the operation whose completion they intend to correlate.
func (controller *Controller) WaitForEventAfter(ctx context.Context, sequence uint64, eventType string) (Event, error) {
	if eventType == "" || len(eventType) > 128 || strings.TrimSpace(eventType) != eventType {
		return Event{}, errors.New("Pi event type must be bounded and non-empty")
	}
	for {
		controller.mu.Lock()
		for _, event := range controller.events {
			if event.Sequence > sequence && event.Type == eventType {
				copyEvent := event
				copyEvent.Raw = append([]byte(nil), event.Raw...)
				controller.mu.Unlock()
				return copyEvent, nil
			}
		}
		terminal := controller.terminal
		changed := controller.eventChange
		controller.mu.Unlock()
		if terminal != nil {
			return Event{}, terminal
		}
		select {
		case <-ctx.Done():
			return Event{}, ctx.Err()
		case <-controller.done:
			return Event{}, controller.currentTerminal()
		case <-changed:
		}
	}
}

func (controller *Controller) Done() <-chan struct{} { return controller.done }

func (controller *Controller) call(ctx context.Context, command string, params map[string]string, target any, mayEffect bool) error {
	controller.mu.Lock()
	if controller.terminal != nil {
		err := controller.terminal
		controller.mu.Unlock()
		return &ControllerError{Kind: ErrorTransport, Operation: command, Message: "transport is closed", DefiniteNoEffect: true, Cause: err}
	}
	id := fmt.Sprintf("teamup-%d", controller.nextID)
	controller.nextID++
	result := make(chan response, 1)
	controller.pending[id] = result
	controller.mu.Unlock()

	request := map[string]any{"type": command, "id": id}
	for name, value := range params {
		request[name] = value
	}
	frame, err := json.Marshal(request)
	if err != nil {
		controller.removePending(id)
		return err
	}
	frame = append(frame, '\n')
	controller.writeMu.Lock()
	written, writeErr := controller.stdin.Write(frame)
	controller.writeMu.Unlock()
	if writeErr != nil || written != len(frame) {
		controller.removePending(id)
		return &ControllerError{Kind: ErrorTransport, Operation: command, Message: "request write failed", DefiniteNoEffect: written == 0, OutcomeUnknown: mayEffect && written > 0, Cause: writeErr}
	}
	select {
	case reply, ok := <-result:
		if !ok {
			return &ControllerError{Kind: ErrorTransport, Operation: command, Message: "transport ended before the correlated response", OutcomeUnknown: mayEffect, DefiniteNoEffect: !mayEffect, Cause: controller.currentTerminal()}
		}
		if !reply.success {
			return &ControllerError{Kind: ErrorRemote, Operation: command, Message: reply.message, DefiniteNoEffect: true}
		}
		if target != nil && len(reply.data) != 0 && string(reply.data) != "null" {
			if err = json.Unmarshal(reply.data, target); err != nil {
				return &ControllerError{Kind: ErrorProtocol, Operation: command, Message: "invalid response data", OutcomeUnknown: mayEffect, DefiniteNoEffect: !mayEffect, Cause: err}
			}
		}
		return nil
	case <-ctx.Done():
		controller.removePending(id)
		return &ControllerError{Kind: ErrorTimeout, Operation: command, Message: ctx.Err().Error(), OutcomeUnknown: mayEffect, DefiniteNoEffect: !mayEffect, Cause: ctx.Err()}
	case <-controller.done:
		controller.removePending(id)
		return &ControllerError{Kind: ErrorTransport, Operation: command, Message: "transport ended before the correlated response", OutcomeUnknown: mayEffect, DefiniteNoEffect: !mayEffect, Cause: controller.currentTerminal()}
	}
}

func (controller *Controller) readLoop(reader io.Reader) {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 64<<10), maximumLine)
	for scanner.Scan() {
		line := append([]byte(nil), scanner.Bytes()...)
		var value envelope
		if err := json.Unmarshal(line, &value); err != nil || value.Type == "" {
			controller.fail(&ControllerError{Kind: ErrorProtocol, Operation: "read", Message: "invalid Pi RPC frame", Cause: err})
			return
		}
		if value.Type == "response" {
			if value.ID == "" {
				controller.fail(&ControllerError{Kind: ErrorProtocol, Operation: "read", Message: "response is missing request ID"})
				return
			}
			controller.mu.Lock()
			pending := controller.pending[value.ID]
			delete(controller.pending, value.ID)
			controller.mu.Unlock()
			if pending == nil {
				controller.fail(&ControllerError{Kind: ErrorProtocol, Operation: "read", Message: "response has unknown request ID"})
				return
			}
			message := value.Error
			if message == "" {
				message = value.Message
			}
			pending <- response{success: value.Success, message: message, data: value.Data}
			continue
		}
		controller.mu.Lock()
		controller.eventSeq++
		controller.events = append(controller.events, Event{Sequence: controller.eventSeq, Type: value.Type, Raw: line})
		if len(controller.events) > maximumEvents {
			copy(controller.events, controller.events[len(controller.events)-maximumEvents:])
			controller.events = controller.events[:maximumEvents]
		}
		controller.signalEventChangeLocked()
		controller.mu.Unlock()
	}
	if err := scanner.Err(); err != nil {
		controller.fail(&ControllerError{Kind: ErrorTransport, Operation: "read", Message: "Pi RPC stream failed", Cause: err})
	} else {
		controller.fail(io.EOF)
	}
}

func (controller *Controller) fail(err error) {
	controller.mu.Lock()
	if controller.terminal == nil {
		controller.terminal = err
	}
	pending := controller.pending
	controller.pending = make(map[string]chan response)
	controller.signalEventChangeLocked()
	controller.mu.Unlock()
	for _, waiter := range pending {
		close(waiter)
	}
}

func (controller *Controller) signalEventChangeLocked() {
	if controller.eventChange != nil {
		close(controller.eventChange)
	}
	controller.eventChange = make(chan struct{})
}

func (controller *Controller) removePending(id string) {
	controller.mu.Lock()
	delete(controller.pending, id)
	controller.mu.Unlock()
}

func (controller *Controller) currentTerminal() error {
	controller.mu.Lock()
	defer controller.mu.Unlock()
	return controller.terminal
}

func (controller *Controller) Close(ctx context.Context) error {
	controller.closeOnce.Do(func() {
		_ = controller.stdin.Close()
		timer := time.NewTimer(controller.closeGrace)
		defer timer.Stop()
		select {
		case waitErr := <-controller.wait:
			controller.closeErr = waitErr
		case <-ctx.Done():
			_ = syscall.Kill(-controller.cmd.Process.Pid, syscall.SIGKILL)
			<-controller.wait
			controller.closeErr = ctx.Err()
		case <-timer.C:
			_ = syscall.Kill(-controller.cmd.Process.Pid, syscall.SIGKILL)
			<-controller.wait
			controller.closeErr = errors.New("Pi process exceeded close grace and was killed")
		}
	})
	return controller.closeErr
}

func (controller *Controller) stopAfterFailedLaunch() error {
	ctx, cancel := context.WithTimeout(context.Background(), controller.closeGrace+time.Second)
	defer cancel()
	return controller.Close(ctx)
}

type boundedBuffer struct {
	mu    sync.Mutex
	bytes []byte
	limit int
}

func (buffer *boundedBuffer) Write(value []byte) (int, error) {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	original := len(value)
	remaining := buffer.limit - len(buffer.bytes)
	if remaining > 0 {
		if len(value) > remaining {
			value = value[:remaining]
		}
		buffer.bytes = append(buffer.bytes, value...)
	}
	return original, nil
}
