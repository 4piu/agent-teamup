package manager

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codexdriver"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

type statusDriverController struct{ *fakeNativeController }

func (statusDriverController) StartTurn(context.Context, string, string, string) (codex.Turn, error) {
	return codex.Turn{}, errors.New("status-only fixture")
}

func TestDefaultCodexObserverTracksOwnedTurnStartAndCompletion(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	created := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("default-observer"),
		Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	controller := runtime.controllers[0]
	waitForCodexObserver(t, controller)

	controller.mu.Lock()
	controller.readStatus = "active"
	controller.mu.Unlock()
	controller.emitNotification("turn/started", map[string]any{"threadId": nativeThread, "turn": map[string]any{"id": nativeTurn, "status": "inProgress"}})
	working := waitForStoredBinding(t, state, created.BindingID, func(binding store.Binding) bool {
		return binding.Revision > created.Revision && binding.TurnState == "working"
	})
	if working.AvailabilityCode != "busy" {
		t.Fatalf("owned turn start was not projected busy: %+v", working)
	}

	controller.mu.Lock()
	controller.readStatus = "idle"
	controller.mu.Unlock()
	controller.emitNotification("turn/completed", map[string]any{"threadId": nativeThread, "turn": map[string]any{"id": nativeTurn, "status": "completed"}})
	idle := waitForStoredBinding(t, state, created.BindingID, func(binding store.Binding) bool {
		return binding.Revision > working.Revision && binding.TurnState == "idle"
	})
	if idle.AvailabilityCode != "ready" {
		t.Fatalf("owned turn completion was not projected ready: %+v", idle)
	}
}

func TestCodexOpenTurnLatchOverridesIdleReadAndIgnoresOtherCompletion(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	created := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("open-turn-latch"),
		Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	controller := runtime.controllers[0]
	waitForCodexObserver(t, controller)
	controller.mu.Lock()
	controller.readStatus = "idle"
	controller.mu.Unlock()
	controller.emitNotification("turn/started", map[string]any{"threadId": nativeThread, "turn": map[string]any{"id": nativeTurn, "status": "inProgress"}})
	working := waitForStoredBinding(t, state, created.BindingID, func(binding store.Binding) bool {
		return binding.Revision > created.Revision && binding.TurnState == "working"
	})

	waits := codexObserverWaits(controller)
	controller.emitNotification("turn/completed", map[string]any{"threadId": nativeThread, "turn": map[string]any{"id": "turn_stale", "status": "completed"}})
	waitForCodexObserverWaits(t, controller, waits+1)
	stillWorking, err := state.Get(authorizedContext(), created.BindingID)
	if err != nil || stillWorking.TurnState != "working" {
		t.Fatalf("another turn cleared the latch: binding=%+v err=%v", stillWorking, err)
	}

	controller.emitNotification("turn/completed", map[string]any{"threadId": nativeThread, "turn": map[string]any{"id": nativeTurn, "status": "completed"}})
	idle := waitForStoredBinding(t, state, created.BindingID, func(binding store.Binding) bool {
		return binding.Revision > working.Revision && binding.TurnState == "idle"
	})
	if idle.AvailabilityCode != "ready" {
		t.Fatalf("matching completion did not clear the latch: %+v", idle)
	}
}

func TestCodexActivityRebuildUsesPagedHistoryBeforePublishingIdle(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	created := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("activity-history-rebuild"),
		Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	controller := runtime.controllers[0]
	waitForCodexObserver(t, controller)
	manager.mu.Lock()
	control := manager.controls[created.BindingID]
	manager.mu.Unlock()
	controller.mu.Lock()
	controller.readStatus = "idle"
	controller.readTurns = []codex.Turn{{ID: nativeTurn, Status: "inProgress"}}
	controller.listTurns = []codex.NativeTurn{{ID: nativeTurn, Status: "completed"}}
	controller.mu.Unlock()
	control.mu.Lock()
	control.activityRebuilt = false
	control.openTurnID = ""
	control.mu.Unlock()
	if !manager.reconcileCodexUnknown(created.BindingID, control) || !manager.reconcileCodexAuthoritativeRead(created.BindingID, control) {
		t.Fatal("activity rebuild did not store")
	}
	working, err := state.Get(authorizedContext(), created.BindingID)
	if err != nil || working.TurnState != "working" {
		t.Fatalf("open rollout turn did not rebuild busy: binding=%+v err=%v", working, err)
	}
}

