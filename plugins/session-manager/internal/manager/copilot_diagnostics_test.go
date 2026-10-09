package manager

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/acp"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

type diagnosticCopilotRuntime struct {
	*fakeCopilotRuntime
	prepareErr    error
	launchErr     error
	initializeErr error
}

func (runtime *diagnosticCopilotRuntime) Prepare(profile config.Profile) (config.Profile, error) {
	return profile, runtime.prepareErr
}

func (runtime *diagnosticCopilotRuntime) Launch(ctx context.Context, authority RegisteredBinding, profile config.Profile) (CopilotController, error) {
	if runtime.launchErr != nil {
		return nil, runtime.launchErr
	}
	controller, err := runtime.fakeCopilotRuntime.Launch(ctx, authority, profile)
	return &diagnosticCopilotController{CopilotController: controller, initializeErr: runtime.initializeErr}, err
}

type diagnosticCopilotController struct {
	CopilotController
	initializeErr error
}

func (c *diagnosticCopilotController) ProcessID() int {
	return c.CopilotController.(interface{ ProcessID() int }).ProcessID()
}

func (controller *diagnosticCopilotController) Initialize(ctx context.Context) (acp.Capabilities, error) {
	if controller.initializeErr != nil {
		return acp.Capabilities{}, controller.initializeErr
	}
	return controller.CopilotController.Initialize(ctx)
}

func TestCopilotLaunchPreservesCauseAndFailureStep(t *testing.T) {
	for _, step := range []string{"start", "initialize"} {
		t.Run(step, func(t *testing.T) {
			manager, state, runtime := copilotManagerFixture(t)
			cause := errors.New("fixture native failure")
			diagnostic := &diagnosticCopilotRuntime{fakeCopilotRuntime: runtime}
			if step == "start" {
				diagnostic.launchErr = cause
			} else {
				diagnostic.initializeErr = cause
			}
			manager.copilotRuntime = diagnostic
			profile := manager.config.Profiles["copilot"]
			snapshot, err := encodeProfileSnapshot(profile, "")
			if err != nil {
				t.Fatal(err)
			}
			binding, _, _, err := state.CreateSpawn(context.Background(), store.SpawnRequest{CommandID: testCommand, InputDigest: testDigest("diagnostic-launch"), ProfileID: "copilot", AdapterID: profile.Adapter, AdapterVersion: managedAdapterVersion, SubjectNamespace: "copilot", ProfileSnapshot: snapshot})
			if err != nil {
				t.Fatal(err)
			}
			controller, _, err := manager.launchCopilot(context.Background(), &nativeAcquisition{manager: manager, commandID: testCommand, bindingID: binding.ID}, profile)
			if controller != nil {
				defer controller.Close(context.Background())
			}
			if !errors.Is(err, cause) || !strings.Contains(err.Error(), step+" Copilot ACP") {
				t.Fatalf("failure cause/step lost: %v", err)
			}
		})
	}
}

func TestCopilotSpawnSurfacesPrepareLaunchAndInitializeCauses(t *testing.T) {
	for _, step := range []string{"prepare", "launch", "initialize"} {
		t.Run(step, func(t *testing.T) {
			manager, _, runtime := copilotManagerFixture(t)
			cause := errors.New("fixture cause for " + step)
			diagnostic := &diagnosticCopilotRuntime{fakeCopilotRuntime: runtime}
			switch step {
			case "prepare":
				diagnostic.prepareErr = cause
			case "launch":
				diagnostic.launchErr = cause
			case "initialize":
				diagnostic.initializeErr = cause
			}
			manager.copilotRuntime = diagnostic
			outcome := manager.Spawn(context.Background(), SpawnRequest{
				CommandID: testCommand, InputDigest: testDigest("diagnostic-" + step),
				Input: operations.SpawnInput{HarnessID: "copilot", ProfileID: "copilot"},
			})
			wantTerminal := "failed"
			if step == "launch" {
				wantTerminal = "outcome_unknown"
			}
			if outcome.Terminal != wantTerminal || !strings.Contains(outcome.Summary, cause.Error()) {
				t.Fatalf("startup cause lost: %+v", outcome)
			}
			for _, bridge := range runtime.bridges {
				select {
				case <-bridge.Done():
				default:
					t.Fatal("startup failure retained an unclosed bridge")
				}
			}
			for _, controller := range runtime.controllers {
				if controller.newCalls != 0 || controller.prompts != 0 {
					t.Fatal("startup failure created a conversation or delivered native input")
				}
			}
		})
	}
}

func TestLocalCopilotPrepareKeepsMissingExecutableCause(t *testing.T) {
	root := t.TempDir()
	runtime := NewLocalCopilotRuntime(nil)
	profile := config.Profile{Adapter: config.CopilotAdapterID, Workspace: root, CopilotBinary: filepath.Join(root, "missing-copilot")}
	if _, err := runtime.Prepare(profile); !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), profile.CopilotBinary) {
		t.Fatalf("Copilot lookup cause lost: %v", err)
	}
	profile.CopilotBinary = executableFixture(t, root, "copilot")
	if _, err := runtime.Prepare(profile); !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "teamup-core") {
		t.Fatalf("selected core lookup cause lost: %v", err)
	}
}

func TestCopilotConfigAndLaunchValidateSameChoices(t *testing.T) {
	base := config.Profile{Adapter: config.CopilotAdapterID, Sandbox: "danger-full-access", ApprovalPolicy: "never"}
	for name, mutate := range map[string]func(*config.Profile){
		"native defaults": func(*config.Profile) {},
		"explicit pair":   func(p *config.Profile) { p.Model, p.ReasoningEffort = "fixture", "low" },
		"model only":      func(p *config.Profile) { p.Model = "fixture" },
		"effort only":     func(p *config.Profile) { p.ReasoningEffort = "low" },
		"narrow sandbox":  func(p *config.Profile) { p.Sandbox = "workspace-write" },
		"approval":        func(p *config.Profile) { p.ApprovalPolicy = "on-request" },
	} {
		t.Run(name, func(t *testing.T) {
			profile := base
			mutate(&profile)
			validateErr := (config.Document{FormatVersion: config.FormatVersion, StatePath: "/tmp/fixture.sqlite3", Profiles: map[string]config.Profile{"fixture": profile}}).Validate()
			_, launchErr := copilotArguments(profile)
			if (validateErr == nil) != (launchErr == nil) {
				t.Fatalf("config=%v launch=%v", validateErr, launchErr)
			}
		})
	}
}

func TestCopilotFailureSummaryFitsTerminalWireContract(t *testing.T) {
	value := copilotFailureSummary("launch Copilot worker", errors.New("fixture cause: "+strings.Repeat("界", 2000)+"\x00"))
	if len(value) > 1024 || !utf8.ValidString(value) || strings.ContainsRune(value, 0) || !strings.Contains(value, "fixture cause") {
		t.Fatalf("invalid diagnostic summary: %q", value)
	}
}
