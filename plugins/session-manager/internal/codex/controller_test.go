package codex

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

var fixtureBuild struct {
	sync.Once
	path string
	err  error
	dir  string
}

func TestHappyStartDurableTerminalReadAndResume(t *testing.T) {
	state := privateDir(t)
	workspace := privateDir(t)
	controller := launchFixture(t, state, "")
	thread, err := controller.Start(testContext(t), profileStart(workspace))
	if err != nil {
		controller.mu.Lock()
		terminal := controller.terminalErr
		controller.mu.Unlock()
		t.Fatalf("%v terminal=%v stderr=%s", err, terminal, controller.Stderr())
	}
	if thread.CWD != workspace || thread.Model != "fixture-model" || thread.ReasoningEffort == nil || *thread.ReasoningEffort != "low" || thread.Sandbox != "danger-full-access" || thread.SandboxPolicy.Type != "dangerFullAccess" || thread.ApprovalPolicy != "never" {
		t.Fatalf("effective observation=%+v", thread)
	}
	if thread.Thread.Model == nil || *thread.Thread.Model != thread.Model || thread.Thread.ReasoningEffort == nil || *thread.Thread.ReasoningEffort != *thread.ReasoningEffort {
		t.Fatalf("thread settings do not match controller response: %+v", thread.Thread)
	}
	encodedSandbox, err := json.Marshal(thread.SandboxPolicy)
	if err != nil || string(encodedSandbox) != `{"type":"dangerFullAccess"}` {
		t.Fatalf("sandbox observation was not preserved: %s (%v)", encodedSandbox, err)
	}
	turn, err := controller.StartOnboarding(testContext(t), thread.Thread.ID, "corr-happy", "onboard")
	if err != nil {
		t.Fatal(err)
	}
	terminal, err := controller.WaitTurnTerminal(testContext(t), thread.Thread.ID, turn.ID)
	if err != nil || terminal.Status != "completed" {
		t.Fatalf("terminal=%+v %v", terminal, err)
	}
	read, err := controller.Read(testContext(t), thread.Thread.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(read)
	if !strings.Contains(string(encoded), "corr-happy") {
		t.Fatalf("read omitted correlation: %s", encoded)
	}
	durable, err := HasDurableUserItem(read, turn.ID, "corr-happy")
	if err != nil || !durable {
		t.Fatalf("durable correlation=%v err=%v", durable, err)
	}
	if durable, err = HasDurableUserItem(read, turn.ID, "different-correlation"); err != nil || durable {
		t.Fatalf("unmatched correlation=%v err=%v", durable, err)
	}
	foundTurn, found, err := FindDurableUserItem(read, "corr-happy")
	if err != nil || !found || foundTurn.ID != turn.ID || foundTurn.Status != "completed" {
		t.Fatalf("found durable turn=%+v found=%v err=%v", foundTurn, found, err)
	}
	seen := map[string]bool{}
	var cursor uint64
	for len(seen) < 3 {
		event, err := controller.WaitNotificationAfter(testContext(t), cursor)
		if err != nil {
			t.Fatal(err)
		}
		cursor = event.Sequence
		seen[event.Method] = true
	}
	for _, method := range []string{"thread/started", "turn/started", "item/started"} {
		if !seen[method] {
			t.Fatalf("notification %s was lost: %#v", method, seen)
		}
	}
	if err := controller.Close(testContext(t)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-controller.Done():
	case <-time.After(time.Second):
		t.Fatal("controller exit was not observable")
	}
	if err := controller.Close(testContext(t)); err != nil {
		t.Fatalf("repeated close changed result: %v", err)
	}
	resumed := launchFixture(t, state, "")
	defer resumed.Close(context.Background())
	loaded, err := resumed.Resume(testContext(t), profileResume(thread.Thread.ID, workspace))
	if err != nil || loaded.Thread.ID != thread.Thread.ID {
		t.Fatalf("resume=%+v %v", loaded, err)
	}
	resumedTurn, err := resumed.StartOnboarding(testContext(t), loaded.Thread.ID, "corr-resume", "onboard again")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = resumed.WaitTurnTerminal(testContext(t), loaded.Thread.ID, resumedTurn.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = resumed.Read(testContext(t), thread.Thread.ID, true); err != nil {
		t.Fatal(err)
	}
}

func TestPreflightReturnsOnlyRedactedEvidence(t *testing.T) {
	controller := launchFixture(t, privateDir(t), "")
	defer controller.Close(context.Background())
	observation, err := controller.Preflight(testContext(t), PreflightOptions{
		CWD: privateDir(t), Model: "fixture-model", ReasoningEffort: "low",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !observation.HookTrusted || !observation.ModelAvailable || !strings.HasPrefix(observation.AccountContext, "sha256:") || len(observation.AccountContext) != len("sha256:")+64 {
		t.Fatalf("unexpected preflight observation: %+v", observation)
	}
	encoded, _ := json.Marshal(observation)
	if strings.Contains(string(encoded), "fixture@example.invalid") {
		t.Fatalf("raw account identifier escaped preflight: %s", encoded)
	}
}

func TestResumeDefaultsDoNotRequireModelCatalogEligibility(t *testing.T) {
	scenario := scenarioFile(t, map[string][]string{"model/list": {"error"}})
	controller := launchFixture(t, privateDir(t), scenario)
	defer controller.Close(context.Background())
	observed, err := controller.Preflight(testContext(t), PreflightOptions{CWD: privateDir(t)})
	if err != nil || !observed.HookTrusted || observed.AccountContext == "" || observed.ModelAvailable {
		t.Fatalf("defaults=%+v err=%v", observed, err)
	}
}

func TestExactThreadReadDoesNotRequireHistoricalDirectoryToExist(t *testing.T) {
	thread := Thread{ID: "123e4567-e89b-12d3-a456-426614174000", SessionID: "123e4567-e89b-12d3-a456-426614174000", CWD: filepath.Join(t.TempDir(), "moved-away"), Source: "cli", Status: ThreadStatus{Type: "idle"}}
	raw, _ := json.Marshal(thread)
	if read, err := decodeThread(raw, thread.ID, ""); err != nil || read.ID != thread.ID {
		t.Fatalf("exact-ID read gated by old directory: %+v %v", read, err)
	}
}

func TestResumeObservationUsesCurrentNativeSettingsNotMissingHistory(t *testing.T) {
	directory := privateDir(t)
	thread := Thread{ID: "123e4567-e89b-12d3-a456-426614174000", SessionID: "123e4567-e89b-12d3-a456-426614174000", CWD: filepath.Join(directory, "historical-location"), Source: "cli", Status: ThreadStatus{Type: "idle"}}
	raw, _ := json.Marshal(thread)
	effort := "medium"
	envelope := controllerEnvelope{Thread: raw, CWD: directory, Model: "current-native-model", ReasoningEffort: &effort, Sandbox: SandboxObservation{Type: "dangerFullAccess"}, ApprovalPolicy: "never"}
	observed, err := decodeObservation(envelope, thread.ID, directory, "", "", "danger-full-access", "", false)
	if err != nil || observed.Model != envelope.Model || observed.ReasoningEffort == nil || *observed.ReasoningEffort != effort {
		t.Fatalf("native defaults rejected: %+v %v", observed, err)
	}
	if err := validateControls(directory, "", "", "danger-full-access"); err != nil {
		t.Fatal(err)
	}
}

func TestInspectTeamupHookReturnsExactUntrustedIdentityWithoutGrantingTrust(t *testing.T) {
	scenario := scenarioFile(t, map[string][]string{"hooks/list": {"untrusted", "untrusted"}})
	controller := launchFixture(t, privateDir(t), scenario)
	defer controller.Close(context.Background())
	workspace := privateDir(t)
	observed, err := controller.InspectTeamupHook(testContext(t), workspace)
	if err != nil {
		t.Fatal(err)
	}
	if observed.Key != "fixture-teamup" || observed.CurrentHash != "fixture" || !observed.Enabled || observed.TrustStatus != "untrusted" {
		t.Fatalf("hook observation=%+v", observed)
	}
	_, err = controller.Preflight(testContext(t), PreflightOptions{CWD: workspace, Model: "fixture-model", ReasoningEffort: "low"})
	preflight, ok := AsPreflightError(err)
	if !ok || preflight.Code != PreflightSetupRequired {
		t.Fatalf("untrusted hook passed preflight: %+v err=%v", preflight, err)
	}
}

func TestPreflightRejectsActionablePrerequisites(t *testing.T) {
	for _, test := range []struct {
		method string
		action string
		code   PreflightCode
	}{
		{"hooks/list", "untrusted", PreflightSetupRequired},
		{"hooks/list", "disabled", PreflightSetupRequired},
		{"hooks/list", "duplicate", PreflightSetupRequired},
		{"account/read", "missing", PreflightAuthRequired},
		{"model/list", "model_missing", PreflightSetupRequired},
		{"model/list", "effort_missing", PreflightSetupRequired},
	} {
		t.Run(test.method+"_"+test.action, func(t *testing.T) {
			scenario := scenarioFile(t, map[string][]string{test.method: {test.action}})
			controller := launchFixture(t, privateDir(t), scenario)
			defer controller.Close(context.Background())
			_, err := controller.Preflight(testContext(t), PreflightOptions{
				CWD: privateDir(t), Model: "fixture-model", ReasoningEffort: "low",
			})
			preflight, ok := AsPreflightError(err)
			if !ok || preflight.Code != test.code {
				t.Fatalf("preflight error=%+v %v", preflight, err)
			}
		})
	}
}

func TestPreflightPreservesNativeFailures(t *testing.T) {
	scenario := scenarioFile(t, map[string][]string{"model/list": {"error"}})
	controller := launchFixture(t, privateDir(t), scenario)
	defer controller.Close(context.Background())
	_, err := controller.Preflight(testContext(t), PreflightOptions{
		CWD: privateDir(t), Model: "fixture-model", ReasoningEffort: "low",
	})
	native, ok := AsControllerError(err)
	if !ok || native.Method != "model/list" || !native.DefiniteNoEffect || native.OutcomeUnknown {
		t.Fatalf("native preflight failure was rewritten: %+v %v", native, err)
	}
}

func TestBoundedModelCatalogExposure(t *testing.T) {
	scenario := scenarioFile(t, map[string][]string{"model/list": {"paged", "paged"}})
	controller := launchFixture(t, privateDir(t), scenario)
	defer controller.Close(context.Background())
	models, err := controller.ListModels(testContext(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 2 || models[0].Model != "fixture-model" || models[0].DisplayName != "Fixture Model" || models[0].Hidden ||
		models[0].DefaultReasoningEffort != "low" || strings.Join(models[0].ReasoningEfforts, ",") != "low,medium" ||
		models[1].Model != "fixture-hidden" || !models[1].Hidden || strings.Join(models[1].ReasoningEfforts, ",") != "high" {
		t.Fatalf("catalog=%+v", models)
	}
}

func TestModelCatalogRejectsMalformedOrOversizedChoices(t *testing.T) {
	for _, action := range []string{"duplicate_model", "duplicate_id", "duplicate_effort", "empty_effort", "default_effort_missing", "too_many_efforts", "oversized", "large_result"} {
		t.Run(action, func(t *testing.T) {
			scenario := scenarioFile(t, map[string][]string{"model/list": {action}})
			controller := launchFixture(t, privateDir(t), scenario)
			defer controller.Close(context.Background())
			_, err := controller.ListModels(testContext(t))
			native, ok := AsControllerError(err)
			if !ok || native.Kind != ErrorProtocol || native.Method != "model/list" || native.OutcomeUnknown {
				t.Fatalf("catalog error=%+v %v", native, err)
			}
			if action == "large_result" && !strings.Contains(native.Message, "result exceeds") {
				t.Fatalf("large catalog missed encoded-result guard: %+v", native)
			}
		})
	}
}

func TestUpdateSettingsConfirmsSameThreadAndPersistsAcrossResume(t *testing.T) {
	state := privateDir(t)
	workspace := privateDir(t)
	controller := launchFixture(t, state, "")
	started, err := controller.Start(testContext(t), profileStart(workspace))
	if err != nil {
		t.Fatal(err)
	}
	turn, err := controller.StartOnboarding(testContext(t), started.Thread.ID, "settings-durable", "onboard")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = controller.WaitTurnTerminal(testContext(t), started.Thread.ID, turn.ID); err != nil {
		t.Fatal(err)
	}
	settings, err := controller.UpdateSettings(testContext(t), started.Thread.ID, "fixture-model", "medium")
	if err != nil {
		t.Fatal(err)
	}
	if settings.ThreadID != started.Thread.ID || settings.Model != "fixture-model" || settings.ReasoningEffort != "medium" {
		t.Fatalf("settings=%+v", settings)
	}
	read, err := controller.Read(testContext(t), started.Thread.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if read.Model == nil || *read.Model != "fixture-model" || read.ReasoningEffort == nil || *read.ReasoningEffort != "medium" || len(read.Turns) != 1 {
		t.Fatalf("updated thread=%+v", read)
	}
	if err = controller.Close(testContext(t)); err != nil {
		t.Fatal(err)
	}

	resumed := launchFixture(t, state, "")
	defer resumed.Close(context.Background())
	options := profileResume(started.Thread.ID, workspace)
	options.ReasoningEffort = "medium"
	loaded, err := resumed.Resume(testContext(t), options)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Thread.ID != started.Thread.ID || loaded.Thread.Model == nil || *loaded.Thread.Model != "fixture-model" ||
		loaded.Thread.ReasoningEffort == nil || *loaded.Thread.ReasoningEffort != "medium" || len(loaded.Thread.Turns) != 1 {
		t.Fatalf("resumed=%+v", loaded)
	}
}

func TestUpdateSettingsAllowsActiveTurnForSubsequentDefaults(t *testing.T) {
	scenario := scenarioFile(t, map[string][]string{"turn/start": {"durable_working"}})
	controller := launchFixture(t, privateDir(t), scenario)
	defer controller.Close(context.Background())
	started, err := controller.Start(testContext(t), profileStart(privateDir(t)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = controller.StartOnboarding(testContext(t), started.Thread.ID, "settings-active", "work"); err != nil {
		t.Fatal(err)
	}
	settings, err := controller.UpdateSettings(testContext(t), started.Thread.ID, "fixture-model", "medium")
	if err != nil {
		t.Fatal(err)
	}
	read, err := controller.Read(testContext(t), started.Thread.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if settings.ThreadID != started.Thread.ID || read.Status.Type != "active" || len(read.Turns) != 1 || read.Turns[0].Status != "inProgress" {
		t.Fatalf("settings=%+v read=%+v", settings, read)
	}
}

func TestUpdateSettingsFaultBoundaries(t *testing.T) {
	for _, test := range []struct {
		name           string
		settingsAction string
		readAction     string
		definite       bool
	}{
		{name: "known rejection", settingsAction: "invalid_params", definite: true},
		{name: "generic RPC error", settingsAction: "error_before_effect"},
		{name: "transport before effect proof", settingsAction: "exit_before_effect"},
		{name: "lost response after effect", settingsAction: "exit_after_effect"},
		{name: "missing notification", settingsAction: "missing_notification"},
		{name: "mismatched notification", settingsAction: "mismatched_notification"},
		{name: "malformed success response", settingsAction: "invalid_response"},
		{name: "mismatched readback", settingsAction: "ok", readAction: "settings_mismatch"},
	} {
		t.Run(test.name, func(t *testing.T) {
			methods := map[string][]string{"thread/settings/update": {test.settingsAction}}
			if test.readAction != "" {
				methods["thread/read"] = []string{test.readAction}
			}
			controller := launchFixture(t, privateDir(t), scenarioFile(t, methods))
			defer controller.Close(context.Background())
			started, err := controller.Start(testContext(t), profileStart(privateDir(t)))
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
			defer cancel()
			_, err = controller.UpdateSettings(ctx, started.Thread.ID, "fixture-model", "medium")
			native, ok := AsControllerError(err)
			if !ok || native.DefiniteNoEffect != test.definite || native.OutcomeUnknown == test.definite {
				t.Fatalf("settings error=%+v %v", native, err)
			}
		})
	}
}

func TestUpdateSettingsIgnoresMatchingStaleNotification(t *testing.T) {
	scenario := scenarioFile(t, map[string][]string{"thread/settings/update": {"ok", "missing_notification"}})
	controller := launchFixture(t, privateDir(t), scenario)
	defer controller.Close(context.Background())
	started, err := controller.Start(testContext(t), profileStart(privateDir(t)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = controller.UpdateSettings(testContext(t), started.Thread.ID, "fixture-model", "medium"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	_, err = controller.UpdateSettings(ctx, started.Thread.ID, "fixture-model", "medium")
	native, ok := AsControllerError(err)
	if !ok || native.Method != "thread/settings/updated" || native.Kind != ErrorTimeout || !native.OutcomeUnknown || native.DefiniteNoEffect {
		t.Fatalf("stale notification accepted: %+v %v", native, err)
	}
}

func TestSettingsNotificationHistoryGapFailsClosed(t *testing.T) {
	controller := &Controller{
		notify:              make(chan struct{}),
		notificationHistory: []Notification{{Sequence: 3, Method: "unrelated", Params: json.RawMessage(`{}`)}},
	}
	err := controller.waitForSettingsNotification(testContext(t), 0, "00000000-0000-7000-8000-000000000002", "fixture-model", "low")
	native, ok := AsControllerError(err)
	if !ok || native.Method != "thread/settings/updated" || native.Kind != ErrorProtocol || !native.OutcomeUnknown || native.DefiniteNoEffect {
		t.Fatalf("history gap=%+v %v", native, err)
	}
}

func TestUpdateSettingsRejectsInvalidInputBeforeEffect(t *testing.T) {
	controller := launchFixture(t, privateDir(t), "")
	defer controller.Close(context.Background())
	started, err := controller.Start(testContext(t), profileStart(privateDir(t)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = controller.UpdateSettings(testContext(t), started.Thread.ID, "", "low"); err == nil {
		t.Fatal("accepted empty model")
	}
}

func TestSteerAndInterruptExactActiveTurn(t *testing.T) {
	scenario := scenarioFile(t, map[string][]string{"turn/start": {"durable_working"}})
	controller := launchFixture(t, privateDir(t), scenario)
	defer controller.Close(context.Background())
	started, err := controller.Start(testContext(t), profileStart(privateDir(t)))
	if err != nil {
		t.Fatal(err)
	}
	turn, err := controller.StartOnboarding(testContext(t), started.Thread.ID, "controls-active", "work")
	if err != nil || turn.Status != "inProgress" {
		t.Fatalf("active turn=%+v err=%v", turn, err)
	}
	steered, err := controller.Steer(testContext(t), started.Thread.ID, turn.ID, "steer-correlation", "focus on the exact correction")
	if err != nil || steered.ThreadID != started.Thread.ID || steered.TurnID != turn.ID {
		t.Fatalf("steer=%+v err=%v", steered, err)
	}
	interrupted, err := controller.Interrupt(testContext(t), started.Thread.ID, turn.ID)
	if err != nil || interrupted.ThreadID != started.Thread.ID || interrupted.TurnID != turn.ID || interrupted.Status != "interrupted" {
		t.Fatalf("interrupt=%+v err=%v", interrupted, err)
	}
	read, err := controller.Read(testContext(t), started.Thread.ID, true)
	if err != nil || read.Status.Type != "idle" || len(read.Turns) != 1 || read.Turns[0].ID != turn.ID || read.Turns[0].Status != "interrupted" {
		t.Fatalf("post-interrupt read=%+v err=%v", read, err)
	}
	_, err = controller.Steer(testContext(t), started.Thread.ID, turn.ID, "late-steer", "too late")
	native, ok := AsControllerError(err)
	if !ok || native.Method != "turn/steer" || !native.DefiniteNoEffect || native.OutcomeUnknown {
		t.Fatalf("late steer=%+v err=%v", native, err)
	}
	_, err = controller.Interrupt(testContext(t), started.Thread.ID, turn.ID)
	native, ok = AsControllerError(err)
	if !ok || native.Method != "turn/interrupt" || !native.DefiniteNoEffect || native.OutcomeUnknown {
		t.Fatalf("late interrupt=%+v err=%v", native, err)
	}
}

func TestSteerFaultBoundaries(t *testing.T) {
	for _, test := range []struct {
		action   string
		definite bool
	}{
		{action: "invalid_params", definite: true},
		{action: "error_before_effect"},
		{action: "exit_before_effect"},
		{action: "exit_after_effect"},
		{action: "invalid_response"},
		{action: "wrong_response"},
	} {
		t.Run(test.action, func(t *testing.T) {
			scenario := scenarioFile(t, map[string][]string{"turn/start": {"durable_working"}, "turn/steer": {test.action}})
			controller := launchFixture(t, privateDir(t), scenario)
			defer controller.Close(context.Background())
			started, err := controller.Start(testContext(t), profileStart(privateDir(t)))
			if err != nil {
				t.Fatal(err)
			}
			turn, err := controller.StartOnboarding(testContext(t), started.Thread.ID, "steer-fault-active", "work")
			if err != nil {
				t.Fatal(err)
			}
			_, err = controller.Steer(testContext(t), started.Thread.ID, turn.ID, "steer-fault", "correction")
			native, ok := AsControllerError(err)
			if !ok || native.DefiniteNoEffect != test.definite || native.OutcomeUnknown == test.definite {
				t.Fatalf("steer fault=%+v err=%v", native, err)
			}
		})
	}
}

func TestInterruptFaultBoundaries(t *testing.T) {
	for _, test := range []struct {
		action   string
		definite bool
	}{
		{action: "invalid_params", definite: true},
		{action: "error_before_effect"},
		{action: "exit_before_effect"},
		{action: "exit_after_effect"},
		{action: "invalid_response"},
		{action: "missing_notification"},
		{action: "completed_notification"},
	} {
		t.Run(test.action, func(t *testing.T) {
			scenario := scenarioFile(t, map[string][]string{"turn/start": {"durable_working"}, "turn/interrupt": {test.action}})
			controller := launchFixture(t, privateDir(t), scenario)
			defer controller.Close(context.Background())
			started, err := controller.Start(testContext(t), profileStart(privateDir(t)))
			if err != nil {
				t.Fatal(err)
			}
			turn, err := controller.StartOnboarding(testContext(t), started.Thread.ID, "interrupt-fault-active", "work")
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
			defer cancel()
			_, err = controller.Interrupt(ctx, started.Thread.ID, turn.ID)
			native, ok := AsControllerError(err)
			if !ok || native.DefiniteNoEffect != test.definite || native.OutcomeUnknown == test.definite {
				t.Fatalf("interrupt fault=%+v err=%v", native, err)
			}
		})
	}
}

func TestInterruptNotificationHistoryGapFailsClosed(t *testing.T) {
	controller := &Controller{
		notify:              make(chan struct{}),
		notificationHistory: []Notification{{Sequence: 3, Method: "unrelated", Params: json.RawMessage(`{}`)}},
	}
	err := controller.waitForInterruptedNotification(testContext(t), 0,
		"00000000-0000-7000-8000-000000000002", "00000000-0000-7001-8000-000000000004")
	native, ok := AsControllerError(err)
	if !ok || native.Method != "turn/completed" || native.Kind != ErrorProtocol || !native.OutcomeUnknown || native.DefiniteNoEffect {
		t.Fatalf("history gap=%+v err=%v", native, err)
	}
}

func TestActiveControlsRejectInvalidInputBeforeEffect(t *testing.T) {
	controller := &Controller{}
	if _, err := controller.Steer(context.Background(), "bad", "bad", "correlation", "text"); err == nil {
		t.Fatal("invalid steer input accepted")
	}
	if _, err := controller.Interrupt(context.Background(), "bad", "bad"); err == nil {
		t.Fatal("invalid interrupt input accepted")
	}
}

func TestCompetingResumeIsPinnedBusy(t *testing.T) {
	state := privateDir(t)
	workspace := privateDir(t)
	owner := launchFixture(t, state, "")
	defer owner.Close(context.Background())
	thread, err := owner.Start(testContext(t), profileStart(workspace))
	if err != nil {
		t.Fatal(err)
	}
	turn, err := owner.StartOnboarding(testContext(t), thread.Thread.ID, "corr-busy", "onboard")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = owner.WaitTurnTerminal(testContext(t), thread.Thread.ID, turn.ID); err != nil {
		t.Fatal(err)
	}
	contender := launchFixture(t, state, "")
	defer contender.Close(context.Background())
	_, err = contender.Resume(testContext(t), profileResume(thread.Thread.ID, workspace))
	controllerError, ok := AsControllerError(err)
	if !ok || controllerError.Kind != ErrorBusy || !controllerError.DefiniteNoEffect || controllerError.OutcomeUnknown {
		t.Fatalf("busy classification=%+v %v", controllerError, err)
	}
}

func TestGenericEffectRPCErrorIsUnknown(t *testing.T) {
	scenario := scenarioFile(t, map[string][]string{"thread/start": {"error_before_effect"}})
	controller := launchFixture(t, privateDir(t), scenario)
	defer controller.Close(context.Background())
	_, err := controller.Start(testContext(t), profileStart(privateDir(t)))
	controllerError, ok := AsControllerError(err)
	if !ok || controllerError.Kind != ErrorRPC || controllerError.DefiniteNoEffect || !controllerError.OutcomeUnknown {
		t.Fatalf("RPC classification=%+v %v", controllerError, err)
	}
}

func TestKnownProtocolRejectionIsDefinite(t *testing.T) {
	scenario := scenarioFile(t, map[string][]string{"thread/start": {"invalid_params"}})
	controller := launchFixture(t, privateDir(t), scenario)
	defer controller.Close(context.Background())
	_, err := controller.Start(testContext(t), profileStart(privateDir(t)))
	native, ok := AsControllerError(err)
	if !ok || native.Kind != ErrorRPC || !native.DefiniteNoEffect || native.OutcomeUnknown {
		t.Fatalf("known rejection=%+v %v", native, err)
	}
}

func TestLostStartResponsesAreUncertain(t *testing.T) {
	for _, action := range []string{"exit_before_effect", "exit_after_effect"} {
		t.Run(action, func(t *testing.T) {
			scenario := scenarioFile(t, map[string][]string{"thread/start": {action}})
			controller := launchFixture(t, privateDir(t), scenario)
			_, err := controller.Start(testContext(t), profileStart(privateDir(t)))
			controllerError, ok := AsControllerError(err)
			if !ok || controllerError.Kind != ErrorTransport || !controllerError.OutcomeUnknown || controllerError.DefiniteNoEffect {
				t.Fatalf("lost classification=%+v %v", controllerError, err)
			}
			_ = controller.Close(context.Background())
		})
	}
}

func TestClosePreservesNonNilResult(t *testing.T) {
	scenario := scenarioFile(t, map[string][]string{"thread/start": {"exit_before_effect"}})
	controller := launchFixture(t, privateDir(t), scenario)
	_, _ = controller.Start(testContext(t), profileStart(privateDir(t)))
	first := controller.Close(testContext(t))
	second := controller.Close(testContext(t))
	if first == nil || second == nil || first.Error() != second.Error() {
		t.Fatalf("repeated Close results differ: first=%v second=%v", first, second)
	}
}

func TestLostOnboardingBoundariesReconcileByExactResume(t *testing.T) {
	for _, test := range []struct {
		action    string
		resumable bool
	}{{"exit_after_accept", false}, {"exit_after_durable", true}, {"complete_lost_response", true}} {
		t.Run(test.action, func(t *testing.T) {
			state := privateDir(t)
			workspace := privateDir(t)
			scenario := scenarioFile(t, map[string][]string{"turn/start": {test.action}})
			controller := launchFixture(t, state, scenario)
			thread, err := controller.Start(testContext(t), profileStart(workspace))
			if err != nil {
				t.Fatal(err)
			}
			_, err = controller.StartOnboarding(testContext(t), thread.Thread.ID, "corr-lost", "onboard")
			controllerError, ok := AsControllerError(err)
			if !ok || !controllerError.OutcomeUnknown {
				t.Fatalf("turn classification=%+v %v", controllerError, err)
			}
			_ = controller.Close(context.Background())
			reconciler := launchFixture(t, state, "")
			defer reconciler.Close(context.Background())
			loaded, err := reconciler.Resume(testContext(t), profileResume(thread.Thread.ID, workspace))
			if !test.resumable {
				if err == nil {
					t.Fatal("accepted-only turn became resumable")
				}
				native, ok := AsControllerError(err)
				if !ok || native.Kind != ErrorRPC || !native.DefiniteNoEffect {
					t.Fatalf("nonresumable=%+v %v", native, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			read, err := reconciler.Read(testContext(t), loaded.Thread.ID, true)
			if err != nil {
				t.Fatal(err)
			}
			encoded, _ := json.Marshal(read)
			if !strings.Contains(string(encoded), "corr-lost") {
				t.Fatalf("durable correlation missing: %s", encoded)
			}
		})
	}
}

func launchFixture(t *testing.T, state, scenario string) *Controller {
	t.Helper()
	binary := fixtureBinary(t)
	args := []string{"--state-dir", state}
	if scenario != "" {
		args = append(args, "--scenario", scenario)
	}
	controller, err := Launch(testContext(t), LaunchOptions{Executable: binary, Args: args, Directory: state, CloseGrace: 500 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	return controller
}
func fixtureBinary(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the conformance stdio fixture requires Unix file locks; Windows managed Codex uses the Unix-domain WebSocket")
	}
	fixtureBuild.Do(func() {
		fixtureBuild.dir, fixtureBuild.err = os.MkdirTemp("", "teamup-codex-controller-test.")
		if fixtureBuild.err != nil {
			return
		}
		_, file, _, ok := runtime.Caller(0)
		if !ok {
			fixtureBuild.err = errors.New("cannot locate fixture source")
			return
		}
		source := filepath.Clean(filepath.Join(filepath.Dir(file), "../../../../conformance/fixture-codex-app-server"))
		fixtureBuild.path = filepath.Join(fixtureBuild.dir, "fixture-codex-app-server")
		command := exec.Command("go", "build", "-o", fixtureBuild.path, ".")
		command.Dir = source
		if output, err := command.CombinedOutput(); err != nil {
			fixtureBuild.err = errors.New(err.Error() + ": " + string(output))
		}
	})
	if fixtureBuild.err != nil {
		t.Fatal(fixtureBuild.err)
	}
	return fixtureBuild.path
}
func privateDir(t *testing.T) string {
	t.Helper()
	directory, err := os.MkdirTemp("", "cw-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	return directory
}
func scenarioFile(t *testing.T, methods map[string][]string) string {
	t.Helper()
	directory := privateDir(t)
	path := filepath.Join(directory, "scenario.json")
	data, err := json.Marshal(map[string]any{"version": 1, "methods": methods})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
func testContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func profileStart(workspace string) StartOptions {
	return StartOptions{CWD: workspace, Model: "fixture-model", ReasoningEffort: "low", Sandbox: "danger-full-access"}
}
func profileResume(threadID, workspace string) ResumeOptions {
	return ResumeOptions{ThreadID: threadID, CWD: workspace, Model: "fixture-model", ReasoningEffort: "low", Sandbox: "danger-full-access"}
}

func TestValidationRejectsIdentityAndPathDrift(t *testing.T) {
	if _, err := decodeThread(json.RawMessage(`{"id":"bad","sessionId":"bad","cliVersion":"0.153.4","cwd":"/tmp","source":"appServer","status":{"type":"idle"},"turns":[]}`), "", ""); err == nil {
		t.Fatal("invalid thread ID accepted")
	}
	controller := &Controller{}
	if _, err := controller.StartOnboarding(context.Background(), "bad", "corr", "text"); err == nil {
		t.Fatal("invalid onboarding identity accepted")
	}
}

func TestNotificationObservationIsNonDestructiveAndGapAware(t *testing.T) {
	controller := &Controller{
		notify: make(chan struct{}), notificationSequence: 3,
		notificationHistory: []Notification{{Sequence: 2, Method: "turn/started"}, {Sequence: 3, Method: "turn/completed"}},
	}
	if cursor := controller.NotificationCursor(); cursor != 3 {
		t.Fatalf("cursor=%d", cursor)
	}
	observed, err := controller.WaitNotificationAfter(testContext(t), 1)
	if err != nil || observed.Sequence != 2 || observed.Method != "turn/started" || len(controller.notificationHistory) != 2 {
		t.Fatalf("observed=%+v err=%v history=%+v", observed, err, controller.notificationHistory)
	}
	controller.notificationHistory = []Notification{{Sequence: 3, Method: "turn/completed"}}
	if _, err = controller.WaitNotificationAfter(testContext(t), 1); err == nil {
		t.Fatal("notification history gap was accepted")
	}
}

func TestThreadIdentityRequiresPinnedRootEvidence(t *testing.T) {
	workspace := privateDir(t)
	id := "00000000-0000-7000-8000-000000000002"
	base := func() map[string]any {
		return map[string]any{
			"id": id, "sessionId": id, "cliVersion": PinnedVersion,
			"cwd": workspace, "source": "vscode", "parentThreadId": nil,
			"status": map[string]any{"type": "idle"}, "turns": []any{},
		}
	}
	valid, _ := json.Marshal(base())
	if _, err := decodeThread(valid, id, workspace); err != nil {
		t.Fatalf("valid pinned root rejected: %v", err)
	}
	for _, source := range []string{"cli", "vscode", "exec", "appServer"} {
		value := base()
		value["source"] = source
		raw, _ := json.Marshal(value)
		if _, err := decodeThread(raw, id, workspace); err != nil {
			t.Fatalf("documented root source %q rejected: %v", source, err)
		}
	}
	for name, mutate := range map[string]func(map[string]any){
		"session": func(value map[string]any) { value["sessionId"] = "00000000-0000-7000-8000-000000000003" },
		"cwd":     func(value map[string]any) { value["cwd"] = workspace + "/.." },
		"source":  func(value map[string]any) { value["source"] = "subAgent" },
		"parent":  func(value map[string]any) { value["parentThreadId"] = "00000000-0000-7000-8000-000000000003" },
	} {
		t.Run(name, func(t *testing.T) {
			value := base()
			mutate(value)
			raw, _ := json.Marshal(value)
			if _, err := decodeThread(raw, id, workspace); err == nil {
				t.Fatalf("%s drift accepted: %s", name, raw)
			}
		})
	}
	newer := base()
	newer["cliVersion"] = "0.153.40"
	newerRaw, _ := json.Marshal(newer)
	if _, err := decodeThread(newerRaw, id, workspace); err != nil {
		t.Fatalf("native version diagnostic gated valid thread: %v", err)
	}
}

func TestProfileSandboxMustBeExplicitAndNativeSettingsMayBeOmitted(t *testing.T) {
	workspace := privateDir(t)
	controller := &Controller{}
	for _, options := range []StartOptions{
		{CWD: workspace, Model: "fixture-model", ReasoningEffort: "low"},
		{CWD: workspace, Model: "invalid\x00model", Sandbox: "danger-full-access"},
	} {
		if _, err := controller.Start(context.Background(), options); err == nil {
			t.Fatalf("incomplete profile controls accepted: %+v", options)
		}
	}
	for _, controls := range [][2]string{{"", ""}, {"fixture-model", ""}, {"", "low"}} {
		if err := validateControls(workspace, controls[0], controls[1], "danger-full-access"); err != nil {
			t.Fatalf("native defaults rejected: %v", err)
		}
	}
}

func TestEffectRPCClassificationUsesOnlyPinnedRejections(t *testing.T) {
	const missingTeamupTransport = "failed to load configuration: invalid transport\nin `mcp_servers.teamup`\n"
	for _, test := range []struct {
		method  string
		code    int
		message string
		kind    ErrorKind
	}{
		{"thread/start", -32601, "method not found", ErrorRPC},
		{"thread/start", -32602, "invalid params", ErrorRPC},
		{"thread/start", -32600, missingTeamupTransport, ErrorMissingTeamupTransport},
		{"thread/resume", -32600, "thread already has an active writer", ErrorBusy},
		{"thread/resume", -32600, "thread 00000000-0000-7000-8000-000000000002 already has an active writer", ErrorBusy},
		{"thread/resume", -32600, "thread not found", ErrorRPC},
		{"turn/start", -32600, "thread not loaded", ErrorRPC},
		{"turn/start", -32600, "thread already has an active turn", ErrorRPC},
	} {
		err, ok := AsControllerError(classifyRPCError(test.method, true, test.code, test.message))
		if !ok || err.Kind != test.kind || !err.DefiniteNoEffect || err.OutcomeUnknown {
			t.Fatalf("known rejection %+v classified as %+v", test, err)
		}
	}
	for _, test := range []struct {
		method  string
		code    int
		message string
	}{
		{"thread/resume", -32600, "thread already has an active writer elsewhere"},
		{"thread/resume", -32600, "thread not-a-uuid already has an active writer"},
		{"thread/resume", -32600, "thread 00000000-0000-7000-8000-000000000002 already has an active writer now"},
		{"thread/resume", -32600, "transient provider error"},
		{"thread/start", -32600, "failed to load configuration: invalid transport\nin `mcp_servers.other`\n"},
		{"thread/start", -32600, missingTeamupTransport + "Additional diagnostics"},
		{"thread/start", -32603, missingTeamupTransport},
		{"thread/resume", -32600, missingTeamupTransport},
	} {
		err, ok := AsControllerError(classifyRPCError(test.method, true, test.code, test.message))
		if !ok || err.DefiniteNoEffect || !err.OutcomeUnknown || err.Kind != ErrorRPC {
			t.Errorf("unpinned rejection %+v classified as %+v", test, err)
		}
	}
}

func TestWireEnvelopeValidation(t *testing.T) {
	for _, line := range []string{`{"id":1,"method":"server/request","result":{}}`, `{"id":"one","result":{}}`, `{"id":null,"result":{}}`, `{"id":0,"result":{}}`, `{"id":1.5,"result":{}}`, `{"id":1,"result":{},"error":{"code":-1,"message":"both"}}`, `{"id":1}`} {
		controller := &Controller{pending: make(map[string]chan pendingResponse), notify: make(chan struct{}, 1), transport: newLineTransport(strings.NewReader(line+"\n"), nopWriteCloser{Writer: io.Discard})}
		controller.readLoop()
		controller.mu.Lock()
		err := controller.terminalErr
		controller.mu.Unlock()
		var native *ControllerError
		if !errors.As(err, &native) || native.Kind != ErrorProtocol {
			t.Fatalf("invalid envelope accepted: %s (%v)", line, err)
		}
	}
}