func TestCodexOpenLatchPublishesBusyWhileDriverStatusStaysIdle(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	created := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("in-progress-native-truth"),
		Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	controller := runtime.controllers[0]
	waitForCodexObserver(t, controller)
	controller.mu.Lock()
	controller.readStatus = "idle"
	controller.readTurns = []codex.Turn{}
	controller.mu.Unlock()
	controller.emitNotification("turn/started", map[string]any{"threadId": nativeThread, "turn": map[string]any{"id": nativeTurn, "status": "inProgress"}})
	published := waitForStoredBinding(t, state, created.BindingID, func(binding store.Binding) bool {
		return binding.TurnState == "working" && binding.AvailabilityCode == "busy"
	})
	driver, err := codexdriver.New(created.BindingID, statusDriverController{controller})
	if err != nil {
		t.Fatal(err)
	}
	native := driver.Execute(authorizedContext(), codexdriver.Request{Version: codexdriver.ProtocolVersion, MethodID: codexdriver.StatusMethodID,
		BindingID: created.BindingID, NativeThreadID: nativeThread})
	if native.Outcome != "succeeded" || native.Status != "idle" {
		t.Fatalf("driver status changed by publication overlay: %+v", native)
	}
	if published.TurnState != "working" {
		t.Fatalf("published state=%+v", published)
	}
}

func TestCodexActivityRebuildRequiresReadableCompletedRolloutForIdle(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	created := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("activity-history-table"),
		Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	controller := runtime.controllers[0]
	waitForCodexObserver(t, controller)
	manager.mu.Lock()
	control := manager.controls[created.BindingID]
	manager.mu.Unlock()
	rebuild := func(turns []codex.NativeTurn, historyErr error) store.Binding {
		t.Helper()
		controller.mu.Lock()
		controller.readStatus = "idle"
		controller.readTurns = []codex.Turn{}
		controller.listTurns = turns
		controller.listTurnsErr = historyErr
		controller.mu.Unlock()
		control.mu.Lock()
		control.activityRebuilt = false
		control.openTurnID = ""
		control.activityEpoch++
		control.mu.Unlock()
		if !manager.reconcileCodexUnknown(created.BindingID, control) || !manager.reconcileCodexAuthoritativeRead(created.BindingID, control) {
			t.Fatal("activity rebuild did not store")
		}
		binding, err := state.Get(authorizedContext(), created.BindingID)
		if err != nil {
			t.Fatal(err)
		}
		return binding
	}
	if got := rebuild(nil, errors.New("rollout unreadable")); got.TurnState != "unknown" {
		t.Fatalf("unreadable rollout published %q, want unknown", got.TurnState)
	}
	if got := rebuild(nil, nil); got.TurnState != "idle" {
		t.Fatalf("readable empty rollout published %q, want idle", got.TurnState)
	}
	if got := rebuild([]codex.NativeTurn{{ID: nativeTurn, Status: "completed"}}, nil); got.TurnState != "idle" {
		t.Fatalf("completed rollout published %q, want idle", got.TurnState)
	}
}

func TestSecondDifferentCodexTurnStartInvalidatesBeforeRebuild(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	created := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("second-start"),
		Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	controller := runtime.controllers[0]
	waitForCodexObserver(t, controller)
	controller.mu.Lock()
	controller.readStatus = "idle"
	controller.mu.Unlock()
	controller.emitNotification("turn/started", map[string]any{"threadId": nativeThread, "turn": map[string]any{"id": nativeTurn, "status": "inProgress"}})
	working := waitForStoredBinding(t, state, created.BindingID, func(binding store.Binding) bool { return binding.TurnState == "working" })

	second := "00000000-0000-7000-8000-000000000099"
	readStarted, releaseRead := make(chan struct{}), make(chan struct{})
	controller.mu.Lock()
	controller.readTurns = []codex.Turn{}
	controller.listTurns = []codex.NativeTurn{{ID: second, Status: "inProgress"}}
	controller.afterRead = func() { close(readStarted); <-releaseRead }
	controller.mu.Unlock()
	controller.emitNotification("turn/started", map[string]any{"threadId": nativeThread, "turn": map[string]any{"id": second, "status": "inProgress"}})
	select {
	case <-readStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("conflicting start did not begin rebuild")
	}
	unknown, err := state.Get(authorizedContext(), created.BindingID)
	if err != nil || unknown.Revision <= working.Revision || unknown.TurnState != "unknown" {
		t.Fatalf("conflicting start was not linearized as unknown: %+v err=%v", unknown, err)
	}
	close(releaseRead)
	waitForStoredBinding(t, state, created.BindingID, func(binding store.Binding) bool {
		return binding.Revision > unknown.Revision && binding.TurnState == "working"
	})
}

