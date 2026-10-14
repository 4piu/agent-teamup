package antigravity

import (
	"bufio"
	"bytes"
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
	maximumPrompt = 64 << 10
	maximumLine   = 24 << 20
	maximumStderr = 64 << 10
)

var canonicalConversationID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

var terminalStatuses = map[string]bool{
	"SUCCESS": true, "ERROR": true, "CANCELED": true, "INTERRUPTED": true,
	"INVALID": true, "WAITING": true, "RUNNING": true,
}

type streamEnvelope struct {
	Event          string `json:"event"`
	ConversationID string `json:"conversation_id"`
	Init           struct {
		Directory      string   `json:"cwd"`
		Tools          []string `json:"tools"`
		PermissionMode string   `json:"permission_mode"`
		Model          string   `json:"model"`
		Agent          string   `json:"agent"`
	} `json:"init"`
	StepUpdate struct {
		ConversationID string `json:"conversation_id"`
	} `json:"step_update"`
	Result struct {
		ConversationID string `json:"conversation_id"`
		Status         string `json:"status"`
		Response       string `json:"response"`
		Error          string `json:"error"`
		NumTurns       int    `json:"num_turns"`
	} `json:"result"`
}

type initOutcome struct {
	value Initialization
	err   error
}

type resultOutcome struct {
	value Result
	err   error
}

// Controller owns one pinned Antigravity streaming process. Prompts are
// serialized because the provider documents waiting for one result before
// writing the next input.
type Controller struct {
	cmd        *exec.Cmd
	stdin      io.WriteCloser
	turn       chan struct{}
	results    chan resultOutcome
	init       Initialization
	done       chan struct{}
	streamDone chan struct{}
	wait       chan error
	closeGrace time.Duration
	stderr     *cappedBuffer

	mu          sync.Mutex
	terminalErr error
	lastTurns   int
	active      bool
	closeOnce   sync.Once
	closeErr    error
}

func Launch(ctx context.Context, options LaunchOptions) (*Controller, error) {
	if options.Executable == "" {
		return nil, errors.New("Antigravity executable is required")
	}
	if !filepath.IsAbs(options.Directory) || filepath.Clean(options.Directory) != options.Directory {
		return nil, errors.New("Antigravity launch directory must be canonical and absolute")
	}
	if options.ExpectedConversationID != "" && !canonicalConversationID.MatchString(options.ExpectedConversationID) {
		return nil, errors.New("expected Antigravity conversation ID must be an exact lowercase UUID")
	}
	arguments, err := managedArguments(options.Args, options.ExpectedConversationID)
	if err != nil {
		return nil, err
	}
	grace := options.CloseGrace
	if grace <= 0 {
		grace = 2 * time.Second
	}
	if grace > 30*time.Second {
		return nil, errors.New("Antigravity close grace exceeds 30 seconds")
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
		cmd: command, stdin: stdin, turn: make(chan struct{}, 1), results: make(chan resultOutcome, 1),
		done: make(chan struct{}), streamDone: make(chan struct{}), wait: make(chan error, 1), closeGrace: grace,
		stderr: &cappedBuffer{maximum: maximumStderr},
	}
	controller.turn <- struct{}{}
	if err = command.Start(); err != nil {
		return nil, err
	}
	go func() { _, _ = io.Copy(controller.stderr, stderr) }()
	initialized := make(chan initOutcome, 1)
	readComplete := make(chan struct{})
	go func() {
		controller.readLoop(stdout, options, initialized)
		close(readComplete)
		close(controller.streamDone)
	}()
	go func() {
		<-readComplete
		err := command.Wait()
		controller.mu.Lock()
		if controller.terminalErr == nil {
			if err == nil {
				controller.terminalErr = io.EOF
			} else {
				controller.terminalErr = fmt.Errorf("Antigravity exited: %w", err)
			}
		}
		controller.mu.Unlock()
		// Close returns once it receives from wait, and callers then treat
		// Done as proof of exit, so done is closed before the buffered send.
		close(controller.done)
		controller.wait <- err
		close(controller.wait)
	}()

	select {
	case outcome := <-initialized:
		if outcome.err != nil {
			_ = controller.stopAfterFailedLaunch()
			return nil, outcome.err
		}
		controller.init = outcome.value
		return controller, nil
	case <-ctx.Done():
		_ = controller.stopAfterFailedLaunch()
		return nil, &ControllerError{Kind: ErrorTimeout, Operation: "launch", Message: ctx.Err().Error(), DefiniteNoEffect: true, Cause: ctx.Err()}
	case <-controller.done:
		return nil, &ControllerError{Kind: ErrorTransport, Operation: "launch", Message: "process ended before a valid init event", DefiniteNoEffect: true, Cause: controller.currentTerminalError()}
	case <-controller.streamDone:
		return nil, &ControllerError{Kind: ErrorTransport, Operation: "launch", Message: "stream ended before a valid init event", DefiniteNoEffect: true, Cause: controller.currentTerminalError()}
	}
}

