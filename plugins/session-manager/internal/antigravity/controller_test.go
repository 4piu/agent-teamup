package antigravity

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

const fixtureConversation = "00000000-0000-4000-8000-000000000001"

func TestControllerKeepsOneConversationAcrossSequentialPrompts(t *testing.T) {
	controller := launchControllerFixture(t, "happy", "")
	defer controller.Close(context.Background())
	init := controller.Initialization()
	if init.ConversationID != fixtureConversation || init.Directory == "" || init.PermissionMode != "always-proceed" || init.Model != "fixture-model" || len(init.Tools) != 1 {
		t.Fatalf("initialization=%+v", init)
	}
	first, err := controller.Prompt(testControllerContext(t), "first")
	if err != nil || first.Status != "SUCCESS" || first.Response != "reply 1" || first.NumTurns != 1 {
		t.Fatalf("first=%+v err=%v", first, err)
	}
	second, err := controller.Prompt(testControllerContext(t), "second")
	if err != nil || second.ConversationID != fixtureConversation || second.Response != "reply 2" || second.NumTurns != 2 {
		t.Fatalf("second=%+v err=%v", second, err)
	}
	if !controller.Idle() {
		t.Fatal("controller did not become idle")
	}
}

func TestControllerExactResumeIdentity(t *testing.T) {
	controller := launchControllerFixture(t, "happy", fixtureConversation)
	if controller.ConversationID() != fixtureConversation {
		t.Fatalf("conversation=%q", controller.ConversationID())
	}
	if err := controller.Close(testControllerContext(t)); err != nil {
		t.Fatal(err)
	}
	_, err := Launch(testControllerContext(t), fixtureOptions(t, "wrong-id", fixtureConversation))
	native, ok := AsControllerError(err)
	if !ok || !native.DefiniteNoEffect || native.OutcomeUnknown {
		t.Fatalf("identity mismatch classification=%+v err=%v", native, err)
	}
}

func TestControllerRejectsInitAndResultDrift(t *testing.T) {
	for _, scenario := range []string{"wrong-cwd", "malformed"} {
		t.Run(scenario, func(t *testing.T) {
			_, err := Launch(testControllerContext(t), fixtureOptions(t, scenario, ""))
			native, ok := AsControllerError(err)
			if !ok || !native.DefiniteNoEffect {
				t.Fatalf("classification=%+v err=%v", native, err)
			}
		})
	}
	controller := launchControllerFixture(t, "bad-counter", "")
	defer controller.Close(context.Background())
	if _, err := controller.Prompt(testControllerContext(t), "first"); err != nil {
		t.Fatal(err)
	}
	_, err := controller.Prompt(testControllerContext(t), "second")
	native, ok := AsControllerError(err)
	if !ok || !native.OutcomeUnknown {
		t.Fatalf("counter drift classification=%+v err=%v", native, err)
	}
}