func TestHeldIdleRebuildCannotOverwriteNewerTurnStart(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	created := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("held-rebuild-start-race"),
		Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	controller := runtime.controllers[0]
	waitForCodexObserver(t, controller)
	manager.mu.Lock()
	control := manager.controls[created.BindingID]
	manager.mu.Unlock()
	readStarted, releaseRead := make(chan struct{}), make(chan struct{})
	controller.mu.Lock()
	controller.readStatus = "idle"
	controller.readTurns = []codex.Turn{}
	controller.listTurns = []codex.NativeTurn{{ID: nativeTurn, Status: "completed"}}
	controller.afterRead = func() { close(readStarted); <-releaseRead }
	controller.mu.Unlock()
	control.mu.Lock()
	control.activityRebuilt = false
	control.openTurnID = ""
	control.activityEpoch++
	control.mu.Unlock()
	if !manager.reconcileCodexUnknown(created.BindingID, control) {
		t.Fatal("could not enter unknown before rebuild")
	}
	done := make(chan bool, 1)
	go func() { done <- manager.reconcileCodexAuthoritativeRead(created.BindingID, control) }()
	select {
	case <-readStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("rebuild read did not block")
	}
	controller.emitNotification("turn/started", map[string]any{"threadId": nativeThread, "turn": map[string]any{"id": nativeTurn, "status": "inProgress"}})
	close(releaseRead)
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("stale rebuild stopped the retained observer")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stale rebuild did not return")
	}
	working := waitForStoredBinding(t, state, created.BindingID, func(binding store.Binding) bool { return binding.TurnState == "working" })
	if working.AvailabilityCode != "busy" {
		t.Fatalf("newer start did not win the held rebuild: %+v", working)
	}
}

func TestCodexGapPersistsUnknownBeforeHeldRebuild(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	created := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("gap-before-rebuild"),
		Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	controller := runtime.controllers[0]
	waitForCodexObserver(t, controller)
	readStarted, releaseRead := make(chan struct{}), make(chan struct{})
	controller.mu.Lock()
	controller.readStatus = "idle"
	controller.listTurns = []codex.NativeTurn{{ID: nativeTurn, Status: "completed"}}
	controller.afterRead = func() { close(readStarted); <-releaseRead }
	controller.mu.Unlock()
	controller.mu.Lock()
	controller.notificationSeq += 2
	controller.notifications = append(controller.notifications, codex.Notification{Sequence: controller.notificationSeq, Method: "thread/status/changed", Params: []byte(`{"threadId":"` + nativeThread + `"}`)})
	if controller.notify != nil {
		close(controller.notify)
		controller.notify = make(chan struct{})
	}
	controller.mu.Unlock()
	select {
	case <-readStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("gap rebuild did not start")
	}
	unknown, err := state.Get(authorizedContext(), created.BindingID)
	if err != nil || unknown.Revision <= created.Revision || unknown.TurnState != "unknown" || unknown.AvailabilityCode != "unknown" {
		t.Fatalf("gap did not persist unknown before rebuild: binding=%+v err=%v", unknown, err)
	}
	close(releaseRead)
	waitForStoredBinding(t, state, created.BindingID, func(binding store.Binding) bool {
		return binding.Revision > unknown.Revision && binding.TurnState == "idle"
	})
}

