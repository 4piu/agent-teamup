package claude

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// Claude Code starts a turn of its own when a background task finishes. Its
// result has no user_message_uuid. The controller shows it as activity and
// keeps accepting input after it, once or twice in a row.
func TestNativeTurnsKeepTheControllerUsable(t *testing.T) {
	for _, scenario := range []string{"self-started-turn", "self-started-twice"} {
		t.Run(scenario, func(t *testing.T) {
			controller := launchFixture(t, scenario, defaultFixtureSession)
			defer controller.Close(context.Background())
			submitAndWait(t, controller, "11111111-1111-4111-8111-111111111111", "fixture result")
			waitActivity(t, controller, ActivityIdle)
			submitAndWait(t, controller, "22222222-2222-4222-8222-222222222222", "fixture result")
			waitActivity(t, controller, ActivityIdle)
		})
	}
}

// Input submitted while a native turn runs is queued. Claude either runs it
// after the native result or takes it into the running turn, which then ends
// with its result. Either way it keeps its own correlated result, and the
// native turn shows as busy until it ends.
func TestInputDuringANativeTurnKeepsItsCorrelatedResult(t *testing.T) {
	for scenario, want := range map[string]string{
		"self-started-pending": "queued result",
		"self-started-absorbs": "absorbed result",
	} {
		t.Run(scenario, func(t *testing.T) {
			controller := launchFixture(t, scenario, defaultFixtureSession)
			defer controller.Close(context.Background())
			submitAndWait(t, controller, "11111111-1111-4111-8111-111111111111", "fixture result")
			waitActivity(t, controller, ActivityBusy)
			if controller.Idle() {
				t.Fatal("a running native turn reported idle")
			}
			submitAndWait(t, controller, "22222222-2222-4222-8222-222222222222", want)
			waitActivity(t, controller, ActivityIdle)
		})
	}
}

// Only an absent user_message_uuid makes a native turn. It never settles an
// identified delivery, and a present but malformed UUID or another session
// still fails the stream.
func TestNativeTurnResultBoundaries(t *testing.T) {
	const pending = "11111111-1111-4111-8111-111111111111"
	newController := func(t *testing.T) *Controller {
		controller := &Controller{deliveries: map[string]*delivery{}, capabilities: map[string]bool{}, notify: make(chan struct{}), done: make(chan struct{})}
		for _, event := range []streamEnvelope{
			{Type: "system", Subtype: "init", SessionID: defaultFixtureSession},
			{Type: "command_lifecycle", State: "queued", CommandUUID: pending, SessionID: defaultFixtureSession},
		} {
			if event.Type == "command_lifecycle" {
				controller.deliveries[pending] = &delivery{}
			}
			if err := controller.accept(event); err != nil {
				t.Fatal(err)
			}
		}
		return controller
	}
	native := streamEnvelope{Type: "result", Subtype: "success", TerminalReason: "completed", SessionID: defaultFixtureSession}

	t.Run("absent settles nothing", func(t *testing.T) {
		controller := newController(t)
		if err := controller.accept(native); err != nil {
			t.Fatal(err)
		}
		if d := controller.deliveries[pending]; d.result != nil || d.state != "queued" {
			t.Fatalf("native result settled an identified delivery: %+v", d)
		}
	})
	for name, value := range map[string]string{"empty": "", "malformed": "not-a-uuid", "unknown": "33333333-3333-4333-8333-333333333333"} {
		t.Run(name, func(t *testing.T) {
			event := native
			event.UserMessageUUID = messageID(value)
			if err := newController(t).accept(event); err == nil {
				t.Fatalf("result with %s user_message_uuid was accepted", name)
			}
		})
	}
	t.Run("foreign session", func(t *testing.T) {
		event := native
		event.SessionID = "00000000-0000-4000-8000-000000000099"
		if err := newController(t).accept(event); err == nil {
			t.Fatal("native result from another session was accepted")
		}
	})
	t.Run("incomplete", func(t *testing.T) {
		event := native
		event.TerminalReason = ""
		if err := newController(t).accept(event); err == nil {
			t.Fatal("native result without terminal reason was accepted")
		}
	})
}