func managedArguments(base []string, expectedID string) ([]string, error) {
	for _, argument := range base {
		for _, forbidden := range []string{"-p", "--print", "--prompt", "-c", "--continue", "--conversation", "--input-format", "--output-format"} {
			if argument == forbidden || strings.HasPrefix(argument, forbidden+"=") {
				return nil, fmt.Errorf("Antigravity managed arguments must not override %s", forbidden)
			}
		}
	}
	arguments := append([]string(nil), base...)
	arguments = append(arguments, "--input-format", "stream-json", "--output-format", "stream-json")
	if expectedID != "" {
		arguments = append(arguments, "--conversation", expectedID)
	}
	return arguments, nil
}

func (controller *Controller) Initialization() Initialization {
	value := controller.init
	value.Tools = append([]string(nil), value.Tools...)
	return value
}

func (controller *Controller) ConversationID() string { return controller.init.ConversationID }

// Prompt returns only the terminal result for this input. If cancellation or
// transport loss follows the write, the native effect remains unknown and the
// caller must not replay automatically.
func (controller *Controller) Prompt(ctx context.Context, text string) (Result, error) {
	if len(text) == 0 || len(text) > maximumPrompt {
		return Result{}, errors.New("Antigravity prompt must be bounded and non-empty")
	}
	select {
	case <-ctx.Done():
		return Result{}, &ControllerError{Kind: ErrorTimeout, Operation: "prompt", Message: ctx.Err().Error(), DefiniteNoEffect: true, Cause: ctx.Err()}
	case <-controller.done:
		return Result{}, &ControllerError{Kind: ErrorTransport, Operation: "prompt", Message: "transport is closed", DefiniteNoEffect: true, Cause: controller.currentTerminalError()}
	case <-controller.streamDone:
		return Result{}, &ControllerError{Kind: ErrorTransport, Operation: "prompt", Message: "stream is closed", DefiniteNoEffect: true, Cause: controller.currentTerminalError()}
	case <-controller.turn:
	}
	controller.mu.Lock()
	if controller.terminalErr != nil {
		err := controller.terminalErr
		controller.mu.Unlock()
		controller.releaseTurn()
		return Result{}, &ControllerError{Kind: ErrorTransport, Operation: "prompt", Message: "transport is closed", DefiniteNoEffect: true, Cause: err}
	}
	controller.active = true
	controller.mu.Unlock()
	frame, err := json.Marshal(map[string]any{"event": "user", "message": map[string]string{"content": text}})
	if err != nil {
		controller.setInactive()
		controller.releaseTurn()
		return Result{}, err
	}
	frame = append(frame, '\n')
	written, writeErr := controller.stdin.Write(frame)
	if writeErr != nil || written != len(frame) {
		if written == 0 {
			controller.setInactive()
			controller.releaseTurn()
		} else {
			go controller.drainTurn()
		}
		return Result{}, &ControllerError{Kind: ErrorTransport, Operation: "prompt", Message: "prompt write failed", OutcomeUnknown: written > 0, DefiniteNoEffect: written == 0, Cause: writeErr}
	}
	select {
	case outcome := <-controller.results:
		controller.releaseTurn()
		return outcome.value, outcome.err
	case <-controller.done:
		select {
		case outcome := <-controller.results:
			controller.releaseTurn()
			return outcome.value, outcome.err
		default:
		}
		controller.releaseTurn()
		return Result{}, &ControllerError{Kind: ErrorTransport, Operation: "prompt", Message: "transport ended before the correlated result", OutcomeUnknown: true, Cause: controller.currentTerminalError()}
	case <-controller.streamDone:
		select {
		case outcome := <-controller.results:
			controller.releaseTurn()
			return outcome.value, outcome.err
		default:
		}
		controller.releaseTurn()
		return Result{}, &ControllerError{Kind: ErrorTransport, Operation: "prompt", Message: "stream ended before the correlated result", OutcomeUnknown: true, Cause: controller.currentTerminalError()}
	case <-ctx.Done():
		go controller.drainTurn()
		return Result{}, &ControllerError{Kind: ErrorTimeout, Operation: "prompt", Message: ctx.Err().Error(), OutcomeUnknown: true, Cause: ctx.Err()}
	}
}

func (controller *Controller) drainTurn() {
	select {
	case <-controller.results:
	case <-controller.done:
	case <-controller.streamDone:
	}
	controller.releaseTurn()
}

func (controller *Controller) releaseTurn() {
	select {
	case controller.turn <- struct{}{}:
	default:
	}
}

func (controller *Controller) Idle() bool { return len(controller.turn) == 1 }

