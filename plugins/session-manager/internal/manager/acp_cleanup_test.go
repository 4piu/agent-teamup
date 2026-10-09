package manager

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/acp"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/copilotbridge"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/cursoracp"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

type startupCleanupFault struct {
	nativeFailure, bridgeFailure                           atomic.Bool
	initializeFailure, launchFailure, beforeClaim, process bool
	controller                                             acpNativeController
	bridge                                                 *startupCleanupBridge
	afterClose, initializeCheck                            func()
}

type startupCleanupCopilotController struct {
	CopilotController
	fault *startupCleanupFault
}

func (c *startupCleanupCopilotController) ProcessID() int {
	return c.CopilotController.(interface{ ProcessID() int }).ProcessID()
}

func (controller *startupCleanupCopilotController) Initialize(ctx context.Context) (acp.Capabilities, error) {
	if controller.fault.initializeCheck != nil {
		controller.fault.initializeCheck()
	}
	if controller.fault.initializeFailure {
		return acp.Capabilities{}, errors.New("fixture initialization failed")
	}
	return controller.CopilotController.Initialize(ctx)
}
func (controller *startupCleanupCopilotController) NewSession(ctx context.Context, cwd string, servers []acp.MCPServer) (acp.Session, error) {
	if controller.fault.beforeClaim {
		return acp.Session{}, &acp.ControllerError{Operation: "session/new", OutcomeUnknown: true, Message: "fixture response lost"}
	}
	return controller.CopilotController.NewSession(ctx, cwd, servers)
}
func (controller *startupCleanupCopilotController) Close(ctx context.Context) error {
	if controller.fault.nativeFailure.Load() {
		return errors.New("fixture native close refused " + strings.Repeat("x", 1100))
	}
	if controller.fault.afterClose != nil {
		controller.fault.afterClose()
	}
	return controller.CopilotController.Close(ctx)
}

type startupCleanupProcessController struct {
	*startupCleanupCopilotController
}

func (*startupCleanupProcessController) ProcessID() int { return 301 }

type startupCleanupCursorController struct {
	CursorController
	fault *startupCleanupFault
}

func (c *startupCleanupCursorController) ProcessID() int {
	return c.CursorController.(interface{ ProcessID() int }).ProcessID()
}

func (controller *startupCleanupCursorController) Initialize(ctx context.Context) (cursoracp.Capabilities, error) {
	if controller.fault.initializeCheck != nil {
		controller.fault.initializeCheck()
	}
	if controller.fault.initializeFailure {
		return cursoracp.Capabilities{}, errors.New("fixture initialization failed")
	}
	return controller.CursorController.Initialize(ctx)
}
func (controller *startupCleanupCursorController) Close(ctx context.Context) error {
	if controller.fault.nativeFailure.Load() {
		return errors.New("fixture native close refused")
	}
	if controller.fault.afterClose != nil {
		controller.fault.afterClose()
	}
	return controller.CursorController.Close(ctx)
}

type startupCleanupProcessCursorController struct {
	*startupCleanupCursorController
}

func (*startupCleanupProcessCursorController) ProcessID() int { return 301 }

type startupCleanupBridge struct {
	CopilotBridge
	fault  *startupCleanupFault
	closes atomic.Int32
}

func (*startupCleanupBridge) Bind(string, copilotbridge.PromptController) error {
	return errors.New("fixture pre-ready binding failed")
}
func (bridge *startupCleanupBridge) Close(ctx context.Context) error {
	bridge.closes.Add(1)
	if bridge.fault.bridgeFailure.Load() {
		return errors.New("fixture bridge close refused")
	}
	return bridge.CopilotBridge.Close(ctx)
}

type startupCleanupCopilotRuntime struct {
	CopilotRuntime
	fault *startupCleanupFault
}

func (runtime *startupCleanupCopilotRuntime) Launch(ctx context.Context, authority RegisteredBinding, profile config.Profile) (CopilotController, error) {
	if runtime.fault.launchFailure {
		return nil, errors.New("fixture launch failed")
	}
	controller, err := runtime.CopilotRuntime.Launch(ctx, authority, profile)
	wrapped := &startupCleanupCopilotController{controller, runtime.fault}
	var result CopilotController = wrapped
	if runtime.fault.process {
		result = &startupCleanupProcessController{wrapped}
	}
	runtime.fault.controller = result
	return result, err
}
func (runtime *startupCleanupCopilotRuntime) OpenBridge(ctx context.Context, profile config.Profile) (CopilotBridge, error) {
	bridge, err := runtime.CopilotRuntime.OpenBridge(ctx, profile)
	runtime.fault.bridge = &startupCleanupBridge{CopilotBridge: bridge, fault: runtime.fault}
	return runtime.fault.bridge, err
}

