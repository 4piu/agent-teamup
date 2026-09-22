//go:build linux

package codex

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// TestLiveCodexActiveControls is an opt-in account-backed gate for the pinned
// App Server. It uses an ephemeral Luna/low thread and leaves no resumable
// native conversation behind.
func TestLiveCodexActiveControls(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_CODEX_ACTIVE_CONTROLS_LIVE") != "1" {
		t.Skip("set TEAMUP_RUN_CODEX_ACTIVE_CONTROLS_LIVE=1 to run the account-backed Codex control gate")
	}
	binaryName := os.Getenv("TEAMUP_CODEX_ACTIVE_CONTROLS_BINARY")
	if binaryName == "" {
		binaryName = "codex"
	}
	expectedVersion := os.Getenv("TEAMUP_CODEX_ACTIVE_CONTROLS_VERSION")
	if expectedVersion == "" {
		expectedVersion = PinnedVersion
	}
	binary, err := exec.LookPath(binaryName)
	if err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	gateCtx, cancelGate := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancelGate()
	controller, err := Launch(gateCtx, LaunchOptions{
		Executable: binary, Args: []string{"app-server"}, Directory: workspace, Environment: os.Environ(), ExpectedVersion: expectedVersion, CloseGrace: 3 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer controller.Close(context.Background())

	const model = "gpt-5.6-luna"
	models, err := controller.ListModels(gateCtx)
	if err != nil {
		t.Fatal(err)
	}
	available := false
	for _, option := range models {
		if option.Model == model {
			for _, effort := range option.ReasoningEfforts {
				available = available || effort == "low"
			}
		}
	}
	if !available {
		t.Fatalf("the live account does not expose %s with low effort", model)
	}
	thread, err := controller.Start(gateCtx, StartOptions{
		CWD: workspace, Model: model, ReasoningEffort: "low", Sandbox: "danger-full-access", Ephemeral: true,
		BaseInstructions: "Follow the user's test instructions literally and keep responses brief.",
	})
	if err != nil {
		t.Fatal(err)
	}

	baseMarker := "TEAMUP_CODEX_BASE_" + time.Now().UTC().Format("150405.000000000")
	steerMarker := "TEAMUP_CODEX_STEER_" + time.Now().UTC().Format("150405.000000000")
	first, err := controller.StartOnboarding(gateCtx, thread.Thread.ID, "teamup-live-base-"+baseMarker,
		"Run the shell command `sleep 4`, then reply with "+baseMarker+". Do not skip the shell command.")
	if err != nil {
		t.Fatal(err)
	}
	wrongTurn := "00000000-0000-7001-8000-000000000001"
	_, wrongSteerErr := controller.Steer(gateCtx, thread.Thread.ID, wrongTurn, "teamup-live-wrong-steer", "must not be delivered")
	wrongSteer, ok := AsControllerError(wrongSteerErr)
	if !ok || !wrongSteer.DefiniteNoEffect || wrongSteer.OutcomeUnknown {
		t.Fatalf("wrong-turn steer was not a definite no-effect rejection: %+v err=%v", wrongSteer, wrongSteerErr)
	}
	steered, err := controller.Steer(gateCtx, thread.Thread.ID, first.ID, "teamup-live-steer-"+steerMarker,
		"Also include "+steerMarker+" in that same final reply.")
	if err != nil || steered.TurnID != first.ID {
		t.Fatalf("live steer=%+v err=%v", steered, err)
	}
	terminal, err := controller.WaitTurnTerminal(gateCtx, thread.Thread.ID, first.ID)
	if err != nil || terminal.Status != "completed" {
		t.Fatalf("steered turn terminal=%+v err=%v", terminal, err)
	}
	controller.mu.Lock()
	streamed := make([]string, 0, len(controller.notificationHistory))
	for _, event := range controller.notificationHistory {
		streamed = append(streamed, string(event.Params))
	}
	controller.mu.Unlock()
	if !strings.Contains(strings.Join(streamed, "\n"), "teamup-live-steer-"+steerMarker) {
		t.Fatal("streamed steer correlation missing")
	}

	second, err := controller.StartOnboarding(gateCtx, thread.Thread.ID, "teamup-live-interrupt-"+baseMarker,
		"Run the shell command `sleep 10`, then reply with "+baseMarker+".")
	if err != nil {
		t.Fatal(err)
	}
	wrongInterruptCtx, cancelWrongInterrupt := context.WithTimeout(gateCtx, 5*time.Second)
	_, wrongInterruptErr := controller.Interrupt(wrongInterruptCtx, thread.Thread.ID, wrongTurn)
	cancelWrongInterrupt()
	wrongInterrupt, ok := AsControllerError(wrongInterruptErr)
	if !ok || !wrongInterrupt.DefiniteNoEffect || wrongInterrupt.OutcomeUnknown {
		observationCtx, cancelObservation := context.WithTimeout(gateCtx, 5*time.Second)
		actual, actualErr := controller.WaitTurnTerminal(observationCtx, thread.Thread.ID, second.ID)
		cancelObservation()
		if actualErr == nil {
			t.Fatalf("wrong-turn interrupt affected the actual turn: actual=%+v rejection=%+v err=%v", actual, wrongInterrupt, wrongInterruptErr)
		}
		cleanupCtx, cancelCleanup := context.WithTimeout(gateCtx, 10*time.Second)
		_, _ = controller.Interrupt(cleanupCtx, thread.Thread.ID, second.ID)
		cancelCleanup()
		t.Fatalf("wrong-turn interrupt was not a definite no-effect rejection: %+v err=%v", wrongInterrupt, wrongInterruptErr)
	}
	interrupted, err := controller.Interrupt(gateCtx, thread.Thread.ID, second.ID)
	if err != nil || interrupted.Status != "interrupted" || interrupted.TurnID != second.ID {
		t.Fatalf("live interrupt=%+v err=%v", interrupted, err)
	}
	read, err := controller.Read(gateCtx, thread.Thread.ID, false)
	if err != nil || read.Status.Type != "idle" {
		t.Fatalf("post-interrupt thread=%+v err=%v", read, err)
	}
	for _, turn := range read.Turns {
		if turn.ID == second.ID && turn.Status != "interrupted" {
			t.Fatalf("interrupted turn readback=%+v", turn)
		}
	}
}
