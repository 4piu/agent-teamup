package pirpc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const fixtureSession = "00000000-0000-7000-8000-000000000004"

func TestProbeIsModelFreeAndExactVersion(t *testing.T) {
	observation, err := Probe(context.Background(), fixtureProbeOptions(t, ""))
	if err != nil {
		t.Fatal(err)
	}
	if observation.Version != PinnedVersion || observation.State.SessionID != fixtureSession || len(observation.ThinkingLevels) != 1 || observation.ThinkingLevels[0] != "off" {
		t.Fatalf("observation=%+v", observation)
	}
	if arguments := readArguments(t); !strings.Contains(arguments, "--no-session") || !strings.Contains(arguments, "--offline") {
		t.Fatalf("probe arguments=%q", arguments)
	}
}

func TestProbeRejectsStateDrift(t *testing.T) {
	for _, scenario := range []string{"invalid-session", "bad-level"} {
		t.Run(scenario, func(t *testing.T) {
			if _, err := Probe(context.Background(), fixtureProbeOptions(t, scenario)); err == nil {
				t.Fatal("drifted Pi fixture was accepted")
			}
		})
	}
}

func TestProbeAllowsNewPiVersion(t *testing.T) {
	observation, err := Probe(context.Background(), fixtureProbeOptions(t, "wrong-version"))
	if err != nil || observation.Version == PinnedVersion {
		t.Fatalf("observation=%+v err=%v", observation, err)
	}
}