type startupCleanupCursorRuntime struct {
	CursorRuntime
	fault *startupCleanupFault
}

func (runtime *startupCleanupCursorRuntime) Launch(ctx context.Context, authority RegisteredBinding, profile config.Profile) (CursorController, error) {
	controller, err := runtime.CursorRuntime.Launch(ctx, authority, profile)
	wrapped := &startupCleanupCursorController{controller, runtime.fault}
	var result CursorController = wrapped
	if runtime.fault.process {
		result = &startupCleanupProcessCursorController{wrapped}
	}
	runtime.fault.controller = result
	return result, err
}
func (runtime *startupCleanupCursorRuntime) OpenBridge(ctx context.Context, profile config.Profile) (CopilotBridge, error) {
	bridge, err := runtime.CursorRuntime.OpenBridge(ctx, profile)
	runtime.fault.bridge = &startupCleanupBridge{CopilotBridge: bridge, fault: runtime.fault}
	return runtime.fault.bridge, err
}

type startupCleanupCandidateRuntime struct {
	CandidateACPRuntime
	fault *startupCleanupFault
}

func (runtime *startupCleanupCandidateRuntime) Launch(ctx context.Context, authority RegisteredBinding, profile config.Profile) (CopilotController, error) {
	controller, err := runtime.CandidateACPRuntime.Launch(ctx, authority, profile)
	wrapped := &startupCleanupCopilotController{controller, runtime.fault}
	var result CopilotController = wrapped
	if runtime.fault.process {
		result = &startupCleanupProcessController{wrapped}
	}
	runtime.fault.controller = result
	return result, err
}
func (runtime *startupCleanupCandidateRuntime) OpenBridge(ctx context.Context, profile config.Profile) (CopilotBridge, error) {
	bridge, err := runtime.CandidateACPRuntime.OpenBridge(ctx, profile)
	runtime.fault.bridge = &startupCleanupBridge{CopilotBridge: bridge, fault: runtime.fault}
	return runtime.fault.bridge, err
}

func startupCleanupRetained(manager *NativeManager, key string) (any, acpNativeController, CopilotBridge) {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	if control := manager.copilotControls[key]; control != nil {
		return control, control.controller, control.bridge
	}
	if control := manager.cursorControls[key]; control != nil {
		return control, control.controller, control.bridge
	}
	if control := manager.candidateControls[key]; control != nil {
		return control, control.controller, control.bridge
	}
	return nil, nil, nil
}

