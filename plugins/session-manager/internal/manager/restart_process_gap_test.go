package manager

import (
	"context"
	"reflect"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

func TestRestartMissingProcessCaptureRemainsUnknown(t *testing.T) {
	ctx := context.Background()
	manager, state, _ := claudeManagerFixture(t)
	snapshot, err := encodeProfileSnapshot(manager.config.Profiles["claude"], "")
	if err != nil {
		t.Fatal(err)
	}
	binding, _, _, err := state.CreateSpawn(ctx, store.SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("claude-process-capture-gap"),
		ProfileID: "claude", AdapterID: config.ClaudeAdapterID, AdapterVersion: managedAdapterVersion,
		SubjectNamespace: "claude", ProfileSnapshot: snapshot,
	})
	if err != nil {
		t.Fatal(err)
	}
	// LaunchNew follows this durable phase; process capture and the native
	// locator follow launch. These bytes describe a crash before capture.
	if err := state.Advance(ctx, testCommand, "reserved", "thread_start_requested"); err != nil {
		t.Fatal(err)
	}
	if err := state.Close(); err != nil {
		t.Fatal(err)
	}
	var previous store.Binding
	for restart := 0; restart < 2; restart++ {
		reopened, err := store.Open(ctx, manager.config.StatePath, "prj_0123456789abcdefghjkmnpqrs")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = reopened.Close() })
		runtime, claudeRuntime := &fakeRuntime{}, &fakeClaudeRuntime{}
		restarted, err := NewMultiHarnessManager(reopened, manager.config, runtime, claudeRuntime)
		if err != nil {
			t.Fatal(err)
		}
		owners := newFakeControlOwnerClient()
		restarted.SetControlOwnerClient(owners)
		if err := restarted.ReconcileRestart(ctx); err != nil {
			t.Fatal(err)
		}
		current, err := reopened.Get(ctx, binding.ID)
		if err != nil {
			t.Fatal(err)
		}
		journal, found, err := reopened.Journal(ctx, testCommand)
		if err != nil || !found || journal.Terminal != "outcome_unknown" || journal.Phase != "terminal" {
			t.Fatalf("restart %d journal=%+v found=%t err=%v", restart, journal, found, err)
		}
		if current.ActiveCommandID != "" || current.ControllerState != "unknown" || current.TurnState != "unknown" || current.AttachmentState != "unknown" || current.NativeLocator != "" || current.MemberID != "" || current.ControlOwner != nil || current.PendingControlClaim != nil || current.PendingOwnerRelease != nil || current.LastFailure == nil || current.LastFailure.Code != "state_unknown" {
			t.Fatalf("restart %d invented process absence: %+v", restart, current)
		}
		if _, found, err := reopened.NativeProcess(ctx, binding.ID); err != nil || found {
			t.Fatalf("restart %d invented process evidence: found=%t err=%v", restart, found, err)
		}
		if runtime.launched != 0 || claudeRuntime.launchedNew != 0 || claudeRuntime.launchedResume != 0 || owners.claimCalls != 0 || owners.releaseCalls != 0 {
			t.Fatalf("restart %d repeated native work or handback", restart)
		}
		if restart != 0 && !reflect.DeepEqual(previous, current) {
			t.Fatalf("second restart changed retained uncertainty: before=%+v after=%+v", previous, current)
		}
		previous = current
		if err := reopened.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRestartMissingProcessReservedOperationsRemainPreEffect(t *testing.T) {
	for _, operation := range []string{"worker.spawn", "worker.enroll"} {
		t.Run(operation, func(t *testing.T) {
			ctx := context.Background()
			manager, state, runtime := nativeManagerFixture(t)
			profile := manager.config.Profiles["default"]
			snapshot, err := encodeProfileSnapshot(profile, nativeAccount)
			if err != nil {
				t.Fatal(err)
			}
			var binding store.Binding
			if operation == "worker.spawn" {
				binding, _, _, err = state.CreateSpawn(ctx, store.SpawnRequest{
					CommandID: testCommand, InputDigest: testDigest(operation), ProfileID: "default",
					AdapterID: config.CodexAdapterID, AdapterVersion: managedAdapterVersion,
					SubjectNamespace: codexSubjectNamespace, ProfileSnapshot: snapshot,
				})
			} else {
				binding, _, _, err = state.CreateEnroll(ctx, store.EnrollRequest{
					CommandID: testCommand, InputDigest: testDigest(operation), ProfileID: "default",
					AdapterID: config.CodexAdapterID, AdapterVersion: managedAdapterVersion,
					SubjectNamespace: codexSubjectNamespace, ProfileSnapshot: snapshot,
					NativeLocator: nativeThread, RequestedSettings: requestedSettings(profile, nativeAccount),
				})
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := manager.ReconcileRestart(ctx); err != nil {
				t.Fatal(err)
			}
			current, err := state.Get(ctx, binding.ID)
			if err != nil || current.ActiveCommandID != "" || current.BindingState != "failed" || current.ControllerState != "none" || current.NativeLocator != "" || current.ControlOwner != nil || current.PendingControlClaim != nil {
				t.Fatalf("pre-effect operation changed: binding=%+v err=%v", current, err)
			}
			journal, found, err := state.Journal(ctx, testCommand)
			if err != nil || !found || journal.Terminal != "failed" || journal.Phase != "terminal" || journal.FailureCode != "manager_restarted" {
				t.Fatalf("pre-effect journal=%+v found=%t err=%v", journal, found, err)
			}
			owners := manager.owners.(*fakeControlOwnerClient)
			if runtime.launched != 0 || owners.claimCalls != 0 || owners.releaseCalls != 0 {
				t.Fatal("pre-effect restart performed native work or ownership handback")
			}
		})
	}
}

func TestRestartMissingProcessSafelyReleasedBYOCRemainsSettled(t *testing.T) {
	ctx := context.Background()
	manager, state, runtime := nativeManagerFixture(t)
	created := successfulProjection(t, manager.Spawn(ctx, SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("released-no-record-spawn"),
		Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	successfulProjection(t, manager.Mutate(ctx, MutationRequest{
		CommandID: "cmd_released_no_record", InputDigest: testDigest("released-no-record"), Operation: "controller.release",
		Input: operations.MutationInput{BindingID: created.BindingID, ExpectedRevision: created.Revision},
	}))
	before, err := state.Get(ctx, created.BindingID)
	if err != nil || before.ControllerState != "none" || before.TurnState != "idle" || before.ControlOwner == nil || before.ControlOwner.ControlMode != "byoc" {
		t.Fatalf("released baseline=%+v err=%v", before, err)
	}
	eraseFixtureProcessRecord(t, manager, before.ID)
	if _, found, err := state.NativeProcess(ctx, before.ID); err != nil || found {
		t.Fatalf("in-process fixture unexpectedly has process evidence: found=%t err=%v", found, err)
	}
	owners := manager.owners.(*fakeControlOwnerClient)
	launches, claims, releases := runtime.launched, owners.claimCalls, owners.releaseCalls
	for restart := 0; restart < 2; restart++ {
		if err := manager.ReconcileRestart(ctx); err != nil {
			t.Fatal(err)
		}
		current, err := state.Get(ctx, before.ID)
		if err != nil || !reflect.DeepEqual(before, current) {
			t.Fatalf("restart %d changed safely released BYOC binding: before=%+v after=%+v err=%v", restart, before, current, err)
		}
		if runtime.launched != launches || owners.claimCalls != claims || owners.releaseCalls != releases {
			t.Fatalf("restart %d performed new native work or handback", restart)
		}
	}
}
