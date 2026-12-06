package acp

// Task state comes from the controlled model-free peer; these tests
// do not establish native-provider behavior or bridge/manager reachability.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
)

type controlledACPState struct {
	Event     string `json:"event"`
	Working   bool   `json:"working"`
	RequestID int64  `json:"request_id"`
	Prompts   int    `json:"prompts"`
	Cancels   int    `json:"cancels"`
	PID       int    `json:"pid"`
}

type controlledACPFixture struct {
	controller *Controller
	control    net.Conn
	writer     *json.Encoder
	reader     *json.Decoder
}

type promptObservation struct {
	result PromptResult
	err    error
}

func newControlledACPFixture(t *testing.T, overrides ...LaunchOptions) *controlledACPFixture {
	t.Helper()
	directory, err := os.MkdirTemp("", "tu-acp-idle.")
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(directory, "control.sock"), Net: "unix"})
	if err != nil {
		_ = os.Remove(directory)
		t.Fatal(err)
	}
	workspace := t.TempDir()
	fixture := &controlledACPFixture{}
	t.Cleanup(func() {
		if fixture.controller != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if err := fixture.controller.Close(ctx); err != nil {
				t.Errorf("close disposable ACP fixture: %v", err)
			}
		}
		if fixture.control != nil {
			_ = fixture.control.Close()
		}
		_ = listener.Close()
		if err := os.Remove(directory); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Errorf("remove disposable ACP control directory: %v", err)
		}
	})
	options := LaunchOptions{
		Executable: os.Args[0], Args: []string{"-test.run=^TestControlledACPIdleHelperProcess$"}, Directory: workspace,
		Environment: append(os.Environ(), "TEAMUP_ACP_IDLE_HELPER=1", "TEAMUP_ACP_IDLE_CONTROL="+listener.Addr().String()),
		// Leave race-instrumented binaries time to finish exit reporting rather
		// than SIGTERM an already-exiting fixture during cleanup.
		CloseGrace: 2 * time.Second,
	}
	if len(overrides) > 0 {
		options.CancellationGrace = overrides[0].CancellationGrace
		if overrides[0].CloseGrace > 0 {
			options.CloseGrace = overrides[0].CloseGrace
		}
	}
	fixture.controller, err = Launch(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	_ = listener.SetDeadline(time.Now().Add(5 * time.Second))
	fixture.control, err = listener.AcceptUnix()
	if err != nil {
		t.Fatalf("accept disposable ACP control: %v", err)
	}
	fixture.writer, fixture.reader = json.NewEncoder(fixture.control), json.NewDecoder(fixture.control)
	ready := fixture.readState(t, "ready")
	if ready.PID != fixture.controller.ProcessID() || ready.Working {
		t.Fatalf("unexpected fixture startup: %+v", ready)
	}
	if _, err := fixture.controller.Initialize(testContext(t)); err != nil {
		t.Fatal(err)
	}
	return fixture
}

func (fixture *controlledACPFixture) readState(t *testing.T, event string) controlledACPState {
	t.Helper()
	_ = fixture.control.SetDeadline(time.Now().Add(5 * time.Second))
	var state controlledACPState
	if err := fixture.reader.Decode(&state); err != nil || state.Event != event {
		t.Fatalf("fixture event: want %q, got %+v, error %v", event, state, err)
	}
	return state
}

func (fixture *controlledACPFixture) command(t *testing.T, command string) controlledACPState {
	t.Helper()
	_ = fixture.control.SetDeadline(time.Now().Add(5 * time.Second))
	if err := fixture.writer.Encode(map[string]string{"command": command}); err != nil {
		t.Fatal(err)
	}
	return fixture.readState(t, command)
}