func (controller *Controller) readLoop(stdout io.Reader, options LaunchOptions, initialized chan<- initOutcome) {
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64<<10), maximumLine)
	initSent := false
	conversationID := ""
	fail := func(err error) {
		controller.setTerminalError(err)
		if !initSent {
			initSent = true
			initialized <- initOutcome{err: &ControllerError{Kind: ErrorProtocol, Operation: "launch", Message: err.Error(), DefiniteNoEffect: true, Cause: err}}
		}
	}
	for scanner.Scan() {
		var envelope streamEnvelope
		if err := json.Unmarshal(scanner.Bytes(), &envelope); err != nil {
			fail(fmt.Errorf("invalid Antigravity stream JSON: %w", err))
			return
		}
		switch envelope.Event {
		case "init":
			if initSent || !canonicalConversationID.MatchString(envelope.ConversationID) || envelope.Init.Directory != options.Directory {
				fail(errors.New("invalid or duplicate Antigravity init event"))
				return
			}
			if options.ExpectedConversationID != "" && envelope.ConversationID != options.ExpectedConversationID {
				fail(errors.New("Antigravity resumed a different conversation"))
				return
			}
			initSent = true
			conversationID = envelope.ConversationID
			initialized <- initOutcome{value: Initialization{
				ConversationID: envelope.ConversationID, Directory: envelope.Init.Directory,
				Tools: append([]string(nil), envelope.Init.Tools...), PermissionMode: envelope.Init.PermissionMode,
				Model: envelope.Init.Model, Agent: envelope.Init.Agent,
			}}
		case "step_update":
			controller.mu.Lock()
			active := controller.active
			controller.mu.Unlock()
			if !initSent || !active || envelope.StepUpdate.ConversationID != conversationID {
				fail(errors.New("Antigravity step update has mismatched conversation identity"))
				return
			}
		case "result":
			if !initSent || envelope.Result.ConversationID != conversationID || !terminalStatuses[envelope.Result.Status] || envelope.Result.NumTurns < 0 {
				fail(errors.New("invalid Antigravity terminal result"))
				return
			}
			controller.mu.Lock()
			if !controller.active || controller.lastTurns > 0 && envelope.Result.NumTurns != controller.lastTurns+1 {
				controller.mu.Unlock()
				fail(errors.New("Antigravity result is unsolicited or its cumulative turn counter is not consecutive"))
				return
			}
			controller.lastTurns = envelope.Result.NumTurns
			controller.active = false
			controller.mu.Unlock()
			controller.results <- resultOutcome{value: Result{
				ConversationID: envelope.Result.ConversationID, Status: envelope.Result.Status,
				Response: envelope.Result.Response, Error: envelope.Result.Error, NumTurns: envelope.Result.NumTurns,
			}}
		default:
			fail(fmt.Errorf("unsupported Antigravity output event %q", envelope.Event))
			return
		}
	}
	if err := scanner.Err(); err != nil {
		fail(fmt.Errorf("read Antigravity stream: %w", err))
		return
	}
	if !initSent {
		fail(io.EOF)
		return
	}
	controller.setTerminalError(io.EOF)
}

func (controller *Controller) setTerminalError(err error) {
	controller.mu.Lock()
	if controller.terminalErr == nil {
		controller.terminalErr = err
	}
	controller.mu.Unlock()
}

func (controller *Controller) setInactive() {
	controller.mu.Lock()
	controller.active = false
	controller.mu.Unlock()
}

func (controller *Controller) currentTerminalError() error {
	controller.mu.Lock()
	defer controller.mu.Unlock()
	return controller.terminalErr
}

func (controller *Controller) Close(ctx context.Context) error {
	controller.closeOnce.Do(func() {
		_ = controller.stdin.Close()
		select {
		case controller.closeErr = <-controller.wait:
		case <-ctx.Done():
			controller.closeErr = ctx.Err()
			controller.killProcessGroup()
		case <-time.After(controller.closeGrace):
			controller.closeErr = errors.New("Antigravity did not exit within close grace")
			controller.killProcessGroup()
		}
	})
	return controller.closeErr
}

func (controller *Controller) stopAfterFailedLaunch() error {
	_ = controller.stdin.Close()
	controller.killProcessGroup()
	select {
	case returnError := <-controller.wait:
		return returnError
	case <-time.After(controller.closeGrace):
		return errors.New("Antigravity launch cleanup timed out")
	}
}

func (controller *Controller) killProcessGroup() {
	if controller.cmd != nil && controller.cmd.Process != nil {
		_ = syscall.Kill(-controller.cmd.Process.Pid, syscall.SIGKILL)
		_ = controller.cmd.Process.Kill()
	}
}

type cappedBuffer struct {
	mu       sync.Mutex
	buffer   bytes.Buffer
	maximum  int
	exceeded bool
}

func (buffer *cappedBuffer) Write(value []byte) (int, error) {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	remaining := buffer.maximum - buffer.buffer.Len()
	if remaining > 0 {
		write := value
		if len(write) > remaining {
			write = write[:remaining]
			buffer.exceeded = true
		}
		_, _ = buffer.buffer.Write(write)
	} else {
		buffer.exceeded = true
	}
	return len(value), nil
}