func TestACPStartupFailedCloseRetainsExactHandlesAndUnknownReceipt(t *testing.T) {
	for _, harness := range []string{"copilot", "cursor", "candidate"} {
		for _, operation := range []string{"spawn", "enroll", "acquire"} {
			t.Run(harness+"/"+operation, func(t *testing.T) {
				ctx := context.Background()
				var manager *NativeManager
				var state *store.Store
				var install func(*startupCleanupFault)
				profileID, sessionID := harness, copilotFixtureSession
				switch harness {
				case "copilot":
					var runtime *fakeCopilotRuntime
					manager, state, runtime = copilotManagerFixture(t)
					install = func(fault *startupCleanupFault) {
						manager.copilotRuntime = &startupCleanupCopilotRuntime{runtime, fault}
					}
				case "cursor":
					var runtime *fakeCursorRuntime
					manager, state, runtime = cursorManagerFixture(t)
					sessionID = cursorFixtureSession
					install = func(fault *startupCleanupFault) { manager.cursorRuntime = &startupCleanupCursorRuntime{runtime, fault} }
				default:
					var runtime *fakeCandidateACPRuntime
					manager, state, runtime = candidateACPManagerFixture(t, config.GrokAdapterID, true)
					install = func(fault *startupCleanupFault) {
						manager.candidateRuntimes[config.GrokAdapterID] = &startupCleanupCandidateRuntime{runtime, fault}
					}
				}
				var released store.PublicBinding
				if operation == "acquire" {
					created := successfulProjection(t, manager.Spawn(ctx, SpawnRequest{CommandID: "cmd_startup_seed", InputDigest: testDigest("seed"), Input: operations.SpawnInput{HarnessID: harness, ProfileID: profileID}}))
					released = successfulProjection(t, manager.Mutate(ctx, MutationRequest{CommandID: "cmd_startup_release", InputDigest: testDigest("release"), Operation: "controller.release", Input: operations.MutationInput{BindingID: created.BindingID, ExpectedRevision: created.Revision}}))
				}
				fault := &startupCleanupFault{}
				fault.nativeFailure.Store(true)
				install(fault)
				var outcome service.Outcome
				switch operation {
				case "spawn":
					outcome = manager.Spawn(ctx, SpawnRequest{CommandID: testCommand, InputDigest: testDigest("startup-spawn"), Input: operations.SpawnInput{HarnessID: harness, ProfileID: profileID}})
				case "enroll":
					outcome = manager.Enroll(ctx, EnrollRequest{CommandID: testCommand, InputDigest: testDigest("startup-enroll"), Input: operations.EnrollInput{HarnessID: harness, ProfileID: profileID, NativeConversationID: sessionID}})
				default:
					outcome = manager.Mutate(ctx, MutationRequest{CommandID: testCommand, InputDigest: testDigest("startup-acquire"), Operation: "controller.acquire", Input: operations.MutationInput{BindingID: released.BindingID, ExpectedRevision: released.Revision}})
				}
				journal, found, err := state.Journal(ctx, testCommand)
				if operation == "enroll" && !found {
					reservation, exists, reserveErr := state.BindingReservation(ctx, testCommand)
					if err != nil || found || reserveErr != nil || !exists || reservation.State != "launch_unresolved" || reservation.TerminalSummary != outcome.Summary || !reservation.ReportPending {
						t.Fatalf("pre-journal cleanup: %+v journal=%+v err=%v", reservation, journal, errors.Join(err, reserveErr))
					}
					retained, controller, bridge := startupCleanupRetained(manager, testCommand)
					if retained == nil || controller != fault.controller || bridge != fault.bridge {
						t.Fatal("pre-journal handles lost")
					}
					if err := manager.CloseOwned(ctx); err == nil {
						t.Fatal("failed cleanup claimed success")
					}
					fault.nativeFailure.Store(false)
					if err := manager.CloseOwned(ctx); err != nil {
						t.Fatal(err)
					}
					if manager.owners.(*fakeControlOwnerClient).releaseCount() != 0 {
						t.Fatal("pre-journal cleanup released a nonexistent owner")
					}
					return
				}
				if outcome.Terminal != "outcome_unknown" || outcome.Code != "state_unknown" || !strings.Contains(outcome.Summary, "native close refused") || len(outcome.Summary) > 1024 || err != nil || !found || journal.Terminal != outcome.Terminal || journal.FailureSummary != outcome.Summary {
					t.Fatalf("cleanup receipt=%+v journal=%+v found=%t err=%v", outcome, journal, found, err)
				}
				binding, err := state.Get(ctx, journal.BindingID)
				if err != nil || binding.ControllerState != "unknown" || binding.TurnState != "unknown" || binding.NativeLocator != sessionID || binding.ControlOwner == nil || binding.ControlOwner.ControlMode != "managed" || binding.PendingOwnerRelease != nil {
					t.Fatalf("unconfirmed cleanup lost identity or ownership: %+v err=%v", binding, err)
				}
				retained, controller, bridge := startupCleanupRetained(manager, binding.ID)
				if retained == nil || controller != fault.controller || bridge != fault.bridge || fault.bridge.closes.Load() != 0 {
					t.Fatal("pre-ready cleanup dropped or closed handles before native exit proof")
				}
				if err := manager.CloseOwned(ctx); err == nil {
					t.Fatal("explicit failed cleanup claimed success")
				}
				still, _, _ := startupCleanupRetained(manager, binding.ID)
				if still != retained {
					t.Fatal("explicit failed cleanup replaced or lost the captured handle")
				}
				fault.nativeFailure.Store(false)
				if err := manager.CloseOwned(ctx); err != nil {
					t.Fatal(err)
				}
				if remaining, _, _ := startupCleanupRetained(manager, binding.ID); remaining != nil || !channelClosed(fault.controller.Done()) {
					t.Fatal("verified explicit cleanup retained a native handle")
				}
				owners := manager.owners.(*fakeControlOwnerClient)
				wantReleases := 1
				if operation == "acquire" {
					wantReleases++
				}
				if owners.releaseCalls != wantReleases {
					t.Fatalf("handbacks=%d want=%d", owners.releaseCalls, wantReleases)
				}
			})
		}
	}
}