func (fixture *controlledACPFixture) startPrompt(t *testing.T, ctx context.Context) (<-chan promptObservation, controlledACPState) {
	t.Helper()
	completed := make(chan promptObservation, 1)
	go func() {
		result, err := fixture.controller.Prompt(ctx, fixtureSessionID, "one controlled model-free task")
		completed <- promptObservation{result: result, err: err}
	}()
	state := fixture.readState(t, "prompt_received")
	if !state.Working || state.RequestID <= 0 || state.Prompts != 1 || fixture.controller.Idle() {
		t.Fatalf("prompt was not both written and actively simulated: %+v", state)
	}
	fixture.assertPending(t, state.RequestID, true)
	// The active prompt leaves the idle channel open. An already-cancelled
	// context therefore makes cancellation WaitIdle's only ready branch.
	blocked, cancel := context.WithCancel(context.Background())
	cancel()
	if err := fixture.controller.WaitIdle(blocked); !errors.Is(err, context.Canceled) {
		t.Fatalf("WaitIdle did not retain the active prompt boundary: %v", err)
	}
	return completed, state
}

func (fixture *controlledACPFixture) assertPending(t *testing.T, requestID int64, expected bool) {
	t.Helper()
	fixture.controller.mu.Lock()
	_, pending := fixture.controller.pending[requestID]
	fixture.controller.mu.Unlock()
	if pending != expected {
		t.Fatalf("pending[%d] = %v, want %v", requestID, pending, expected)
	}
}

func (fixture *controlledACPFixture) assertAliveAndIdle(t *testing.T) {
	t.Helper()
	select {
	case <-fixture.controller.Done():
		t.Fatal("controller process stopped unexpectedly")
	default:
	}
	if _, err := nativeprocess.LocalObserver().Capture(fixture.controller.ProcessID()); err != nil {
		t.Fatalf("controller process is not alive: %v", err)
	}
	if !fixture.controller.Idle() {
		t.Fatal("caller returned but Controller.Idle remained false")
	}
	if err := fixture.controller.WaitIdle(testContext(t)); err != nil {
		t.Fatalf("caller returned but WaitIdle did not succeed: %v", err)
	}
}

func awaitPromptObservation(t *testing.T, completed <-chan promptObservation) promptObservation {
	t.Helper()
	select {
	case observation := <-completed:
		return observation
	case <-time.After(5 * time.Second):
		t.Fatal("Prompt did not return at the established response/cancellation boundary")
		return promptObservation{}
	}
}

func TestControllerPromptNormalCompletionHasNativeIdleEvidence(t *testing.T) {
	fixture := newControlledACPFixture(t)
	completed, written := fixture.startPrompt(t, testContext(t))
	finished := fixture.command(t, "complete_valid")
	observation := awaitPromptObservation(t, completed)
	if finished.Working || finished.RequestID != written.RequestID || observation.err != nil || observation.result.StopReason != "end_turn" {
		t.Fatalf("normal completion: state=%+v result=%+v error=%v", finished, observation.result, observation.err)
	}
	fixture.assertPending(t, written.RequestID, false)
	fixture.assertAliveAndIdle(t)
	t.Log("prompt received/working -> correlated valid completion/task stopped -> successful Prompt -> Idle=true, WaitIdle=nil, process alive")
}