func TestCodexRestartRebuildsBusyForLongRunningTurn(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	created := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("restart-long-turn"),
		Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	controller := runtime.controllers[0]
	waitForCodexObserver(t, controller)
	manager.mu.Lock()
	previous := manager.controls[created.BindingID]
	manager.mu.Unlock()
	if !manager.reconcileCodexUnknown(created.BindingID, previous) {
		t.Fatal("restart could not persist recovered unknown")
	}
	unknown, _ := state.Get(authorizedContext(), created.BindingID)
	profile := controller.profile
	restartedController := &fakeNativeController{profile: profile, readStatus: "idle", readTurns: []codex.Turn{},
		listTurns: []codex.NativeTurn{{ID: nativeTurn, Status: "inProgress"}}}
	restarted := newManagedControl(profile, nativeThread, nativeAccount, restartedController, previous.plane, previous.owner, previous.exit)
	manager.retainControl(created.BindingID, restarted)
	working := waitForStoredBinding(t, state, created.BindingID, func(binding store.Binding) bool {
		return binding.Revision > unknown.Revision && binding.TurnState == "working"
	})
	if working.Revision != unknown.Revision+1 || working.AvailabilityCode != "busy" {
		t.Fatalf("restart did not recover long turn: unknown=%+v working=%+v", unknown, working)
	}
}

func TestCodexRevisionConflictRereadsLatchedTurnAfterConfigure(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	created := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("revision-retry"),
		Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	controller := runtime.controllers[0]
	waitForCodexObserver(t, controller)
	readStarted, releaseRead := make(chan struct{}), make(chan struct{})
	controller.mu.Lock()
	controller.readStatus = "idle"
	controller.afterRead = func() { close(readStarted); <-releaseRead }
	controller.mu.Unlock()
	controller.emitNotification("turn/started", map[string]any{"threadId": nativeThread, "turn": map[string]any{"id": nativeTurn, "status": "inProgress"}})
	select {
	case <-readStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("turn-started read did not block")
	}
	current, _ := state.Get(authorizedContext(), created.BindingID)
	model := "fixture-model"
	configured := manager.Configure(authorizedContext(), ConfigureRequest{
		CommandID: "cmd_revision_retry", InputDigest: testDigest("revision-retry-configure"),
		Input: operations.ConfigureInput{BindingID: created.BindingID, ExpectedRevision: current.Revision, Model: &model},
	})
	if configured.Terminal != "succeeded" {
		t.Fatalf("configure=%+v", configured)
	}
	configuredBinding := successfulProjection(t, configured)
	close(releaseRead)
	working := waitForStoredBinding(t, state, created.BindingID, func(binding store.Binding) bool {
		return binding.Revision > configuredBinding.Revision && binding.TurnState == "working"
	})
	if working.AvailabilityCode != "busy" {
		t.Fatalf("latched turn after revision retry=%+v", working)
	}
}

func TestSubmittedUnknownStopSpanningReadCannotPersistStaleActivity(t *testing.T) {
	_, state, controller, _, pausing := pausingCodexTask(t)
	baselineWaits := codexObserverWaits(controller)
	type completion struct {
		binding store.Binding
		err     error
	}
	completed := make(chan completion, 1)
	controller.mu.Lock()
	controller.readStatus = "active"
	controller.afterRead = func() {
		request := store.MutationRequest{
			CommandID: "cmd_stop_observation_unknown", InputDigest: testDigest("stop-observation-unknown"),
			BindingID: pausing.BindingID, Operation: "controller.stop-task", ExpectedRevision: pausing.Revision,
		}
		_, _, _, err := state.ReserveStopTask(authorizedContext(), request)
		if err == nil {
			err = state.PinStopTask(authorizedContext(), request.CommandID, nativeTurn)
		}
		if err == nil {
			err = state.MarkStopTaskSubmitted(authorizedContext(), request.CommandID)
		}
		controller.mu.Lock()
		controller.readStatus = "idle"
		controller.mu.Unlock()
		var terminal store.Binding
		if err == nil {
			terminal, err = state.CompleteStopTask(authorizedContext(), request.CommandID, "outcome_unknown", "state_unknown", "fixture response lost")
		}
		controller.emitNotification("turn/completed", map[string]any{"threadId": nativeThread, "turn": map[string]any{"id": nativeTurn, "status": "completed"}})
		completed <- completion{binding: terminal, err: err}
	}
	controller.mu.Unlock()
	controller.emitNotification("turn/started", map[string]any{"threadId": nativeThread, "turn": map[string]any{"id": nativeTurn, "status": "inProgress"}})

	var terminal store.Binding
	select {
	case result := <-completed:
		if result.err != nil {
			t.Fatal(result.err)
		}
		terminal = result.binding
	case <-time.After(2 * time.Second):
		t.Fatal("observer read did not span the submitted Stop task")
	}
	waitForCodexObserverWaits(t, controller, baselineWaits+1)
	stored, err := state.Get(authorizedContext(), pausing.BindingID)
	if err != nil || stored.Revision != terminal.Revision || stored.Revision != pausing.Revision+1 ||
		stored.ActiveCommandID != "" || stored.TurnState != "idle" || stored.AvailabilityCode != "ready" {
		t.Fatalf("stale pre-Stop activity overwrote terminal state: pausing=%+v terminal=%+v stored=%+v err=%v", pausing, terminal, stored, err)
	}
}