func TestACPStartupPreOwnerGroupProofRetainsController(t *testing.T) {
	ctx := context.Background()
	manager, state, runtime := copilotManagerFixture(t)
	manager.processObserver = processObserverFixture(t)
	var groupExists atomic.Bool
	groupExists.Store(true)
	manager.processObserver.GroupExists = func(int) (bool, error) { return groupExists.Load(), nil }
	fault := &startupCleanupFault{beforeClaim: true, process: true}
	fault.afterClose = func() { _ = os.Remove(filepath.Join(manager.processObserver.ProcRoot, "301", "stat")) }
	manager.copilotRuntime = &startupCleanupCopilotRuntime{runtime, fault}
	outcome := manager.Spawn(ctx, SpawnRequest{CommandID: testCommand, InputDigest: testDigest("pre-owner-group"), Input: operations.SpawnInput{HarnessID: "copilot", ProfileID: "copilot"}})
	binding, err := state.GetByOrigin(ctx, testCommand)
	if err != nil || outcome.Terminal != "outcome_unknown" || !strings.Contains(outcome.Summary, "process group") || binding.ControlOwner != nil || binding.ControllerState != "unknown" {
		t.Fatalf("pre-owner cleanup=%+v binding=%+v err=%v", outcome, binding, err)
	}
	retained, _, _ := startupCleanupRetained(manager, binding.ID)
	record, found, err := state.NativeProcess(ctx, binding.ID)
	if err != nil || !found || record.Exited || retained == nil || fault.bridge.closes.Load() != 0 {
		t.Fatalf("unproved group record=%+v retained=%v err=%v", record, retained, err)
	}
	if err := manager.CloseOwned(ctx); err == nil {
		t.Fatal("surviving pre-owner group accepted as exited")
	}
	if still, _, _ := startupCleanupRetained(manager, binding.ID); still != retained {
		t.Fatal("surviving group handle lost")
	}
	groupExists.Store(false)
	if err := manager.CloseOwned(ctx); err != nil {
		t.Fatal(err)
	}
	record, _, err = state.NativeProcess(ctx, binding.ID)
	if err != nil || !record.Exited {
		t.Fatalf("verified pre-owner exit=%+v err=%v", record, err)
	}
	if manager.owners.(*fakeControlOwnerClient).releaseCalls != 0 {
		t.Fatal("pre-owner cleanup invented a room owner")
	}
}

