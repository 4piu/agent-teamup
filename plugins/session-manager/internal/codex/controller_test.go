package codex

import (
	"context"
	"encoding/json"
	"errors"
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
	for len(seen) < 3 {
		event, err := controller.NextNotification(testContext(t))
		if err != nil {
			t.Fatal(err)
		}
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
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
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
		"version": func(value map[string]any) { value["cliVersion"] = "0.153.40" },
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
}

func TestProfileControlsMustBeExplicit(t *testing.T) {
	workspace := privateDir(t)
	controller := &Controller{}
	for _, options := range []StartOptions{
		{CWD: workspace, ReasoningEffort: "low", Sandbox: "danger-full-access"},
		{CWD: workspace, Model: "fixture-model", Sandbox: "danger-full-access"},
		{CWD: workspace, Model: "fixture-model", ReasoningEffort: "low"},
	} {
		if _, err := controller.Start(context.Background(), options); err == nil {
			t.Fatalf("incomplete profile controls accepted: %+v", options)
		}
	}
}

func TestEffectRPCClassificationUsesOnlyPinnedRejections(t *testing.T) {
	for _, test := range []struct {
		method  string
		code    int
		message string
		kind    ErrorKind
	}{
		{"thread/start", -32601, "method not found", ErrorRPC},
		{"thread/start", -32602, "invalid params", ErrorRPC},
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
	for _, message := range []string{"thread already has an active writer elsewhere", "thread not-a-uuid already has an active writer", "thread 00000000-0000-7000-8000-000000000002 already has an active writer now", "transient provider error"} {
		err, ok := AsControllerError(classifyRPCError("thread/resume", true, -32600, message))
		if !ok || err.DefiniteNoEffect || !err.OutcomeUnknown || err.Kind != ErrorRPC {
			t.Fatalf("unpinned rejection %q classified as %+v", message, err)
		}
	}
}

func TestWireEnvelopeAndVersionValidation(t *testing.T) {
	if !hasExactVersion("codex-app-server/0.153.4", PinnedVersion) || hasExactVersion("codex-app-server/0.153.40", PinnedVersion) {
		t.Fatal("version token matching is not exact")
	}
	for _, line := range []string{`{"id":1,"method":"server/request","result":{}}`, `{"id":"one","result":{}}`, `{"id":null,"result":{}}`, `{"id":0,"result":{}}`, `{"id":1.5,"result":{}}`, `{"id":1,"result":{},"error":{"code":-1,"message":"both"}}`, `{"id":1}`} {
		controller := &Controller{pending: make(map[string]chan pendingResponse), notify: make(chan struct{}, 1)}
		controller.readLoop(strings.NewReader(line + "\n"))
		controller.mu.Lock()
		err := controller.terminalErr
		controller.mu.Unlock()
		var native *ControllerError
		if !errors.As(err, &native) || native.Kind != ErrorProtocol {
			t.Fatalf("invalid envelope accepted: %s (%v)", line, err)
		}
	}
}
