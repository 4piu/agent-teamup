package manager

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

// clearedBindingAfterServerStop creates a managed binding, stops its
// manager, and clears its running intent as a counted server stop does. It
// returns the binding, the store, and a manager for the next server start.
func clearedBindingAfterServerStop(t *testing.T, digestSeed string) (store.Binding, *store.Store, *NativeManager, teamup.ServiceContext) {
	t.Helper()
	ctx := authorizedContext()
	first, state, runtime := nativeManagerFixture(t)
	observer := processObserverFixture(t)
	first.processObserver = observer
	first.runtime = processTestRuntime{CodexRuntime: runtime, state: state, t: t, commandID: testCommand}
	before := teamup.ServiceContext{ServiceID: "svc_00000000000000000000000000", EnablementRevision: 1, IntentionalStopCount: 2}
	first.SetServiceContextClient(&fakeServiceContextClient{value: before})
	if err := first.InitializeServiceContext(ctx); err != nil {
		t.Fatal(err)
	}
	created := successfulProjection(t, first.Spawn(ctx, SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest(digestSeed),
		Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	if err := os.Remove(observer.ProcRoot + "/301/stat"); err != nil {
		t.Fatal(err)
	}
	next, err := NewNativeManager(state, first.config, processTestRuntime{CodexRuntime: runtime, state: state, t: t, commandID: testCommand})
	if err != nil {
		t.Fatal(err)
	}
	next.processObserver = observer
	next.SetControlOwnerClient(first.owners)
	t.Cleanup(func() {
		closeCtx, cancel := context.WithTimeout(authorizedContext(), time.Second)
		defer cancel()
		_ = next.CloseOwned(closeCtx)
	})
	if err := next.ReconcileRestart(ctx); err != nil {
		t.Fatal(err)
	}
	after := before
	after.IntentionalStopCount++
	if err := state.SuppressMismatchedRecovery(ctx, store.ServiceContext{
		ServiceID: after.ServiceID, EnablementRevision: after.EnablementRevision, IntentionalStopCount: after.IntentionalStopCount,
	}); err != nil {
		t.Fatal(err)
	}
	binding, err := state.Get(ctx, created.BindingID)
	if err != nil || binding.DesiredRunning {
		t.Fatalf("binding after a counted stop = %+v, %v", binding, err)
	}
	return binding, state, next, after
}

// Under on, only a session the server start launched promotes, and only at
// initialization.
func TestOnPromotesOnlyInServerStartSessionAtInitialization(t *testing.T) {
	ctx := authorizedContext()
	for _, test := range []struct {
		name, purpose, agents string
		promotes              bool
	}{
		{"server start under on", "server_start", "on", true},
		{"server start under last_state", "server_start", "last_state", false},
		{"server start under off", "server_start", "off", false},
		{"requested launch (Restart or a later Enable)", "requested", "on", false},
		{"recovery relaunch", "recovery", "on", false},
		{"core without the fields", "", "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			binding, state, manager, current := clearedBindingAfterServerStop(t, "promotion-"+test.purpose+"-"+test.agents)
			current.LaunchPurpose = test.purpose
			manager.config.RestartPolicy = &config.RestartPolicy{Default: test.agents}
			client := &fakeServiceContextClient{value: current}
			manager.SetServiceContextClient(client)
			if err := manager.InitializeServiceContext(ctx); err != nil {
				t.Fatal(err)
			}
			promoted, err := state.Get(ctx, binding.ID)
			if err != nil || promoted.DesiredRunning != test.promotes {
				t.Fatalf("desired running = %t, want %t (%v)", promoted.DesiredRunning, test.promotes, err)
			}
			if test.promotes && promoted.IntentionalStopCount != current.IntentionalStopCount {
				t.Fatalf("promotion did not stamp the current context: %+v", promoted)
			}
		})
	}
}

// Recovery passes refresh the service context repeatedly; none of them
// promotes, so a binding the owner stops after promotion stays stopped.
func TestRefreshNeverPromotesAndStoppedAfterPromotionStaysStopped(t *testing.T) {
	ctx := authorizedContext()
	binding, state, manager, current := clearedBindingAfterServerStop(t, "promotion-refresh")
	current.LaunchPurpose = "requested"
	manager.config.RestartPolicy = &config.RestartPolicy{Default: "on"}
	client := &fakeServiceContextClient{value: current}
	manager.SetServiceContextClient(client)
	if err := manager.InitializeServiceContext(ctx); err != nil {
		t.Fatal(err)
	}
	client.mu.Lock()
	client.value.LaunchPurpose = "server_start"
	client.mu.Unlock()
	for range 3 {
		if _, err := manager.refreshServiceContext(ctx); err != nil {
			t.Fatal(err)
		}
		manager.runRecoveryPass(ctx)
	}
	if after, _ := state.Get(ctx, binding.ID); after.DesiredRunning {
		t.Fatalf("a refresh promoted a binding: %+v", after)
	}

	promotedBinding, promotedState, promotingManager, promotedContext := clearedBindingAfterServerStop(t, "promotion-stop-after")
	promotedContext.LaunchPurpose = "server_start"
	promotingManager.config.RestartPolicy = &config.RestartPolicy{Default: "on"}
	promotingManager.SetServiceContextClient(&fakeServiceContextClient{value: promotedContext})
	if err := promotingManager.InitializeServiceContext(ctx); err != nil {
		t.Fatal(err)
	}
	promoted, err := promotedState.Get(ctx, promotedBinding.ID)
	if err != nil || !promoted.DesiredRunning {
		t.Fatalf("not promoted: %+v, %v", promoted, err)
	}
	// The owner stops it before recovery acts.
	baseline := &store.ServiceContext{ServiceID: promotedContext.ServiceID, EnablementRevision: promotedContext.EnablementRevision,
		IntentionalStopCount: promotedContext.IntentionalStopCount}
	if _, _, _, err := promotedState.Reserve(ctx, store.MutationRequest{
		CommandID: "cmd_owner_stop_after_promotion", InputDigest: testDigest("owner-stop-after-promotion"), BindingID: promoted.ID,
		Operation: "controller.release", ExpectedRevision: promoted.Revision, Origin: store.JournalOriginCoreCommand, ServiceContext: baseline,
	}); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if _, err := promotingManager.refreshServiceContext(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if after, _ := promotedState.Get(ctx, promoted.ID); after.DesiredRunning {
		t.Fatalf("a binding stopped after promotion came back: %+v", after)
	}
}