func TestCodexObserverReadCannotOverwriteConcurrentCommandCompletion(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	created := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("observer-command-race"),
		Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	controller := runtime.controllers[0]
	waitForCodexObserver(t, controller)
	baselineWaits := codexObserverWaits(controller)
	type completion struct {
		binding store.Binding
		err     error
	}
	completed := make(chan completion, 1)
	controller.mu.Lock()
	controller.readStatus = "active"
	controller.afterRead = func() {
		current, err := state.Get(authorizedContext(), created.BindingID)
		if err == nil {
			_, _, _, err = state.Reserve(authorizedContext(), store.MutationRequest{
				CommandID: "cmd_observer_command_race", InputDigest: testDigest("observer-command-race-command"),
				BindingID: created.BindingID, Operation: "worker.configure", ExpectedRevision: current.Revision,
				TargetSettings: &current.RequestedSettings,
			})
		}
		controller.mu.Lock()
		controller.readStatus = "idle"
		controller.mu.Unlock()
		var terminal store.Binding
		if err == nil {
			terminal, err = state.Complete(authorizedContext(), "cmd_observer_command_race", "failed", store.Patch{
				FailureCode: "provider_unavailable", FailureSummary: "fixture definite no effect",
			})
		}
		controller.emitNotification("turn/completed", map[string]any{"threadId": nativeThread, "turn": map[string]any{"id": nativeTurn, "status": "completed"}})
		completed <- completion{binding: terminal, err: err}
	}
	controller.mu.Unlock()
	controller.emitNotification("turn/started", map[string]any{"threadId": nativeThread, "turn": map[string]any{"id": nativeTurn, "status": "inProgress"}})

	var terminal store.Binding
	select {
	case result := <-completed:
		if result.err != nil {
			t.Fatal(result.err)
		}
		terminal = result.binding
	case <-time.After(2 * time.Second):
		t.Fatal("observer read did not span command completion")
	}
	waitForCodexObserverWaits(t, controller, baselineWaits+1)
	stored, err := state.Get(authorizedContext(), created.BindingID)
	if err != nil || stored.Revision != terminal.Revision || stored.TurnState != "idle" || stored.AvailabilityCode != "ready" {
		t.Fatalf("stale pre-command activity overwrote terminal state: terminal=%+v stored=%+v err=%v", terminal, stored, err)
	}
}