// The rule is enforced on the wire: only a result whose user_message_uuid
// key is absent ends a native turn. Claude Code 2.1.x omits the key for its
// own turns; an explicit null, empty or non-string value fails the stream.
func TestNativeTurnNeedsAnAbsentKeyOnTheWire(t *testing.T) {
	const session = `"session_id":"` + defaultFixtureSession + `"`
	initLine := `{"type":"system","subtype":"init",` + session + "}\n"
	for name, test := range map[string]struct {
		field string
		fails bool
	}{
		"absent":     {field: "", fails: false},
		"null":       {field: `,"user_message_uuid":null`, fails: true},
		"empty":      {field: `,"user_message_uuid":""`, fails: true},
		"non-string": {field: `,"user_message_uuid":7`, fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			controller := &Controller{deliveries: map[string]*delivery{}, capabilities: map[string]bool{}, notify: make(chan struct{}), done: make(chan struct{})}
			stream := initLine + initLine + `{"type":"result","subtype":"success","terminal_reason":"completed",` + session + test.field + "}\n"
			controller.readLoop(strings.NewReader(stream))
			controller.mu.Lock()
			terminal, native := controller.terminalErr, controller.nativeTurn
			controller.mu.Unlock()
			var protocol *ControllerError
			failed := errors.As(terminal, &protocol)
			if failed != test.fails || (!failed && !errors.Is(terminal, io.EOF)) {
				t.Fatalf("stream ended with %v, want failure=%t", terminal, test.fails)
			}
			if !test.fails && native {
				t.Fatal("an absent-key result did not end the native turn")
			}
		})
	}
}

// An init that arrives before a queued delivery's own started frame looks
// like a native turn for a moment. The delivery keeps the controller busy
// throughout, and its correlated result clears the native flag.
func TestInitBeforeStartedIsHarmless(t *testing.T) {
	const queued = "11111111-1111-4111-8111-111111111111"
	controller := &Controller{deliveries: map[string]*delivery{queued: {}}, capabilities: map[string]bool{}, notify: make(chan struct{}), done: make(chan struct{})}
	for _, step := range []struct {
		event streamEnvelope
		want  string
	}{
		{streamEnvelope{Type: "system", Subtype: "init", SessionID: defaultFixtureSession}, ActivityBusy},
		{streamEnvelope{Type: "command_lifecycle", State: "queued", CommandUUID: queued, SessionID: defaultFixtureSession}, ActivityBusy},
		{streamEnvelope{Type: "system", Subtype: "init", SessionID: defaultFixtureSession}, ActivityBusy},
		{streamEnvelope{Type: "command_lifecycle", State: "started", CommandUUID: queued, SessionID: defaultFixtureSession}, ActivityBusy},
		{streamEnvelope{Type: "result", Subtype: "success", TerminalReason: "completed", UserMessageUUID: messageID(queued), SessionID: defaultFixtureSession}, ActivityBusy},
		{streamEnvelope{Type: "command_lifecycle", State: "completed", CommandUUID: queued, SessionID: defaultFixtureSession}, ActivityIdle},
	} {
		if err := controller.accept(step.event); err != nil {
			t.Fatal(err)
		}
		if got := controller.Activity(); got != step.want {
			t.Fatalf("after %s/%s%s activity = %q, want %q", step.event.Type, step.event.Subtype, step.event.State, got, step.want)
		}
	}
	if controller.nativeTurn {
		t.Fatal("a correlated result left the native turn flag set")
	}
}

