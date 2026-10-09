package manager

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

type readyACPFailureController struct {
	CopilotController
	faulted  chan struct{}
	closeErr error
	pid      int
}

func (c *readyACPFailureController) Faulted() <-chan struct{} { return c.faulted }
func (c *readyACPFailureController) ProcessID() int           { return c.pid }
func (c *readyACPFailureController) Close(ctx context.Context) error {
	if c.closeErr != nil {
		return c.closeErr
	}
	return c.CopilotController.Close(ctx)
}

type readyACPFailureRuntime struct {
	CopilotRuntime
	controller *readyACPFailureController
	closeErr   error
	pid        int
}

func (r *readyACPFailureRuntime) Launch(ctx context.Context, authority RegisteredBinding, profile config.Profile) (CopilotController, error) {
	controller, err := r.CopilotRuntime.Launch(ctx, authority, profile)
	if err != nil {
		return nil, err
	}
	r.controller = &readyACPFailureController{CopilotController: controller, faulted: make(chan struct{}), closeErr: r.closeErr, pid: r.pid}
	return r.controller, nil
}

func awaitACPFailureBinding(t *testing.T, state *store.Store, id string) store.Binding {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		binding, err := state.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if binding.LastFailure != nil && binding.LastFailure.Code == "controller_cleanup_unconfirmed" {
			return binding
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatalf("cleanup failure was not made visible: %+v", binding)
		}
	}
}

func TestReadyACPMonitorFailedCleanupRetainsHandlesAndPublishesUnavailableCause(t *testing.T) {
	for _, failure := range []string{"close", "group_proof"} {
		t.Run(failure, func(t *testing.T) {
			manager, state, runtime := copilotManagerFixture(t)
			wrapped := &readyACPFailureRuntime{CopilotRuntime: runtime, pid: 301}
			manager.processObserver = processObserverFixture(t)
			if failure == "close" {
				wrapped.closeErr = errors.New("owned stop failed")
			}
			manager.copilotRuntime = wrapped
			created := successfulProjection(t, manager.Spawn(context.Background(), SpawnRequest{CommandID: testCommand, InputDigest: testDigest("ready-acp-failed-" + failure), Input: operations.SpawnInput{HarnessID: "copilot", ProfileID: "copilot"}}))
			before, err := state.Get(context.Background(), created.BindingID)
			if err != nil {
				t.Fatal(err)
			}
			manager.mu.Lock()
			control := manager.copilotControls[created.BindingID]
			manager.mu.Unlock()
			close(wrapped.controller.faulted)
			after := awaitACPFailureBinding(t, state, created.BindingID)
			if after.ControllerState != "unknown" || after.TurnState != "unknown" || after.AttachmentState != "unknown" || after.AvailabilityCode != "unknown" || after.AvailabilitySummary == "" || !strings.Contains(after.AvailabilitySummary, "unavailable") {
				t.Fatalf("failed cleanup retained a ready projection: %+v", after)
			}
			if after.NativeLocator != before.NativeLocator || after.MemberID != before.MemberID || !reflect.DeepEqual(after.ControlOwner, before.ControlOwner) || after.DesiredRunning != before.DesiredRunning {
				t.Fatal("failed cleanup changed identity/ownership/running intent")
			}
			manager.mu.Lock()
			retained := manager.copilotControls[created.BindingID] == control
			manager.mu.Unlock()
			if !retained {
				t.Fatal("failed cleanup discarded captured handles")
			}
			owners := manager.owners.(*fakeControlOwnerClient)
			owners.mu.Lock()
			releases := owners.releaseCalls
			owners.mu.Unlock()
			if releases != 0 {
				t.Fatal("failed cleanup handed back unverified writer ownership")
			}
			if failure == "group_proof" {
				if record, found, err := state.NativeProcess(context.Background(), created.BindingID); err != nil || !found || record.Exited {
					t.Fatalf("failed group proof fabricated absence: %+v found=%t err=%v", record, found, err)
				}
			}
			_ = wrapped.controller.CopilotController.Close(context.Background())
			_ = runtime.bridges[0].Close(context.Background())
		})
	}
}