func TestManagedLifecycleQueueSettingsAndEvents(t *testing.T) {
	controller, err := Launch(testContext(t), LaunchOptions{
		Executable: os.Args[0], ArgumentPrefix: []string{"-test.run=^TestPiRPCHelper$", "--"},
		Directory: filepath.Clean(t.TempDir()), Environment: append(os.Environ(), "TEAMUP_PI_RPC_HELPER=1", "TEAMUP_PI_RPC_ARGS="+filepath.Join(t.TempDir(), "args")),
		SessionID: fixtureSession, Provider: "fixture", Model: "cheap", Thinking: "off", CloseGrace: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer controller.Close(context.Background())
	state, err := controller.GetState(testContext(t))
	if err != nil || state.SessionID != fixtureSession || state.FollowUpMode != "one-at-a-time" {
		t.Fatalf("state=%+v err=%v", state, err)
	}
	if err = controller.FollowUp(testContext(t), "later"); err != nil {
		t.Fatal(err)
	}
	if err = controller.SteerQueued(testContext(t), "now"); err != nil {
		t.Fatal(err)
	}
	if err = controller.SetModel(testContext(t), "fixture", "new-cheap"); err != nil {
		t.Fatal(err)
	}
	if err = controller.SetThinking(testContext(t), "off"); err != nil {
		t.Fatal(err)
	}
	if err = controller.Abort(testContext(t)); err != nil {
		t.Fatal(err)
	}
	events := controller.EventsAfter(0)
	if len(events) != 2 || events[0].Type != "message_start" || events[1].Type != "message_start" {
		t.Fatalf("events=%+v", events)
	}
}

func TestPromptWaitsForExactSettlementAndIdle(t *testing.T) {
	controller, err := Launch(testContext(t), fixtureLaunchOptions(t, "prompt"))
	if err != nil {
		t.Fatal(err)
	}
	defer controller.Close(context.Background())
	settled, err := controller.PromptAndWaitSettled(testContext(t), "join the room")
	if err != nil {
		t.Fatal(err)
	}
	if settled.Type != "agent_settled" || settled.Sequence == 0 || controller.EventSequence() < settled.Sequence {
		t.Fatalf("settled=%+v cursor=%d", settled, controller.EventSequence())
	}
}

func TestWaitForEventDoesNotAcceptOlderTurn(t *testing.T) {
	controller, err := Launch(testContext(t), fixtureLaunchOptions(t, "prompt"))
	if err != nil {
		t.Fatal(err)
	}
	defer controller.Close(context.Background())
	if _, err = controller.PromptAndWaitSettled(testContext(t), "first"); err != nil {
		t.Fatal(err)
	}
	after := controller.EventSequence()
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	if _, err = controller.WaitForEventAfter(ctx, after, "agent_settled"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("wait error=%v", err)
	}
}

func TestEventChangeWakesAllWaiters(t *testing.T) {
	controller, err := Launch(testContext(t), fixtureLaunchOptions(t, "prompt"))
	if err != nil {
		t.Fatal(err)
	}
	defer controller.Close(context.Background())
	after := controller.EventSequence()
	type result struct {
		event Event
		err   error
	}
	turnEnd, settled := make(chan result, 1), make(chan result, 1)
	ctx := testContext(t)
	go func() {
		event, waitErr := controller.WaitForEventAfter(ctx, after, "turn_end")
		turnEnd <- result{event: event, err: waitErr}
	}()
	go func() {
		event, waitErr := controller.WaitForEventAfter(ctx, after, "agent_settled")
		settled <- result{event: event, err: waitErr}
	}()
	if err = controller.call(ctx, "prompt", map[string]string{"message": "broadcast"}, nil, true); err != nil {
		t.Fatal(err)
	}
	for name, channel := range map[string]<-chan result{"turn_end": turnEnd, "agent_settled": settled} {
		observed := <-channel
		if observed.err != nil || observed.event.Type != name {
			t.Fatalf("%s event=%+v err=%v", name, observed.event, observed.err)
		}
	}
}

func TestManagedLaunchRequiresExactExistingIdentity(t *testing.T) {
	options := fixtureLaunchOptions(t, "wrong-session")
	options.Existing = true
	if _, err := Launch(testContext(t), options); err == nil {
		t.Fatal("wrong native identity was accepted")
	}
}

func TestEffectLossIsOutcomeUnknown(t *testing.T) {
	controller, err := Launch(testContext(t), fixtureLaunchOptions(t, "lose-follow-up"))
	if err != nil {
		t.Fatal(err)
	}
	defer controller.Close(context.Background())
	err = controller.FollowUp(testContext(t), "maybe accepted")
	failure, ok := AsControllerError(err)
	if !ok || !failure.OutcomeUnknown || failure.DefiniteNoEffect {
		t.Fatalf("failure=%+v err=%v", failure, err)
	}
}

func fixtureProbeOptions(t *testing.T, scenario string) ProbeOptions {
	t.Helper()
	argumentFile := filepath.Join(t.TempDir(), "args")
	t.Setenv("TEAMUP_PI_LAST_ARGS", argumentFile)
	return ProbeOptions{
		Executable: os.Args[0], ArgumentPrefix: []string{"-test.run=^TestPiRPCHelper$", "--"}, Directory: filepath.Clean(t.TempDir()),
		Environment: append(os.Environ(), "TEAMUP_PI_RPC_HELPER=1", "TEAMUP_PI_RPC_SCENARIO="+scenario, "TEAMUP_PI_RPC_ARGS="+argumentFile), Timeout: 3 * time.Second,
	}
}

func fixtureLaunchOptions(t *testing.T, scenario string) LaunchOptions {
	t.Helper()
	return LaunchOptions{
		Executable: os.Args[0], ArgumentPrefix: []string{"-test.run=^TestPiRPCHelper$", "--"}, Directory: filepath.Clean(t.TempDir()),
		Environment: append(os.Environ(), "TEAMUP_PI_RPC_HELPER=1", "TEAMUP_PI_RPC_SCENARIO="+scenario), SessionID: fixtureSession, CloseGrace: time.Second,
	}
}

func testContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func readArguments(t *testing.T) string {
	t.Helper()
	value, err := os.ReadFile(os.Getenv("TEAMUP_PI_LAST_ARGS"))
	if err != nil {
		t.Fatal(err)
	}
	return string(value)
}

func TestPiRPCHelper(t *testing.T) {
	if os.Getenv("TEAMUP_PI_RPC_HELPER") != "1" {
		return
	}
	if os.Args[len(os.Args)-1] == "--version" {
		version := PinnedVersion
		if os.Getenv("TEAMUP_PI_RPC_SCENARIO") == "wrong-version" {
			version = "0.87.0"
		}
		_, _ = os.Stdout.WriteString(version + "\n")
		os.Exit(0)
	}
	if target := os.Getenv("TEAMUP_PI_RPC_ARGS"); target != "" {
		_ = os.WriteFile(target, []byte(strings.Join(os.Args[1:], " ")), 0o600)
	}
	scanner := bufio.NewScanner(os.Stdin)
	encoder := json.NewEncoder(os.Stdout)
	for scanner.Scan() {
		var request map[string]any
		if json.Unmarshal(scanner.Bytes(), &request) != nil {
			os.Exit(8)
		}
		command, _ := request["type"].(string)
		id, _ := request["id"].(string)
		if command == "follow_up" && os.Getenv("TEAMUP_PI_RPC_SCENARIO") == "lose-follow-up" {
			os.Exit(9)
		}
		data := any(map[string]any{})
		switch command {
		case "get_state":
			sessionID := fixtureSession
			if os.Getenv("TEAMUP_PI_RPC_SCENARIO") == "wrong-session" {
				sessionID = "00000000-0000-7000-8000-000000000099"
			} else if os.Getenv("TEAMUP_PI_RPC_SCENARIO") == "invalid-session" {
				sessionID = "not-a-session"
			}
			data = map[string]any{"sessionId": sessionID, "sessionFile": "/tmp/fixture.jsonl", "isStreaming": false, "thinkingLevel": "off", "steeringMode": "one-at-a-time", "followUpMode": "one-at-a-time", "model": map[string]string{"id": "fixture"}}
		case "get_available_thinking_levels":
			levels := []string{"off"}
			if os.Getenv("TEAMUP_PI_RPC_SCENARIO") == "bad-level" {
				levels = []string{""}
			}
			data = map[string]any{"levels": levels}
		case "prompt":
			_ = encoder.Encode(map[string]any{"type": "agent_start"})
			_ = encoder.Encode(map[string]any{"type": "turn_start"})
			_ = encoder.Encode(map[string]any{"type": "turn_end"})
			_ = encoder.Encode(map[string]any{"type": "agent_end"})
			_ = encoder.Encode(map[string]any{"type": "agent_settled"})
		case "follow_up", "steer":
			_ = encoder.Encode(map[string]any{"type": "message_start", "role": "user", "content": request["message"]})
		case "set_model", "set_thinking_level", "abort":
		default:
			os.Exit(7)
		}
		_ = encoder.Encode(map[string]any{"type": "response", "id": id, "command": command, "success": true, "data": data})
	}
	os.Exit(0)
}