func TestControllerPostWriteLossAndCancellationAreUnknown(t *testing.T) {
	controller := launchControllerFixture(t, "exit-after-input", "")
	_, err := controller.Prompt(testControllerContext(t), "accepted then lost")
	native, ok := AsControllerError(err)
	if !ok || !native.OutcomeUnknown || native.DefiniteNoEffect {
		t.Fatalf("loss classification=%+v err=%v", native, err)
	}
	_ = controller.Close(context.Background())

	controller = launchControllerFixture(t, "slow", "")
	defer controller.Close(context.Background())
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err = controller.Prompt(ctx, "slow prompt")
	native, ok = AsControllerError(err)
	if !ok || !native.OutcomeUnknown {
		t.Fatalf("timeout classification=%+v err=%v", native, err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for !controller.Idle() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !controller.Idle() {
		t.Fatal("cancelled caller did not leave the native turn draining")
	}
}

func TestControllerBusyPromptFailsBeforeEffect(t *testing.T) {
	controller := launchControllerFixture(t, "slow", "")
	defer controller.Close(context.Background())
	firstDone := make(chan error, 1)
	go func() {
		_, err := controller.Prompt(context.Background(), "first")
		firstDone <- err
	}()
	deadline := time.Now().Add(time.Second)
	for controller.Idle() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	_, err := controller.Prompt(ctx, "second")
	native, ok := AsControllerError(err)
	if !ok || !native.DefiniteNoEffect || native.OutcomeUnknown {
		t.Fatalf("busy classification=%+v err=%v", native, err)
	}
	if err := <-firstDone; err != nil {
		t.Fatal(err)
	}
}

func TestManagedArgumentsRejectConflictingControlFlags(t *testing.T) {
	for _, argument := range []string{"-p", "--prompt=x", "--continue", "--conversation=x", "--input-format=stream-json", "--output-format"} {
		if _, err := managedArguments([]string{argument}, ""); err == nil {
			t.Fatalf("accepted conflicting argument %q", argument)
		}
	}
	arguments, err := managedArguments([]string{"--model", "cheap", "--effort", "low"}, fixtureConversation)
	if err != nil || !strings.Contains(strings.Join(arguments, " "), "--conversation "+fixtureConversation) {
		t.Fatalf("arguments=%v err=%v", arguments, err)
	}
}

func launchControllerFixture(t *testing.T, scenario, expectedID string) *Controller {
	t.Helper()
	controller, err := Launch(testControllerContext(t), fixtureOptions(t, scenario, expectedID))
	if err != nil {
		t.Fatal(err)
	}
	return controller
}

func fixtureOptions(t *testing.T, scenario, expectedID string) LaunchOptions {
	t.Helper()
	directory := filepath.Clean(t.TempDir())
	return LaunchOptions{
		Executable: os.Args[0], Args: []string{"-test.run=^TestAntigravityControllerHelper$", "--"},
		Directory: directory, ExpectedConversationID: expectedID, CloseGrace: 5 * time.Second,
		Environment: append(os.Environ(), "TEAMUP_ANTIGRAVITY_CONTROLLER_HELPER=1", "TEAMUP_ANTIGRAVITY_CONTROLLER_SCENARIO="+scenario),
	}
}

func testControllerContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestAntigravityControllerHelper(t *testing.T) {
	if os.Getenv("TEAMUP_ANTIGRAVITY_CONTROLLER_HELPER") != "1" {
		return
	}
	scenario := os.Getenv("TEAMUP_ANTIGRAVITY_CONTROLLER_SCENARIO")
	directory, _ := os.Getwd()
	conversation := fixtureConversation
	if scenario == "wrong-id" {
		conversation = "00000000-0000-4000-8000-000000000002"
	}
	if scenario == "wrong-cwd" {
		directory += "-wrong"
	}
	if scenario == "malformed" {
		_, _ = os.Stdout.WriteString("not-json\n")
		os.Exit(0)
	}
	emitFixture(map[string]any{
		"event": "init", "conversation_id": conversation,
		"init": map[string]any{"cwd": directory, "tools": []string{"teamup"}, "permission_mode": "always-proceed", "model": "fixture-model"},
	})
	scanner := bufio.NewScanner(os.Stdin)
	turn := 0
	for scanner.Scan() {
		turn++
		var input struct {
			Event string `json:"event"`
		}
		if json.Unmarshal(scanner.Bytes(), &input) != nil || input.Event != "user" {
			os.Exit(2)
		}
		if scenario == "exit-after-input" {
			os.Exit(9)
		}
		if scenario == "slow" {
			time.Sleep(100 * time.Millisecond)
		}
		emitFixture(map[string]any{"event": "step_update", "step_update": map[string]any{"conversation_id": conversation, "state": "DONE", "step_type": "user_input"}})
		resultTurns := turn
		if scenario == "bad-counter" && turn == 2 {
			resultTurns = 3
		}
		emitFixture(map[string]any{"event": "result", "result": map[string]any{
			"conversation_id": conversation, "status": "SUCCESS", "response": "reply " + string(rune('0'+turn)), "num_turns": resultTurns,
		}})
	}
	os.Exit(0)
}

func emitFixture(value any) {
	encoded, _ := json.Marshal(value)
	_, _ = os.Stdout.Write(append(encoded, '\n'))
}
