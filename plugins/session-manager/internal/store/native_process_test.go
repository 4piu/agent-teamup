package store

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
)

func nativeIdentity(pid int) nativeprocess.Identity {
	return nativeprocess.Identity{PID: pid, GroupID: pid, StartTicks: 912345, BootID: "fixture-boot-identity"}
}

func TestNativeProcessReopenedPersistenceAndPrivateProjection(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "state.sqlite3")
	state, err := Open(ctx, path, testProjectID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	binding, journal, _, err := state.CreateEnroll(ctx, enroll("cmd_process_persist", "exact-process-session"))
	if err != nil {
		t.Fatal(err)
	}
	identity := nativeIdentity(12345)
	if err := state.RecordNativeProcess(ctx, binding.ID, journal.CommandID, identity); err != nil {
		t.Fatal(err)
	}
	want := NativeProcessRecord{BindingID: binding.ID, CommandID: journal.CommandID, AcquisitionID: AcquisitionID(journal), Identity: identity}
	reopen := func() {
		t.Helper()
		if err := state.Close(); err != nil {
			t.Fatal(err)
		}
		state, err = Open(ctx, path, testProjectID)
		if err != nil {
			t.Fatal(err)
		}
	}
	reopen()
	assertNativeProcess(t, state, want)
	var version int
	if err := state.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != managerSchemaVersion {
		t.Fatalf("schema version=%d err=%v", version, err)
	}
	if err := state.MarkNativeProcessExited(ctx, binding.ID, want.AcquisitionID); err != nil {
		t.Fatal(err)
	}
	if err := state.MarkNativeProcessExited(ctx, binding.ID, want.AcquisitionID); err != nil {
		t.Fatalf("exit replay: %v", err)
	}
	want.Exited = true
	if err := state.RecordNativeProcess(ctx, binding.ID, journal.CommandID, identity); err != nil {
		t.Fatalf("exact process replay: %v", err)
	}
	reopen()
	assertNativeProcess(t, state, want)
	public, err := json.Marshal(binding.Projection())
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"start_ticks", "boot_id", "group_id", "fixture-boot-identity", "native_process"} {
		if strings.Contains(string(public), private) {
			t.Fatalf("process identity leaked in public binding: %s", public)
		}
	}
}