func TestControllerPromptCallerReturnDoesNotProveNativeIdle(t *testing.T) {
	for _, mode := range []string{"caller_cancel", "deadline_expiry"} {
		t.Run(mode, func(t *testing.T) {
			fixture := newControlledACPFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			cause := context.Canceled
			if mode == "deadline_expiry" {
				cancel()
				ctx, cancel = context.WithTimeout(context.Background(), time.Second)
				cause = context.DeadlineExceeded
			}
			defer cancel()
			completed, written := fixture.startPrompt(t, ctx)
			if err := ctx.Err(); err != nil {
				t.Fatalf("context expired before the written-prompt barrier: %v", err)
			}
			if mode == "caller_cancel" {
				cancel()
			}
			observation := awaitPromptObservation(t, completed)
			failure, ok := AsControllerError(observation.err)
			if !ok || failure.Kind != ErrorTimeout || !failure.OutcomeUnknown || failure.DefiniteNoEffect || !errors.Is(observation.err, cause) {
				t.Fatalf("written Prompt did not retain unknown outcome: %+v, %v", failure, observation.err)
			}
			fixture.assertPending(t, written.RequestID, true)
			if fixture.controller.Idle() {
				t.Fatal("caller departure falsely retired the native task")
			}
			stillWorking := fixture.command(t, "inspect")
			if !stillWorking.Working || stillWorking.RequestID != written.RequestID || stillWorking.Cancels != 0 || stillWorking.Prompts != 1 {
				t.Fatalf("native task was not still running after caller return: %+v", stillWorking)
			}
			t.Logf("%s after prompt-received -> unknown caller result -> correlation retained, Idle=false while task=true, no session/cancel", mode)
			finished := fixture.command(t, "complete_valid")
			if finished.Working || finished.RequestID != written.RequestID {
				t.Fatalf("delayed completion did not stop exact task: %+v", finished)
			}
			// A subsequent correlated RPC response is an ordered read-loop
			// barrier after the late prompt response on the same stdout stream.
			if _, err := fixture.controller.Initialize(testContext(t)); err != nil {
				t.Fatalf("transport failed after late response: %v", err)
			}
			if err := fixture.controller.WaitIdle(testContext(t)); err != nil {
				t.Fatal(err)
			}
			fixture.assertPending(t, written.RequestID, false)
			fixture.assertAliveAndIdle(t)
			if final := fixture.command(t, "inspect"); final.Working || final.Prompts != 1 {
				t.Fatalf("late response restarted work: %+v", final)
			}
			if !failure.OutcomeUnknown || observation.result != (PromptResult{}) {
				t.Fatal("late completion rewrote the previously returned unknown result")
			}
			t.Log("delayed exact completion -> next RPC proves old frame consumed -> task=false, old correlation still absent, original result still unknown, no replay")
		})
	}
}

func TestControllerPromptProcessExitHasDifferentEvidenceThanCallerReturn(t *testing.T) {
	fixture := newControlledACPFixture(t)
	completed, written := fixture.startPrompt(t, testContext(t))
	exiting := fixture.command(t, "exit_running")
	if !exiting.Working || exiting.RequestID != written.RequestID {
		t.Fatalf("process did not exit while exact simulated task was active: %+v", exiting)
	}
	observation := awaitPromptObservation(t, completed)
	failure, ok := AsControllerError(observation.err)
	if !ok || failure.Kind != ErrorTransport || !failure.OutcomeUnknown || failure.DefiniteNoEffect {
		t.Fatalf("process loss Prompt result = %+v, %v", failure, observation.err)
	}
	select {
	case <-fixture.controller.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("process Wait did not complete")
	}
	if fixture.controller.cmd.ProcessState == nil || !fixture.controller.cmd.ProcessState.Exited() {
		t.Fatal("Done did not establish actual child exit")
	}
	fixture.assertPending(t, written.RequestID, false)
	if fixture.controller.Idle() || fixture.controller.WaitIdle(testContext(t)) == nil {
		t.Fatal("stopped controller falsely claimed available idle")
	}
	t.Log("prompt received/working -> process exits without completion -> unknown Prompt, Idle=false/WaitIdle unavailable, Done closed and child Wait establishes termination")
}

func TestControllerPromptInvalidTerminalReplyStillHasStoppedTask(t *testing.T) {
	for _, reply := range []string{"complete_missing", "complete_invalid"} {
		t.Run(reply, func(t *testing.T) {
			fixture := newControlledACPFixture(t)
			completed, written := fixture.startPrompt(t, testContext(t))
			finished := fixture.command(t, reply)
			observation := awaitPromptObservation(t, completed)
			failure, ok := AsControllerError(observation.err)
			if !ok || failure.Kind != ErrorProtocol || !failure.OutcomeUnknown || failure.DefiniteNoEffect || finished.Working || finished.RequestID != written.RequestID {
				t.Fatalf("invalid correlated completion: state=%+v failure=%+v error=%v", finished, failure, observation.err)
			}
			fixture.assertPending(t, written.RequestID, false)
			fixture.assertAliveAndIdle(t)
			if actual := fixture.command(t, "inspect"); actual.Working || actual.Prompts != 1 {
				t.Fatalf("invalid reply task state = %+v", actual)
			}
			t.Log("task completed -> correlated reply missing/wrong-type stopReason -> protocol-unknown Prompt, Idle=true/WaitIdle=nil, task=false, process alive")
		})
	}
}