func TestCodexObserverSurvivesFailedPauseCloseRestoration(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	created := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("pause-observer-restore"),
		Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	controller := runtime.controllers[0]
	waitForCodexObserver(t, controller)
	fences := &fakePauseFence{}
	manager.SetPauseFenceClient(fences)
	pausing := successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{
		CommandID: "cmd_pause_observer_restore", InputDigest: testDigest("pause-observer-restore-command"), Operation: "controller.pause",
		Input: operations.MutationInput{BindingID: created.BindingID, ExpectedRevision: created.Revision},
	}))

	readStarted, releaseRead := make(chan struct{}), make(chan struct{})
	closeStarted, releaseClose := make(chan struct{}), make(chan struct{})
	controller.mu.Lock()
	controller.readStatus = "idle"
	controller.afterRead = func() { close(readStarted); <-releaseRead }
	controller.closeErr = errors.New("fixture close unconfirmed")
	controller.closeStarted = closeStarted
	controller.closeRelease = releaseClose
	controller.mu.Unlock()
	controller.emitNotification("thread/status/changed", map[string]any{"threadId": nativeThread})
	select {
	case <-readStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("observer native read did not start")
	}
	closeDone := make(chan error, 1)
	go func() {
		binding, err := state.Get(authorizedContext(), created.BindingID)
		if err != nil {
			closeDone <- err
			return
		}
		closeDone <- manager.closePausedControl(authorizedContext(), binding)
	}()
	select {
	case <-closeStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("Pause close did not remove the retained control")
	}
	close(releaseRead)
	// Keep the map absent long enough for the observer to enter the existing
	// pause-close restoration wait instead of racing past the failed close.
	time.Sleep(30 * time.Millisecond)
	close(releaseClose)
	if err := <-closeDone; err == nil {
		t.Fatal("fixture close unexpectedly succeeded")
	}

	baselineWaits := codexObserverWaits(controller)
	controller.mu.Lock()
	controller.readStatus = "active"
	controller.mu.Unlock()
	controller.emitNotification("turn/started", map[string]any{"threadId": nativeThread, "turn": map[string]any{"id": nativeTurn, "status": "inProgress"}})
	waitForStoredBinding(t, state, created.BindingID, func(binding store.Binding) bool {
		return binding.Revision > pausing.Revision && binding.TurnState == "working" && codexObserverWaits(controller) > baselineWaits
	})
}

func TestCodexObservationFromReplacedControlCannotWriteStore(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	created := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("observer-replaced-control"),
		Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	oldController := runtime.controllers[0]
	waitForCodexObserver(t, oldController)
	manager.mu.Lock()
	oldControl := manager.controls[created.BindingID]
	manager.mu.Unlock()
	readStarted, releaseRead := make(chan struct{}), make(chan struct{})
	oldController.mu.Lock()
	oldController.readStatus = "active"
	oldController.afterRead = func() { close(readStarted); <-releaseRead }
	oldController.mu.Unlock()
	reconciled := make(chan bool, 1)
	go func() { reconciled <- manager.reconcileCodexAuthoritativeRead(created.BindingID, oldControl) }()
	select {
	case <-readStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("old control read did not start")
	}
	replacementController := &fakeNativeController{profile: oldController.profile}
	// The replacement carries the old control's fields except its controller. It is built field by field: a managedControl
	// holds a mutex, which a struct copy would copy with it.
	oldControl.mu.Lock()
	replacement := &managedControl{
		owner: oldControl.owner, exit: oldControl.exit, controller: replacementController, plane: oldControl.plane,
		observeExternal: oldControl.observeExternal, threadID: oldControl.threadID, workspace: oldControl.workspace,
		sandbox: oldControl.sandbox, accountContext: oldControl.accountContext, openTurnID: oldControl.openTurnID,
		activityRebuilt: oldControl.activityRebuilt, activityEpoch: oldControl.activityEpoch, activityObserver: oldControl.activityObserver,
	}
	oldControl.mu.Unlock()
	manager.mu.Lock()
	manager.controls[created.BindingID] = replacement
	manager.mu.Unlock()
	close(releaseRead)
	select {
	case stored := <-reconciled:
		if stored {
			t.Fatal("observation from replaced control reported a store write")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("observation from replaced control did not stop")
	}
	binding, err := state.Get(authorizedContext(), created.BindingID)
	if err != nil || binding.Revision != created.Revision || binding.TurnState != "idle" || binding.AvailabilityCode != "ready" {
		t.Fatalf("replaced control wrote stale activity: binding=%+v err=%v", binding, err)
	}
	_ = oldController.Close(authorizedContext())
}

func waitForCodexObserver(t *testing.T, controller *fakeNativeController) {
	t.Helper()
	waitForCodexObserverWaits(t, controller, 1)
}

func waitForCodexObserverWaits(t *testing.T, controller *fakeNativeController, minimum int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for codexObserverWaits(controller) < minimum {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for Codex observer: waits=%d want>=%d", codexObserverWaits(controller), minimum)
		}
		time.Sleep(time.Millisecond)
	}
}

func codexObserverWaits(controller *fakeNativeController) int {
	controller.mu.Lock()
	defer controller.mu.Unlock()
	return controller.notificationWaits
}