// A stream violation ends the native process and its process group, even
// when the process ignores SIGTERM. Done closes only after the exit, and a
// caller waiting at the time keeps the original failure as an unknown outcome.
func TestStreamFailureEndsTheNativeProcess(t *testing.T) {
	for _, scenario := range []string{"malformed-alive", "malformed-alive-ignore-term"} {
		t.Run(scenario, func(t *testing.T) {
			controller := launchFixture(t, scenario, "")
			pid := controller.ProcessID()
			_, err := controller.Submit(testContext(t), "11111111-1111-4111-8111-111111111111", "Do the work.")
			var native *ControllerError
			if !errors.As(err, &native) || !native.OutcomeUnknown {
				t.Fatalf("pending submit error = %v", err)
			}
			var cause *ControllerError
			if !errors.As(native.Cause, &cause) || cause.Kind != ErrorProtocol || cause.Message != "malformed stream event" {
				t.Fatalf("pending submit lost the original failure: %v", err)
			}
			expectExited(t, controller, pid)
		})
	}
}

// A stream that simply ends is not a violation: a normal Close leaves a
// background process in the group running, as before.
func TestCleanCloseLeavesTheGroupAlone(t *testing.T) {
	directory := privateDir(t)
	pidfile := filepath.Join(directory, "background.pid")
	controller, err := Launch(testContext(t), LaunchOptions{
		Executable: "/bin/sh", Args: []string{"-c", `sleep 30 >/dev/null 2>&1 </dev/null & echo $! >"$0"; cat >/dev/null`, pidfile},
		Directory: directory, CloseGrace: 500 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	var background int
	deadline := time.Now().Add(3 * time.Second)
	for {
		data, _ := os.ReadFile(pidfile)
		if background, err = strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("background process did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Cleanup(func() { _ = syscall.Kill(background, syscall.SIGKILL) })
	if err := controller.Close(testContext(t)); err != nil {
		t.Fatal(err)
	}
	<-controller.Done()
	// Give a stray termination its whole grace period to show itself.
	time.Sleep(time.Second)
	if err := syscall.Kill(background, 0); err != nil {
		t.Fatalf("a clean close ended the background process: %v", err)
	}
}

// Close and the failure's own termination may run together; both finish and
// the process is gone once.
func TestCloseRacingStreamFailure(t *testing.T) {
	controller := launchFixture(t, "malformed-alive", "")
	pid := controller.ProcessID()
	var wait sync.WaitGroup
	wait.Add(2)
	go func() {
		defer wait.Done()
		_, _ = controller.Submit(testContext(t), "11111111-1111-4111-8111-111111111111", "Do the work.")
	}()
	go func() {
		defer wait.Done()
		_ = controller.Close(testContext(t))
	}()
	wait.Wait()
	expectExited(t, controller, pid)
}

func submitAndWait(t *testing.T, controller *Controller, messageID, want string) {
	t.Helper()
	receipt, err := controller.Submit(testContext(t), messageID, "Do the work.")
	if err != nil || receipt.MessageID != messageID || receipt.State != "queued" {
		t.Fatalf("submit %s = %+v, %v", messageID, receipt, err)
	}
	result, err := controller.WaitResult(testContext(t), messageID)
	if err != nil || result.MessageID != messageID || result.Text != want || result.LifecycleState != "completed" {
		t.Fatalf("result %s = %+v, %v", messageID, result, err)
	}
}

func waitActivity(t *testing.T, controller *Controller, want string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for controller.Activity() != want {
		if time.Now().After(deadline) {
			t.Fatalf("activity = %q, want %q", controller.Activity(), want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// expectExited waits for Done and then checks the whole process group is
// gone: the launch puts the native process and its children in one group.
func expectExited(t *testing.T, controller *Controller, pid int) {
	t.Helper()
	select {
	case <-controller.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("failed stream left the native process running")
	}
	deadline := time.Now().Add(2 * time.Second)
	for syscall.Kill(-pid, 0) == nil {
		if time.Now().After(deadline) {
			out, _ := exec.Command("sh", "-c", "ps -eo pid,ppid,pgid,stat,cmd | awk -v g="+strconv.Itoa(pid)+" 'NR==1 || $3==g'").CombinedOutput()
			t.Fatalf("native process group survived the failed stream:\n%s", out)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := controller.Activity(); got != ActivityUnknown {
		t.Fatalf("exited controller activity = %q", got)
	}
}