func TestACPFailureMonitorIgnoresStaleGenerationAndAcquisition(t *testing.T) {
	manager, state, _ := copilotManagerFixture(t)
	created := successfulProjection(t, manager.Spawn(context.Background(), SpawnRequest{CommandID: testCommand, InputDigest: testDigest("cleanup-stale-generation"), Input: operations.SpawnInput{HarnessID: "copilot", ProfileID: "copilot"}}))
	before, _ := state.Get(context.Background(), created.BindingID)
	manager.mu.Lock()
	control := manager.copilotControls[created.BindingID]
	manager.mu.Unlock()
	manager.recordACPControlCleanupFailure(created.BindingID, control.owner, errors.New("stale generation"), func() bool { return false })
	stale := *control.owner
	stale.Owner.AcquisitionID = "cmd_old_acquisition/1"
	manager.recordACPControlCleanupFailure(created.BindingID, &stale, errors.New("stale acquisition"), func() bool { return manager.copilotControls[created.BindingID] == control })
	if after, err := state.Get(context.Background(), created.BindingID); err != nil || !reflect.DeepEqual(after, before) {
		t.Fatalf("old failure changed current controller: %+v err=%v", after, err)
	}
	_ = manager.CloseOwned(context.Background())
}

func TestACPFailureMonitorBoundsAndNormalizesUnicodeCause(t *testing.T) {
	manager, state, _ := copilotManagerFixture(t)
	created := successfulProjection(t, manager.Spawn(context.Background(), SpawnRequest{CommandID: testCommand, InputDigest: testDigest("cleanup-unicode-cause"), Input: operations.SpawnInput{HarnessID: "copilot", ProfileID: "copilot"}}))
	manager.mu.Lock()
	control := manager.copilotControls[created.BindingID]
	manager.mu.Unlock()
	cause := "\xff\x00" + strings.Repeat("界", 400)
	manager.recordACPControlCleanupFailure(created.BindingID, control.owner, errors.New(cause), func() bool { return manager.copilotControls[created.BindingID] == control })
	after := awaitACPFailureBinding(t, state, created.BindingID)
	if !utf8.ValidString(after.AvailabilitySummary) || len(after.AvailabilitySummary) > 1024 || strings.ContainsRune(after.AvailabilitySummary, 0) || !strings.Contains(after.AvailabilitySummary, "界") {
		t.Fatalf("invalid or lost actionable unicode cause: %q", after.AvailabilitySummary)
	}
	_ = manager.CloseOwned(context.Background())
}

func TestACPFailureMonitorWaitsForReservedCommandWithoutRewritingReceipt(t *testing.T) {
	manager, state, _ := copilotManagerFixture(t)
	ctx := context.Background()
	created := successfulProjection(t, manager.Spawn(ctx, SpawnRequest{CommandID: testCommand, InputDigest: testDigest("cleanup-reservation"), Input: operations.SpawnInput{HarnessID: "copilot", ProfileID: "copilot"}}))
	manager.mu.Lock()
	control := manager.copilotControls[created.BindingID]
	manager.mu.Unlock()
	_, journal, _, err := state.Reserve(ctx, store.MutationRequest{CommandID: "cmd_cleanup_pending_release", InputDigest: testDigest("pending-cleanup-release"), BindingID: created.BindingID, Operation: "controller.release", ExpectedRevision: created.Revision})
	if err != nil {
		t.Fatal(err)
	}
	entered, finished := make(chan struct{}), make(chan struct{})
	var once sync.Once
	go func() {
		manager.recordACPControlCleanupFailure(created.BindingID, control.owner, errors.New("group exit unconfirmed"), func() bool {
			once.Do(func() { close(entered) })
			return manager.copilotControls[created.BindingID] == control
		})
		close(finished)
	}()
	<-entered
	completed, err := state.Complete(ctx, journal.CommandID, "failed", store.Patch{FailureCode: "release_unconfirmed", FailureSummary: "the release stop was not verified"})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-finished:
	case <-time.After(3 * time.Second):
		t.Fatal("failure monitor did not retry after the reserved command settled")
	}
	after := awaitACPFailureBinding(t, state, created.BindingID)
	if after.Revision != completed.Revision+1 || after.ActiveCommandID != "" {
		t.Fatalf("failure did not follow command settlement: %+v", after)
	}
	got, _, err := state.Journal(ctx, journal.CommandID)
	if err != nil || got.Terminal != "failed" || got.FailureCode != "release_unconfirmed" || got.ResultingRevision != completed.Revision {
		t.Fatalf("cleanup rewrote reserved command receipt: %+v err=%v", got, err)
	}
	_ = manager.CloseOwned(ctx)
}