var _ codexNotificationObserver = (*fakeNativeController)(nil)

type flakyExitController struct {
	closes   int
	failures int
	done     chan struct{}
}

func (controller *flakyExitController) Close(context.Context) error {
	controller.closes++
	if controller.closes <= controller.failures {
		return errors.New("the owned native process group has not terminated")
	}
	return nil
}
func (controller *flakyExitController) Done() <-chan struct{} { return controller.done }

// The exit observer retries a transient miss of the process-group proof instead of giving up on the first one, which left
// the binding "ready" for good (AT-150 T-2); a persistent miss still ends blocked after the bounded attempts.
func TestClaudeExitObserverRetriesATransientProofMiss(t *testing.T) {
	previousInterval, previousAttempts := claudeExitProofInterval, claudeExitProofAttempts
	claudeExitProofInterval, claudeExitProofAttempts = time.Millisecond, 5
	defer func() { claudeExitProofInterval, claudeExitProofAttempts = previousInterval, previousAttempts }()
	manager, _, _ := nativeManagerFixture(t)
	for name, test := range map[string]struct {
		failures  int
		wantErr   bool
		wantClose int
	}{"transient": {failures: 2, wantClose: 3}, "persistent": {failures: 100, wantErr: true, wantClose: 5}} {
		t.Run(name, func(t *testing.T) {
			done := make(chan struct{})
			close(done)
			controller := &flakyExitController{failures: test.failures, done: done}
			err := manager.confirmNativeExit(func() bool { return true }, controller, nil, &nativeExitProof{})
			if (err != nil) != test.wantErr || controller.closes != test.wantClose {
				t.Fatalf("err=%v closes=%d want err=%v closes=%d", err, controller.closes, test.wantErr, test.wantClose)
			}
		})
	}
}

type observedClaude struct {
	ClaudeController
	flakyExitController
}

func (c *observedClaude) Close(ctx context.Context) error { return c.flakyExitController.Close(ctx) }
func (c *observedClaude) Done() <-chan struct{}           { return c.flakyExitController.Done() }

type closedPlane struct{ ClaudeControlPlane }

func (closedPlane) Close() error { return nil }

// Through the observer itself: a first failed exit proof must not stop it. It retries, and the binding is reconciled
// (reviewer X4: reverting the observer to one attempt used to stay green).
func TestClaudeExitObserverReconcilesTheBindingAfterATransientProofMiss(t *testing.T) {
	previousInterval, previousAttempts := claudeExitProofInterval, claudeExitProofAttempts
	claudeExitProofInterval, claudeExitProofAttempts = time.Millisecond, 5
	defer func() { claudeExitProofInterval, claudeExitProofAttempts = previousInterval, previousAttempts }()
	manager, state, _ := nativeManagerFixture(t)
	created := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("observer-retry-spawn"),
		Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	before, err := state.Get(authorizedContext(), created.BindingID)
	if err != nil || before.ControllerState != "ready" {
		t.Fatalf("before=%+v err=%v", before, err)
	}
	done := make(chan struct{})
	close(done)
	controller := &observedClaude{flakyExitController: flakyExitController{failures: 1, done: done}}
	control := &managedClaudeControl{controller: controller, plane: closedPlane{}, exit: &nativeExitProof{}}
	manager.mu.Lock()
	manager.claudeControls[created.BindingID] = control
	manager.mu.Unlock()
	finished := make(chan struct{})
	go func() { manager.observeClaudeControllerExit(created.BindingID, control); close(finished) }()
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("the observer did not finish")
	}
	after, err := state.Get(authorizedContext(), created.BindingID)
	if err != nil || after.ControllerState == "ready" || controller.closes != 2 {
		t.Fatalf("the binding was not reconciled after a transient miss: controller=%s closes=%d err=%v", after.ControllerState, controller.closes, err)
	}
}

// The shipped bound: 20 attempts, 250 ms apart (reviewer X1).
func TestClaudeExitProofDefaults(t *testing.T) {
	if claudeExitProofAttempts != 20 || claudeExitProofInterval != 250*time.Millisecond {
		t.Fatalf("attempts=%d interval=%v", claudeExitProofAttempts, claudeExitProofInterval)
	}
}
