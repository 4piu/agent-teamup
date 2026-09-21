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
	thread, err := controller.Start(testContext(t), StartOptions{CWD: workspace, Model: "fixture-model"})
	if err != nil {
		t.Fatal(err)
	}
	turn, err := controller.StartOnboarding(testContext(t), thread.ID, "corr-happy", "onboard")
	if err != nil {
		t.Fatal(err)
	}
	terminal, err := controller.WaitTurnTerminal(testContext(t), thread.ID, turn.ID)
	if err != nil || terminal.Status != "completed" {
		t.Fatalf("terminal=%+v %v", terminal, err)
	}
	read, err := controller.Read(testContext(t), thread.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(read)
	if !strings.Contains(string(encoded), "corr-happy") {
		t.Fatalf("read omitted correlation: %s", encoded)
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
	resumed := launchFixture(t, state, "")
	defer resumed.Close(context.Background())
	loaded, err := resumed.Resume(testContext(t), ResumeOptions{ThreadID: thread.ID, CWD: workspace})
	if err != nil || loaded.ID != thread.ID {
		t.Fatalf("resume=%+v %v", loaded, err)
	}
	if _, err = resumed.Read(testContext(t), thread.ID, true); err != nil {
		t.Fatal(err)
	}
}

func TestCompetingResumeIsPinnedBusy(t *testing.T) {
	state := privateDir(t)
	workspace := privateDir(t)
	owner := launchFixture(t, state, "")
	defer owner.Close(context.Background())
	thread, err := owner.Start(testContext(t), StartOptions{CWD: workspace})
	if err != nil {
		t.Fatal(err)
	}
	turn, err := owner.StartOnboarding(testContext(t), thread.ID, "corr-busy", "onboard")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = owner.WaitTurnTerminal(testContext(t), thread.ID, turn.ID); err != nil {
		t.Fatal(err)
	}
	contender := launchFixture(t, state, "")
	defer contender.Close(context.Background())
	_, err = contender.Resume(testContext(t), ResumeOptions{ThreadID: thread.ID, CWD: workspace})
	controllerError, ok := AsControllerError(err)
	if !ok || controllerError.Kind != ErrorBusy || !controllerError.DefiniteNoEffect || controllerError.OutcomeUnknown {
		t.Fatalf("busy classification=%+v %v", controllerError, err)
	}
}

func TestExplicitPreEffectFailureIsDefinite(t *testing.T) {
	scenario := scenarioFile(t, map[string][]string{"thread/start": {"error_before_effect"}})
	controller := launchFixture(t, privateDir(t), scenario)
	defer controller.Close(context.Background())
	_, err := controller.Start(testContext(t), StartOptions{CWD: privateDir(t)})
	controllerError, ok := AsControllerError(err)
	if !ok || controllerError.Kind != ErrorRPC || !controllerError.DefiniteNoEffect || controllerError.OutcomeUnknown {
		t.Fatalf("RPC classification=%+v %v", controllerError, err)
	}
}

func TestLostStartResponsesAreUncertain(t *testing.T) {
	for _, action := range []string{"exit_before_effect", "exit_after_effect"} {
		t.Run(action, func(t *testing.T) {
			scenario := scenarioFile(t, map[string][]string{"thread/start": {action}})
			controller := launchFixture(t, privateDir(t), scenario)
			_, err := controller.Start(testContext(t), StartOptions{CWD: privateDir(t)})
			controllerError, ok := AsControllerError(err)
			if !ok || controllerError.Kind != ErrorTransport || !controllerError.OutcomeUnknown || controllerError.DefiniteNoEffect {
				t.Fatalf("lost classification=%+v %v", controllerError, err)
			}
			_ = controller.Close(context.Background())
		})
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
			thread, err := controller.Start(testContext(t), StartOptions{CWD: workspace})
			if err != nil {
				t.Fatal(err)
			}
			_, err = controller.StartOnboarding(testContext(t), thread.ID, "corr-lost", "onboard")
			controllerError, ok := AsControllerError(err)
			if !ok || !controllerError.OutcomeUnknown {
				t.Fatalf("turn classification=%+v %v", controllerError, err)
			}
			_ = controller.Close(context.Background())
			reconciler := launchFixture(t, state, "")
			defer reconciler.Close(context.Background())
			loaded, err := reconciler.Resume(testContext(t), ResumeOptions{ThreadID: thread.ID, CWD: workspace})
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
			read, err := reconciler.Read(testContext(t), loaded.ID, true)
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

func TestValidationRejectsIdentityAndPathDrift(t *testing.T) {
	if _, err := decodeThread(json.RawMessage(`{"id":"bad","cwd":"/tmp","status":{"type":"idle"},"turns":[]}`), "", ""); err == nil {
		t.Fatal("invalid thread ID accepted")
	}
	controller := &Controller{}
	if _, err := controller.StartOnboarding(context.Background(), "bad", "corr", "text"); err == nil {
		t.Fatal("invalid onboarding identity accepted")
	}
}