func TestACPStartupInitializationFailureRetainsPrebindingHandle(t *testing.T) {
	ctx := context.Background()
	manager, state, runtime := copilotManagerFixture(t)
	fault := &startupCleanupFault{initializeFailure: true}
	fault.nativeFailure.Store(true)
	manager.copilotRuntime = &startupCleanupCopilotRuntime{runtime, fault}
	outcome := manager.Enroll(ctx, EnrollRequest{CommandID: testCommand, InputDigest: testDigest("init-failure"), Input: operations.EnrollInput{HarnessID: "copilot", ProfileID: "copilot", NativeConversationID: copilotFixtureSession}})
	if outcome.Terminal != "outcome_unknown" || !strings.Contains(outcome.Summary, "native close refused") {
		t.Fatalf("initialization cleanup=%+v", outcome)
	}
	if _, found, err := state.Journal(ctx, testCommand); err != nil || found {
		t.Fatalf("prebinding cleanup invented reservation: found=%t err=%v", found, err)
	}
	retained, controller, bridge := startupCleanupRetained(manager, testCommand)
	if retained == nil || controller != fault.controller || bridge != nil {
		t.Fatal("prebinding controller lost or bridge invented")
	}
	if err := manager.CloseOwned(ctx); err == nil {
		t.Fatal("failed prebinding cleanup claimed success")
	}
	if still, _, _ := startupCleanupRetained(manager, testCommand); still != retained {
		t.Fatal("prebinding handle dropped on retry")
	}
	fault.nativeFailure.Store(false)
	if err := manager.CloseOwned(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestACPStartupLaunchFailureRetainsBridgeOnlyHandle(t *testing.T) {
	ctx := context.Background()
	manager, state, runtime := copilotManagerFixture(t)
	fault := &startupCleanupFault{launchFailure: true}
	fault.bridgeFailure.Store(true)
	manager.copilotRuntime = &startupCleanupCopilotRuntime{runtime, fault}
	outcome := manager.Spawn(ctx, SpawnRequest{CommandID: testCommand, InputDigest: testDigest("launch-bridge-failure"), Input: operations.SpawnInput{HarnessID: "copilot", ProfileID: "copilot"}})
	binding, err := state.GetByOrigin(ctx, testCommand)
	if err != nil || outcome.Terminal != "outcome_unknown" || !strings.Contains(outcome.Summary, "bridge close refused") {
		t.Fatalf("bridge-only cleanup=%+v binding=%+v err=%v", outcome, binding, err)
	}
	retained, controller, bridge := startupCleanupRetained(manager, binding.ID)
	if retained == nil || controller != nil || bridge != fault.bridge {
		t.Fatal("bridge-only cleanup lost its handle")
	}
	if err := manager.CloseOwned(ctx); err == nil {
		t.Fatal("bridge-only cleanup ignored failure")
	}
	if still, _, _ := startupCleanupRetained(manager, binding.ID); still != retained {
		t.Fatal("bridge-only cleanup dropped retry handle")
	}
	fault.bridgeFailure.Store(false)
	if err := manager.CloseOwned(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestACPStartupBridgeFailureAfterNativeExitRetainsHandle(t *testing.T) {
	ctx := context.Background()
	manager, state, runtime := copilotManagerFixture(t)
	fault := &startupCleanupFault{}
	fault.bridgeFailure.Store(true)
	manager.copilotRuntime = &startupCleanupCopilotRuntime{runtime, fault}
	outcome := manager.Spawn(ctx, SpawnRequest{CommandID: testCommand, InputDigest: testDigest("bridge-after-native-exit"), Input: operations.SpawnInput{HarnessID: "copilot", ProfileID: "copilot"}})
	binding, err := state.GetByOrigin(ctx, testCommand)
	if err != nil || outcome.Terminal != "outcome_unknown" || !strings.Contains(outcome.Summary, "bridge close refused") || binding.ControllerState != "unknown" || binding.ControlOwner == nil || binding.ControlOwner.ControlMode != "managed" {
		t.Fatalf("bridge-after-exit cleanup=%+v binding=%+v err=%v", outcome, binding, err)
	}
	retained, controller, bridge := startupCleanupRetained(manager, binding.ID)
	if retained == nil || controller != fault.controller || bridge != fault.bridge || !channelClosed(controller.Done()) {
		t.Fatal("verified native exit dropped a bridge with failed cleanup")
	}
	if err := manager.CloseOwned(ctx); err == nil {
		t.Fatal("failed bridge retry claimed success")
	}
	if still, _, _ := startupCleanupRetained(manager, binding.ID); still != retained {
		t.Fatal("failed bridge retry dropped its handle")
	}
	fault.bridgeFailure.Store(false)
	if err := manager.CloseOwned(ctx); err != nil {
		t.Fatal(err)
	}
	if manager.owners.(*fakeControlOwnerClient).releaseCalls != 1 {
		t.Fatal("bridge retry repeated native ownership handback")
	}
}

func TestNativeAcquisitionUnavailableJournalStillStopsWithoutHandback(t *testing.T) {
	manager, _, _ := nativeManagerFixture(t)
	controller := &fakeCopilotController{done: make(chan struct{})}
	acquisition := nativeAcquisition{manager: manager, commandID: "cmd_missing", bindingID: "binding_missing"}
	if err := acquisition.close(controller); err == nil || !strings.Contains(err.Error(), "acquisition evidence") {
		t.Fatalf("missing correlation error=%v", err)
	}
	if !channelClosed(controller.Done()) || acquisition.exit.verified || manager.owners.(*fakeControlOwnerClient).releaseCalls != 0 {
		t.Fatal("missing journal prevented stopping or invented proof/handback")
	}
	control := &managedCopilotControl{controller: controller, exit: &acquisition.exit}
	manager.copilotControls[acquisition.bindingID] = control
	for retry := 0; retry < 2; retry++ {
		if err := manager.CloseOwned(context.Background()); err == nil || !strings.Contains(err.Error(), "correlation") {
			t.Fatalf("retry %d invented missing correlation: %v", retry, err)
		}
		if retained, _, _ := startupCleanupRetained(manager, acquisition.bindingID); retained != control || acquisition.exit.verified {
			t.Fatalf("retry %d lost unresolved proof/handle", retry)
		}
	}
}

func startupCleanupProcessFixture(t *testing.T, harness string, fault *startupCleanupFault) (*NativeManager, *store.Store, string, string) {
	t.Helper()
	var manager *NativeManager
	var state *store.Store
	profileID, sessionID := harness, copilotFixtureSession
	switch harness {
	case "copilot":
		var runtime *fakeCopilotRuntime
		manager, state, runtime = copilotManagerFixture(t)
		manager.copilotRuntime = &startupCleanupCopilotRuntime{runtime, fault}
	case "cursor":
		var runtime *fakeCursorRuntime
		manager, state, runtime = cursorManagerFixture(t)
		manager.cursorRuntime = &startupCleanupCursorRuntime{runtime, fault}
		sessionID = cursorFixtureSession
	default:
		var runtime *fakeCandidateACPRuntime
		manager, state, runtime = candidateACPManagerFixture(t, config.GrokAdapterID, true)
		manager.candidateRuntimes[config.GrokAdapterID] = &startupCleanupCandidateRuntime{runtime, fault}
	}
	manager.processObserver = processObserverFixture(t)
	return manager, state, profileID, sessionID
}

func TestACPLaunchCapturesExactProcessBeforeInitializeAndReusesIdentity(t *testing.T) {
	for _, harness := range []string{"copilot", "cursor", "candidate"} {
		t.Run(harness, func(t *testing.T) {
			ctx := context.Background()
			fault := &startupCleanupFault{process: true}
			manager, state, profileID, _ := startupCleanupProcessFixture(t, harness, fault)
			acquisition := nativeAcquisition{manager: manager, commandID: testCommand}
			fault.initializeCheck = func() {
				acquisition.exit.mu.Lock()
				captured, identity, err := acquisition.exit.processCaptureAttempted, acquisition.exit.processIdentity, acquisition.exit.processCaptureError
				acquisition.exit.mu.Unlock()
				if !captured || err != nil || identity.PID != 301 || identity.StartTicks != 900 {
					t.Fatalf("Initialize preceded process capture: captured=%t identity=%+v err=%v", captured, identity, err)
				}
				// A later PID observation must not replace the original identity.
				writeControllerStat(t, manager.processObserver, 901)
			}
			profile := manager.config.Profiles[profileID]
			snapshot, err := encodeProfileSnapshot(profile, "")
			if err != nil {
				t.Fatal(err)
			}
			binding, _, _, err := state.CreateSpawn(ctx, store.SpawnRequest{CommandID: testCommand, InputDigest: testDigest("capture-reuse"), ProfileID: profileID, AdapterID: profile.Adapter, AdapterVersion: managedAdapterVersion, SubjectNamespace: harness, ProfileSnapshot: snapshot})
			if err != nil {
				t.Fatal(err)
			}
			acquisition.bindingID = binding.ID
			switch harness {
			case "copilot":
				_, _, err = manager.launchCopilot(ctx, &acquisition, profile)
			case "cursor":
				_, _, err = manager.launchCursor(ctx, &acquisition, profile)
			default:
				_, _, err = manager.launchCandidateACP(ctx, &acquisition, profile, manager.candidateRuntimes[config.GrokAdapterID])
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := acquisition.recordProcess(ctx, binding.ID, fault.controller); err != nil {
				t.Fatal(err)
			}
			record, found, err := state.NativeProcess(ctx, binding.ID)
			if err != nil || !found || record.Identity.StartTicks != 900 {
				t.Fatalf("durable record borrowed later PID identity: record=%+v err=%v", record, err)
			}
			if err := acquisition.close(fault.controller); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestACPPrebindingCleanupRequiresCapturedGroupAbsence(t *testing.T) {
	for _, harness := range []string{"copilot", "cursor", "candidate"} {
		t.Run(harness, func(t *testing.T) {
			ctx := context.Background()
			fault := &startupCleanupFault{process: true, initializeFailure: true}
			manager, state, profileID, sessionID := startupCleanupProcessFixture(t, harness, fault)
			var groupExists atomic.Bool
			groupExists.Store(true)
			manager.processObserver.GroupExists = func(int) (bool, error) { return groupExists.Load(), nil }
			fault.afterClose = func() { _ = os.Remove(filepath.Join(manager.processObserver.ProcRoot, "301", "stat")) }
			outcome := manager.Enroll(ctx, EnrollRequest{CommandID: testCommand, InputDigest: testDigest("prebinding-group"), Input: operations.EnrollInput{HarnessID: harness, ProfileID: profileID, NativeConversationID: sessionID}})
			if outcome.Terminal != "outcome_unknown" || !strings.Contains(outcome.Summary, "process group") || !channelClosed(fault.controller.Done()) {
				t.Fatalf("leader-only cleanup=%+v", outcome)
			}
			if _, found, err := state.Journal(ctx, testCommand); err != nil || found {
				t.Fatalf("prebinding group invented journal: found=%t err=%v", found, err)
			}
			retained, controller, bridge := startupCleanupRetained(manager, testCommand)
			if retained == nil || controller != fault.controller || bridge != nil {
				t.Fatal("prebinding group handles lost")
			}
			if err := manager.CloseOwned(ctx); err == nil {
				t.Fatal("leader Done bypassed surviving group on retry")
			}
			if still, _, _ := startupCleanupRetained(manager, testCommand); still != retained {
				t.Fatal("prebinding group retry dropped exact handle")
			}
			groupExists.Store(false)
			if err := manager.CloseOwned(ctx); err != nil {
				t.Fatal(err)
			}
			if still, _, _ := startupCleanupRetained(manager, testCommand); still != nil {
				t.Fatal("verified group cleanup left a retained handle")
			}
			if manager.owners.(*fakeControlOwnerClient).releaseCalls != 0 {
				t.Fatal("prebinding cleanup invented ownership handback")
			}
		})
	}
}

func TestACPPrebindingCaptureFailureRemainsUnverifiedAfterClose(t *testing.T) {
	for _, harness := range []string{"copilot", "cursor", "candidate"} {
		t.Run(harness, func(t *testing.T) {
			ctx := context.Background()
			fault := &startupCleanupFault{process: true}
			manager, state, profileID, sessionID := startupCleanupProcessFixture(t, harness, fault)
			if err := os.Remove(filepath.Join(manager.processObserver.ProcRoot, "301", "stat")); err != nil {
				t.Fatal(err)
			}
			var initialized atomic.Bool
			fault.initializeCheck = func() { initialized.Store(true) }
			outcome := manager.Enroll(ctx, EnrollRequest{CommandID: testCommand, InputDigest: testDigest("capture-failure"), Input: operations.EnrollInput{HarnessID: harness, ProfileID: profileID, NativeConversationID: sessionID}})
			if outcome.Terminal != "outcome_unknown" || !strings.Contains(outcome.Summary, "capture native controller") || initialized.Load() || !channelClosed(fault.controller.Done()) {
				t.Fatalf("capture failure ignored or prevented Close: outcome=%+v initialized=%t", outcome, initialized.Load())
			}
			retained, _, _ := startupCleanupRetained(manager, testCommand)
			if retained == nil {
				t.Fatal("capture failure dropped controller")
			}
			// New bytes at the old PID are not evidence about this acquisition.
			writeControllerStat(t, manager.processObserver, 901)
			for retry := 0; retry < 2; retry++ {
				if err := manager.CloseOwned(ctx); err == nil || !strings.Contains(err.Error(), "capture native controller") {
					t.Fatalf("retry %d fabricated capture proof: %v", retry, err)
				}
				if still, _, _ := startupCleanupRetained(manager, testCommand); still != retained {
					t.Fatal("capture failure retry dropped exact handle")
				}
			}
			if _, found, err := state.Journal(ctx, testCommand); err != nil || found {
				t.Fatalf("capture failure invented journal: found=%t err=%v", found, err)
			}
		})
	}
}