func TestNativeProcessRequiresValidIdentityAndActiveAcquisitionJournal(t *testing.T) {
	ctx := context.Background()
	state := testStore(t, testProjectID)
	binding, journal, _, err := state.CreateSpawn(ctx, spawn("cmd_process_validation"))
	if err != nil {
		t.Fatal(err)
	}
	for name, identity := range map[string]nativeprocess.Identity{
		"missing_pid":   {StartTicks: 1, BootID: "boot"},
		"missing_ticks": {PID: 10, GroupID: 10, BootID: "boot"},
		"missing_boot":  {PID: 10, GroupID: 10, StartTicks: 1},
		"wrong_group":   {PID: 10, GroupID: 11, StartTicks: 1, BootID: "boot"},
	} {
		t.Run(name, func(t *testing.T) {
			if err := state.RecordNativeProcess(ctx, binding.ID, journal.CommandID, identity); err == nil {
				t.Fatal("invalid identity accepted")
			}
		})
	}
	if err := state.RecordNativeProcess(ctx, binding.ID, "cmd_missing", nativeIdentity(10)); !errors.Is(err, ErrCommandConflict) {
		t.Fatalf("missing journal: %v", err)
	}
	other, _, _, err := state.CreateSpawn(ctx, spawn("cmd_process_other"))
	if err != nil {
		t.Fatal(err)
	}
	if err := state.RecordNativeProcess(ctx, other.ID, journal.CommandID, nativeIdentity(10)); !errors.Is(err, ErrCommandConflict) {
		t.Fatalf("wrong binding journal: %v", err)
	}
	if _, err := state.db.ExecContext(ctx, `UPDATE bindings SET active_command_id=NULL WHERE id=?`, binding.ID); err != nil {
		t.Fatal(err)
	}
	if err := state.RecordNativeProcess(ctx, binding.ID, journal.CommandID, nativeIdentity(10)); !errors.Is(err, ErrReserved) {
		t.Fatalf("nonterminal but inactive journal: %v", err)
	}
	if _, err := state.db.ExecContext(ctx, `UPDATE bindings SET active_command_id=? WHERE id=?`, journal.CommandID, binding.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := state.Complete(ctx, journal.CommandID, "failed", Patch{}); err != nil {
		t.Fatal(err)
	}
	if err := state.RecordNativeProcess(ctx, binding.ID, journal.CommandID, nativeIdentity(10)); !errors.Is(err, ErrReserved) {
		t.Fatalf("terminal/nonactive journal: %v", err)
	}
	if _, found, err := state.NativeProcess(ctx, binding.ID); err != nil || found {
		t.Fatalf("rejected record persisted: found=%v err=%v", found, err)
	}
	if err := state.MarkNativeProcessExited(ctx, binding.ID, AcquisitionID(journal)); !errors.Is(err, ErrCommandConflict) {
		t.Fatalf("absent process exit: %v", err)
	}
	// A legitimate active release journal still cannot create writer evidence.
	ready := managed(t, state, "cmd_process_ready")
	_, release, _, err := state.Reserve(ctx, MutationRequest{CommandID: "cmd_process_release", InputDigest: digest("process-release"), BindingID: ready.ID, Operation: "controller.release", ExpectedRevision: ready.Revision})
	if err != nil {
		t.Fatal(err)
	}
	if err := state.RecordNativeProcess(ctx, ready.ID, release.CommandID, nativeIdentity(10)); !errors.Is(err, ErrCommandConflict) {
		t.Fatalf("non-acquisition journal: %v", err)
	}
}

func TestNativeProcessExactReplayRejectsChangedIdentity(t *testing.T) {
	ctx := context.Background()
	state := testStore(t, testProjectID)
	binding, journal, _, err := state.CreateSpawn(ctx, spawn("cmd_process_replay"))
	if err != nil {
		t.Fatal(err)
	}
	identity := nativeIdentity(20)
	if err := state.RecordNativeProcess(ctx, binding.ID, journal.CommandID, identity); err != nil {
		t.Fatal(err)
	}
	if err := state.RecordNativeProcess(ctx, binding.ID, journal.CommandID, identity); err != nil {
		t.Fatal(err)
	}
	for _, changed := range []nativeprocess.Identity{
		nativeIdentity(21),
		{PID: 20, GroupID: 20, StartTicks: identity.StartTicks + 1, BootID: identity.BootID},
		{PID: 20, GroupID: 20, StartTicks: identity.StartTicks, BootID: "different-boot"},
	} {
		if err := state.RecordNativeProcess(ctx, binding.ID, journal.CommandID, changed); !errors.Is(err, ErrCommandConflict) {
			t.Fatalf("changed identity accepted: %+v err=%v", changed, err)
		}
	}
	assertNativeProcess(t, state, NativeProcessRecord{BindingID: binding.ID, CommandID: journal.CommandID, AcquisitionID: AcquisitionID(journal), Identity: identity})
}

func TestNativeProcessNewAcquisitionRequiresPriorExitAndRejectsStaleExit(t *testing.T) {
	ctx := context.Background()
	state := testStore(t, testProjectID)
	command := "cmd_process_spawn"
	binding, original, _, err := state.CreateSpawn(ctx, spawn(command))
	if err != nil {
		t.Fatal(err)
	}
	old := NativeProcessRecord{BindingID: binding.ID, CommandID: command, AcquisitionID: AcquisitionID(original), Identity: nativeIdentity(30)}
	if err := state.RecordNativeProcess(ctx, binding.ID, command, old.Identity); err != nil {
		t.Fatal(err)
	}
	beginThreadStart(t, state, command)
	if err := state.SetNativeIdentity(ctx, command, "codex", "exact-process-reacquire"); err != nil {
		t.Fatal(err)
	}
	member := "member-process-reacquire"
	binding, err = state.Complete(ctx, command, "succeeded", Patch{MemberID: &member})
	if err != nil {
		t.Fatal(err)
	}
	if err := state.RecordNativeProcess(ctx, binding.ID, command, old.Identity); !errors.Is(err, ErrReserved) {
		t.Fatalf("terminal replay bypassed active reservation: %v", err)
	}
	_, release, _, err := state.Reserve(ctx, MutationRequest{CommandID: "cmd_process_old_release", InputDigest: digest("old-release"), BindingID: binding.ID, Operation: "controller.release", ExpectedRevision: binding.Revision})
	if err != nil {
		t.Fatal(err)
	}
	binding, err = state.Complete(ctx, release.CommandID, "succeeded", Patch{})
	if err != nil {
		t.Fatal(err)
	}
	_, acquisition, _, err := state.Reserve(ctx, MutationRequest{CommandID: "cmd_process_acquire", InputDigest: digest("new-acquire"), BindingID: binding.ID, Operation: "controller.acquire", ExpectedRevision: binding.Revision})
	if err != nil {
		t.Fatal(err)
	}
	newIdentity := nativeIdentity(31)
	if err := state.RecordNativeProcess(ctx, binding.ID, acquisition.CommandID, newIdentity); !errors.Is(err, ErrAlreadyAcquired) {
		t.Fatalf("unexited writer overwritten: %v", err)
	}
	assertNativeProcess(t, state, old)
	if err := state.MarkNativeProcessExited(ctx, binding.ID, old.AcquisitionID); err != nil {
		t.Fatal(err)
	}
	if err := state.RecordNativeProcess(ctx, binding.ID, acquisition.CommandID, newIdentity); err != nil {
		t.Fatal(err)
	}
	want := NativeProcessRecord{BindingID: binding.ID, CommandID: acquisition.CommandID, AcquisitionID: AcquisitionID(acquisition), Identity: newIdentity}
	if want.AcquisitionID != "cmd_process_acquire/7" {
		t.Fatalf("wrong reservation revision: %s", want.AcquisitionID)
	}
	if err := state.MarkNativeProcessExited(ctx, binding.ID, old.AcquisitionID); !errors.Is(err, ErrCommandConflict) {
		t.Fatalf("stale exit accepted: %v", err)
	}
	if err := state.RecordNativeProcess(ctx, binding.ID, original.CommandID, old.Identity); !errors.Is(err, ErrReserved) {
		t.Fatalf("old writer replay accepted: %v", err)
	}
	assertNativeProcess(t, state, want)
	unknown, err := state.Complete(ctx, acquisition.CommandID, "outcome_unknown", Patch{})
	if err != nil {
		t.Fatal(err)
	}
	// Reproduces an old observer finishing after a new acquisition: even the
	// freshly read binding revision must not admit the old process exit proof.
	if _, err := state.ReconcileRecordedControllerAbsent(ctx, binding.ID, unknown.Revision, old.AcquisitionID); !errors.Is(err, ErrCommandConflict) {
		t.Fatalf("old exit proof cleared newer unknown controller: %v", err)
	}
	assertBindingUnchanged(t, state, unknown)
	if _, err := state.ReconcileRecordedControllerAbsent(ctx, binding.ID, unknown.Revision, want.AcquisitionID); !errors.Is(err, ErrCommandConflict) {
		t.Fatalf("unexited current process cleared unknown controller: %v", err)
	}
	assertBindingUnchanged(t, state, unknown)
	if err := state.MarkNativeProcessExited(ctx, binding.ID, want.AcquisitionID); err != nil {
		t.Fatal(err)
	}
	want.Exited = true
	assertNativeProcess(t, state, want)
	if _, err := state.ReconcileRecordedControllerAbsent(ctx, binding.ID, unknown.Revision, old.AcquisitionID); !errors.Is(err, ErrCommandConflict) {
		t.Fatalf("old acquisition consumed newer exited record: %v", err)
	}
	assertBindingUnchanged(t, state, unknown)
	resolved, err := state.ReconcileRecordedControllerAbsent(ctx, binding.ID, unknown.Revision, want.AcquisitionID)
	if err != nil || resolved.ControllerState != "none" || resolved.TurnState != "idle" || resolved.Revision != unknown.Revision+1 || resolved.NativeLocator != unknown.NativeLocator || resolved.MemberID != unknown.MemberID {
		t.Fatalf("current recorded exit failed: %+v err=%v", resolved, err)
	}
	assertNativeProcess(t, state, want)
}

func TestNativeProcessRecordedAbsenceRejectsMissingEvidenceWithoutChangingExplicitAPI(t *testing.T) {
	ctx := context.Background()
	state := testStore(t, testProjectID)
	binding, journal, _, err := state.CreateEnroll(ctx, enroll("cmd_process_no_record", "exact-unrecorded-process"))
	if err != nil {
		t.Fatal(err)
	}
	unknown, err := state.Complete(ctx, journal.CommandID, "outcome_unknown", Patch{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := state.ReconcileRecordedControllerAbsent(ctx, binding.ID, unknown.Revision, AcquisitionID(journal)); !errors.Is(err, ErrCommandConflict) {
		t.Fatalf("missing process proof accepted: %v", err)
	}
	assertBindingUnchanged(t, state, unknown)
	if _, err := state.ReconcileRecordedControllerAbsent(ctx, binding.ID, unknown.Revision, ""); err == nil {
		t.Fatal("empty acquisition identity bypassed record guard")
	}
	assertBindingUnchanged(t, state, unknown)
	if _, err := state.ReconcileControllerAbsent(ctx, binding.ID, unknown.Revision, EvidenceOwnedProcessAbsent); err != nil {
		t.Fatalf("explicit live-proof API changed: %v", err)
	}
}

func TestNativeProcessSchemaRejectsPreviousVersionWithoutMigration(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "state.sqlite3")
	state, err := Open(ctx, path, testProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := state.db.Exec(`PRAGMA user_version=8`); err != nil {
		t.Fatal(err)
	}
	if err := state.Close(); err != nil {
		t.Fatal(err)
	}
	if reopened, err := Open(ctx, path, testProjectID); err == nil || reopened != nil || !strings.Contains(err.Error(), "incompatible") {
		if reopened != nil {
			_ = reopened.Close()
		}
		t.Fatalf("previous schema accepted or migrated: state=%v err=%v", reopened, err)
	}
}

func assertNativeProcess(t *testing.T, state *Store, want NativeProcessRecord) {
	t.Helper()
	got, found, err := state.NativeProcess(context.Background(), want.BindingID)
	if err != nil || !found || got != want {
		t.Fatalf("native process: got=%+v want=%+v found=%v err=%v", got, want, found, err)
	}
}

func TestNativeProcessProblemOnlyUpdatesExactUnknownControllerSummary(t *testing.T) {
	ctx := context.Background()
	state := testStore(t, testProjectID)
	binding, claim, owner := reserveOwner(t, state, "cmd_process_problem")
	identity := nativeIdentity(42)
	if err := state.RecordNativeProcess(ctx, binding.ID, claim.CommandID, identity); err != nil {
		t.Fatal(err)
	}
	if _, err := state.PrepareControlClaim(ctx, claim); err != nil {
		t.Fatal(err)
	}
	if _, err := state.RecordControlOwner(ctx, binding.ID, claim.AcquisitionID, "member-problem", owner); err != nil {
		t.Fatal(err)
	}
	if err := state.Advance(ctx, claim.CommandID, "reserved", "onboarding_requested"); err != nil {
		t.Fatal(err)
	}
	if err := state.RecordMemberEvidence(ctx, claim.CommandID, "member-problem"); err != nil {
		t.Fatal(err)
	}
	observedAt := "2026-10-02T12:00:00Z"
	healthy, err := state.Complete(ctx, claim.CommandID, "succeeded", Patch{EffectiveSettings: &Settings{ObservedAt: &observedAt}})
	if err != nil {
		t.Fatal(err)
	}
	const summary = "the captured native process is still running; recovery is waiting"
	if err := state.RecordNativeProcessProblem(ctx, binding.ID, claim.AcquisitionID, summary); err != nil {
		t.Fatalf("healthy no-op: %v", err)
	}
	assertBindingUnchanged(t, state, healthy)
	affected, err := state.BeginRestartReconciliation(ctx)
	if err != nil || len(affected) != 1 {
		t.Fatalf("restart: %+v err=%v", affected, err)
	}
	before, err := state.Get(ctx, binding.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := state.RecordNativeProcessProblem(ctx, binding.ID, claim.AcquisitionID, summary); err != nil {
		t.Fatal(err)
	}
	want := before
	want.AvailabilitySummary = summary
	assertBindingUnchanged(t, state, want)
	if err := state.RecordNativeProcessProblem(ctx, binding.ID, claim.AcquisitionID, summary); err != nil {
		t.Fatal(err)
	}
	assertBindingUnchanged(t, state, want)
	if err := state.RecordNativeProcessProblem(ctx, binding.ID, "cmd_stale_acquisition/1", "stale problem"); !errors.Is(err, ErrCommandConflict) {
		t.Fatalf("stale problem accepted: %v", err)
	}
	assertBindingUnchanged(t, state, want)
	if err := state.RecordNativeProcessProblem(ctx, "binding_missing", claim.AcquisitionID, summary); !errors.Is(err, ErrCommandConflict) {
		t.Fatalf("missing process accepted: %v", err)
	}
	for _, invalid := range []string{"", " padded summary ", strings.Repeat("x", 1025), "embedded\x00byte"} {
		if err := state.RecordNativeProcessProblem(ctx, binding.ID, claim.AcquisitionID, invalid); err == nil {
			t.Fatalf("invalid summary accepted: %q", invalid)
		}
		assertBindingUnchanged(t, state, want)
	}
	assertNativeProcess(t, state, NativeProcessRecord{BindingID: binding.ID, CommandID: claim.CommandID, AcquisitionID: claim.AcquisitionID, Identity: identity})
	if err := state.MarkNativeProcessExited(ctx, binding.ID, claim.AcquisitionID); err != nil {
		t.Fatal(err)
	}
	resolved, err := state.ReconcileRecordedControllerAbsent(ctx, binding.ID, want.Revision, claim.AcquisitionID)
	if err != nil || resolved.ControllerState != "none" || resolved.AvailabilitySummary != "" || !reflect.DeepEqual(resolved.ControlOwner, want.ControlOwner) {
		t.Fatalf("verified absence did not clear obsolete summary: %+v err=%v", resolved, err)
	}
	if err := state.RecordNativeProcessProblem(ctx, binding.ID, claim.AcquisitionID, summary); err != nil {
		t.Fatalf("resolved no-op: %v", err)
	}
	assertBindingUnchanged(t, state, resolved)
}

func assertBindingUnchanged(t *testing.T, state *Store, want Binding) {
	t.Helper()
	got, err := state.Get(context.Background(), want.ID)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("binding changed: got=%+v want=%+v err=%v", got, want, err)
	}
}