// The private socket is a model-free test observation/control plane. Its task
// flag changes only when this fixture receives a prompt or an explicit finish;
// process liveness and native task completion are intentionally independent.
func TestControlledACPIdleHelperProcess(t *testing.T) {
	if os.Getenv("TEAMUP_ACP_IDLE_HELPER") != "1" {
		return
	}
	control, err := net.Dial("unix", os.Getenv("TEAMUP_ACP_IDLE_CONTROL"))
	if err != nil {
		os.Exit(21)
	}
	privateWriter := json.NewEncoder(control)
	privateReader := json.NewDecoder(control)
	requests := make(chan envelope)
	commands := make(chan string)
	go func() {
		defer close(requests)
		scanner := bufio.NewScanner(os.Stdin)
		for scanner.Scan() {
			var request envelope
			if json.Unmarshal(scanner.Bytes(), &request) != nil {
				os.Exit(22)
			}
			requests <- request
		}
	}()
	go func() {
		defer close(commands)
		for {
			var command struct{ Command string }
			if privateReader.Decode(&command) != nil {
				return
			}
			commands <- command.Command
		}
	}()
	state := controlledACPState{PID: os.Getpid(), Event: "ready"}
	if privateWriter.Encode(state) != nil {
		os.Exit(23)
	}
	publicWriter := json.NewEncoder(os.Stdout)
	ignoreClose := false
	for {
		select {
		case request, open := <-requests:
			if !open {
				if ignoreClose {
					requests = nil
					continue
				}
				os.Exit(0)
			}
			if request.Method == "session/cancel" {
				state.Cancels++
				state.Event = "cancel_received"
				if privateWriter.Encode(state) != nil {
					os.Exit(31)
				}
				continue
			}
			var id int64
			if json.Unmarshal(request.ID, &id) != nil || id <= 0 {
				os.Exit(24)
			}
			switch request.Method {
			case "initialize":
				writeFixtureResult(publicWriter, id, map[string]any{
					"protocolVersion": 1, "agentInfo": map[string]string{"name": "copilot", "version": "1.0.105"},
				})
			case "session/prompt":
				if state.Working {
					os.Exit(25)
				}
				state.Working, state.RequestID, state.Event = true, id, "prompt_received"
				state.Prompts++
				if privateWriter.Encode(state) != nil {
					os.Exit(26)
				}
			default:
				os.Exit(27)
			}
		case command, open := <-commands:
			if !open {
				os.Exit(0)
			}
			state.Event = command
			switch command {
			case "inspect", "exit_running":
			case "ignore_close":
				ignoreClose = true
				signal.Ignore(syscall.SIGTERM)
			case "fault_live":
				_, _ = os.Stdout.WriteString("malformed ACP frame\n")
			case "complete_valid", "complete_missing", "complete_invalid", "complete_cancelled":
				if !state.Working || state.RequestID == 0 {
					os.Exit(28)
				}
				state.Working = false
				result := map[string]any{}
				if command == "complete_valid" {
					result["stopReason"] = "end_turn"
				} else if command == "complete_cancelled" {
					result["stopReason"] = "cancelled"
				} else if command == "complete_invalid" {
					result["stopReason"] = 17
				}
				writeFixtureResult(publicWriter, state.RequestID, result)
			default:
				os.Exit(29)
			}
			if privateWriter.Encode(state) != nil {
				os.Exit(30)
			}
			if command == "exit_running" {
				os.Exit(0)
			}
		}
	}
}
