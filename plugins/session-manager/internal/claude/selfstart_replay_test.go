package claude

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// replayEnvironment names the recorded stream the test binary replays when it
// runs as a stand-in Claude process.
const replayEnvironment = "TEAMUP_TEST_CLAUDE_REPLAY"

// TestClaudeStreamReplayHelper is not a test: started by a replay test as the
// controller's native process, it plays a recorded Claude Code stream. A
// ">>> <uuid>" line waits for the controller's next stdin frame and checks
// its UUID; every other line is written to stdout. Afterwards it holds the
// stream open until stdin closes, as Claude does.
func TestClaudeStreamReplayHelper(t *testing.T) {
	path := os.Getenv(replayEnvironment)
	if path == "" {
		t.Skip("replay helper process only")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		os.Exit(3)
	}
	input := bufio.NewReader(os.Stdin)
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		if want, ok := strings.CutPrefix(line, ">>> "); ok {
			frame, err := input.ReadString('\n')
			var submitted struct {
				UUID string `json:"uuid"`
			}
			if err != nil || json.Unmarshal([]byte(frame), &submitted) != nil || submitted.UUID != want {
				os.Exit(4)
			}
			continue
		}
		if _, err := os.Stdout.WriteString(line + "\n"); err != nil {
			os.Exit(5)
		}
	}
	for {
		if _, err := input.ReadString('\n'); err != nil {
			os.Exit(0)
		}
	}
}

// Claude Code 2.1.288 recordings of cron and ScheduleWakeup self-starts, with
// the wake either after the native turn ended or while it ran. Each replay
// keeps the stream healthy, settles every submitted message with its own
// result, and ends idle.
func TestRecordedSelfStartsKeepTheControllerUsable(t *testing.T) {
	for _, test := range []struct {
		fixture string
		// wakeDuring: the recording paused with the native command open
		// when the second message was sent.
		wakeDuring bool
	}{
		{"selfstart-cron-quiet", false},
		{"selfstart-cron-wake", true},
		{"selfstart-schedulewakeup-quiet", false},
		{"selfstart-schedulewakeup-wake", true},
	} {
		t.Run(test.fixture, func(t *testing.T) {
			fixture, err := filepath.Abs(filepath.Join("testdata", test.fixture+".jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			controller, err := Launch(testContext(t), LaunchOptions{
				Executable: os.Args[0], Args: []string{"-test.run=^TestClaudeStreamReplayHelper$"},
				Directory: privateDir(t), Environment: []string{replayEnvironment + "=" + fixture},
				CloseGrace: 500 * time.Millisecond,
			})
			if err != nil {
				t.Fatal(err)
			}
			defer controller.Close(context.Background())
			submitAndWait(t, controller, "11111111-1111-4111-8111-111111111111", "scheduled")
			if test.wakeDuring {
				// The replay holds here with Claude's own command open.
				waitActivity(t, controller, ActivityBusy)
			}
			submitAndWait(t, controller, "22222222-2222-4222-8222-222222222222", "ok")
			waitActivity(t, controller, ActivityIdle)
			select {
			case <-controller.Done():
				t.Fatalf("the stream ended: %s", controller.Stderr())
			default:
			}
		})
	}
}

// A lifecycle for a command UUID Teamup never submitted is accepted only as
// a command Claude opened with started; it never touches a delivery.
func TestNativeCommandLifecycleBoundaries(t *testing.T) {
	const (
		pending = "11111111-1111-4111-8111-111111111111"
		native  = "33333333-3333-4333-8333-333333333333"
	)
	newController := func(t *testing.T) *Controller {
		t.Helper()
		controller := &Controller{deliveries: map[string]*delivery{pending: {}}, capabilities: map[string]bool{}, notify: make(chan struct{}), done: make(chan struct{})}
		for _, event := range []streamEnvelope{
			{Type: "system", Subtype: "init", SessionID: defaultFixtureSession},
			{Type: "command_lifecycle", State: "queued", CommandUUID: pending, SessionID: defaultFixtureSession},
		} {
			if err := controller.accept(event); err != nil {
				t.Fatal(err)
			}
		}
		return controller
	}
	lifecycle := func(state string) streamEnvelope {
		return streamEnvelope{Type: "command_lifecycle", State: state, CommandUUID: native, SessionID: defaultFixtureSession}
	}

	t.Run("started then completed", func(t *testing.T) {
		controller := newController(t)
		if err := controller.accept(lifecycle("started")); err != nil {
			t.Fatal(err)
		}
		if controller.idleLocked() {
			t.Fatal("an open native command reported idle")
		}
		for _, state := range []string{"completed", "failed", "cancelled", "interrupted"} {
			if state != "completed" {
				if err := controller.accept(lifecycle("started")); err != nil {
					t.Fatal(err)
				}
			}
			if err := controller.accept(lifecycle(state)); err != nil {
				t.Fatalf("%s: %v", state, err)
			}
		}
		if len(controller.nativeCommands) != 0 {
			t.Fatalf("native commands left open: %v", controller.nativeCommands)
		}
		if d := controller.deliveries[pending]; d.state != "queued" || d.result != nil {
			t.Fatalf("a native command changed a delivery: %+v", d)
		}
	})
	for name, events := range map[string][]streamEnvelope{
		"queued for an unknown UUID":      {lifecycle("queued")},
		"completed without started":       {lifecycle("completed")},
		"started twice":                   {lifecycle("started"), lifecycle("started")},
		"queued after started":            {lifecycle("started"), lifecycle("queued")},
		"unknown state for a native UUID": {lifecycle("started"), lifecycle("paused")},
	} {
		t.Run(name, func(t *testing.T) {
			controller := newController(t)
			var err error
			for _, event := range events {
				if err = controller.accept(event); err != nil {
					break
				}
			}
			if err == nil {
				t.Fatalf("%s was accepted", name)
			}
		})
	}
	t.Run("foreign session", func(t *testing.T) {
		event := lifecycle("started")
		event.SessionID = "00000000-0000-4000-8000-000000000099"
		if err := newController(t).accept(event); err == nil {
			t.Fatal("a native command from another session was accepted")
		}
	})
}
