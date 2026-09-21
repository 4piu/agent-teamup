package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const testProjectID = "prj_0123456789abcdefghjkmnpqrs"

func TestReplayDigestConflictAndOriginLookup(t *testing.T) {
	s := testStore(t, testProjectID)
	req := spawn("cmd_one")
	b, j, replay, err := s.CreateSpawn(context.Background(), req)
	if err != nil || replay || j.BindingID != b.ID {
		t.Fatalf("create: %v %v", replay, err)
	}
	b2, _, replay, err := s.CreateSpawn(context.Background(), req)
	if err != nil || !replay || b2.ID != b.ID {
		t.Fatalf("replay: %v %v", replay, err)
	}
	req.InputDigest = digest("different")
	if _, _, _, err = s.CreateSpawn(context.Background(), req); !errors.Is(err, ErrCommandConflict) {
		t.Fatalf("conflict=%v", err)
	}
	found, err := s.GetByOrigin(context.Background(), "cmd_one")
	if err != nil || found.ID != b.ID {
		t.Fatalf("origin lookup: %v", err)
	}
}

func TestNativeIdentityCollision(t *testing.T) {
	s := testStore(t, testProjectID)
	b1, _, _, _ := s.CreateSpawn(context.Background(), spawn("cmd_one"))
	b2, _, _, _ := s.CreateSpawn(context.Background(), spawn("cmd_two"))
	if err := s.SetNativeIdentity(context.Background(), "cmd_one", "codex-root", "thread-1"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetNativeIdentity(context.Background(), "cmd_two", "codex-root", "thread-1"); !errors.Is(err, ErrIdentity) {
		t.Fatalf("collision=%v (%s %s)", err, b1.ID, b2.ID)
	}
}

func TestIdentityIdempotencyAndPhaseCAS(t *testing.T) {
	s := testStore(t, testProjectID)
	request := spawn("cmd_phase")
	binding, _, _, err := s.CreateSpawn(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.SetNativeIdentity(context.Background(), request.CommandID, request.SubjectNamespace, "thread-phase"); err != nil {
		t.Fatal(err)
	}
	afterFirst, _ := s.Get(context.Background(), binding.ID)
	if err = s.SetNativeIdentity(context.Background(), request.CommandID, request.SubjectNamespace, "thread-phase"); err != nil {
		t.Fatal(err)
	}
	afterSecond, _ := s.Get(context.Background(), binding.ID)
	if afterSecond.Revision != afterFirst.Revision {
		t.Fatalf("idempotent identity advanced revision %d -> %d", afterFirst.Revision, afterSecond.Revision)
	}
	var group sync.WaitGroup
	results := make(chan error, 2)
	for _, next := range []string{"correlation_observed", "onboarding_terminal"} {
		group.Add(1)
		go func(next string) {
			defer group.Done()
			results <- s.Advance(context.Background(), request.CommandID, "native_identity_recorded", next)
		}(next)
	}
	group.Wait()
	close(results)
	success, conflict := 0, 0
	for err := range results {
		if err == nil {
			success++
		} else if errors.Is(err, ErrPhase) {
			conflict++
		} else {
			t.Fatalf("advance=%v", err)
		}
	}
	if success != 1 || conflict != 1 {
		t.Fatalf("phase results success=%d conflict=%d", success, conflict)
	}
	afterAdvance, _ := s.Get(context.Background(), binding.ID)
	if afterAdvance.Revision != afterSecond.Revision+1 {
		t.Fatalf("phase revision=%d want %d", afterAdvance.Revision, afterSecond.Revision+1)
	}
}

func TestReplayChecksOperationTargetAndTerminalEquivalence(t *testing.T) {
	s := testStore(t, testProjectID)
	spawnRequest := spawn("cmd_spawn_replay")
	binding, _, _, err := s.CreateSpawn(context.Background(), spawnRequest)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err = s.Reserve(context.Background(), MutationRequest{CommandID: spawnRequest.CommandID, InputDigest: spawnRequest.InputDigest, BindingID: binding.ID, Operation: "controller.acquire", ExpectedRevision: binding.Revision}); !errors.Is(err, ErrCommandConflict) {
		t.Fatalf("operation replay=%v", err)
	}
	if err = s.SetNativeIdentity(context.Background(), spawnRequest.CommandID, spawnRequest.SubjectNamespace, "thread-replay"); err != nil {
		t.Fatal(err)
	}
	member := "member-replay"
	result := json.RawMessage(`{"ok":true}`)
	if _, err = s.Complete(context.Background(), spawnRequest.CommandID, "succeeded", Patch{MemberID: &member, Result: result}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Complete(context.Background(), spawnRequest.CommandID, "succeeded", Patch{MemberID: &member, Result: json.RawMessage(`{"ok":true}`)}); err != nil {
		t.Fatalf("equivalent replay=%v", err)
	}
	if _, err = s.Complete(context.Background(), spawnRequest.CommandID, "succeeded", Patch{MemberID: &member, Result: json.RawMessage(`{"ok":false}`)}); !errors.Is(err, ErrCommandConflict) {
		t.Fatalf("result conflict=%v", err)
	}
	if _, err = s.Complete(context.Background(), spawnRequest.CommandID, "failed", Patch{FailureCode: "x", FailureSummary: "x"}); !errors.Is(err, ErrCommandConflict) {
		t.Fatalf("terminal conflict=%v", err)
	}
}

func TestMutationReplayRejectsDifferentBindingTarget(t *testing.T) {
	s := testStore(t, testProjectID)
	first := managed(t, s, "cmd_first_target")
	second := managed(t, s, "cmd_second_target")
	request := MutationRequest{CommandID: "cmd_target_replay", InputDigest: digest("target"), BindingID: first.ID, Operation: "controller.release", ExpectedRevision: first.Revision}
	if _, _, _, err := s.Reserve(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	request.BindingID = second.ID
	request.ExpectedRevision = second.Revision
	if _, _, _, err := s.Reserve(context.Background(), request); !errors.Is(err, ErrCommandConflict) {
		t.Fatalf("target replay=%v", err)
	}
}

func TestPatchAndSuccessInvariants(t *testing.T) {
	s := testStore(t, testProjectID)
	request := spawn("cmd_invariants")
	binding, _, _, _ := s.CreateSpawn(context.Background(), request)
	bad := "invalid"
	if _, err := s.Complete(context.Background(), request.CommandID, "failed", Patch{ControllerState: &bad}); err == nil {
		t.Fatal("invalid enum accepted")
	}
	locator := "thread-bypass"
	if _, err := s.Complete(context.Background(), request.CommandID, "failed", Patch{NativeLocator: &locator}); !errors.Is(err, ErrIdentity) {
		t.Fatalf("locator patch=%v", err)
	}
	member := "member"
	if _, err := s.Complete(context.Background(), request.CommandID, "succeeded", Patch{MemberID: &member, Result: json.RawMessage(`{}`)}); !errors.Is(err, ErrUnsafeState) {
		t.Fatalf("spawn without identity=%v", err)
	}
	if err := s.SetNativeIdentity(context.Background(), request.CommandID, request.SubjectNamespace, "thread-invariants"); err != nil {
		t.Fatal(err)
	}
	managedBinding, err := s.Complete(context.Background(), request.CommandID, "succeeded", Patch{MemberID: &member, Result: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	reserved, _, _, err := s.Reserve(context.Background(), MutationRequest{CommandID: "cmd_release_invariants", InputDigest: digest("release-invariants"), BindingID: binding.ID, Operation: "controller.release", ExpectedRevision: managedBinding.Revision})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.SetNativeIdentity(context.Background(), "cmd_release_invariants", request.SubjectNamespace, "thread-invariants"); !errors.Is(err, ErrPhase) {
		t.Fatalf("release identity write=%v", err)
	}
	ready := "ready"
	if _, err = s.Complete(context.Background(), "cmd_release_invariants", "succeeded", Patch{ControllerState: &ready}); !errors.Is(err, ErrUnsafeState) {
		t.Fatalf("bad release projection=%v", err)
	}
	if current, _ := s.Get(context.Background(), binding.ID); current.Revision != reserved.Revision || current.ActiveCommandID != "cmd_release_invariants" {
		t.Fatal("rejected terminal mutated reservation")
	}
}

func TestRevisionRaceAndReleaseAttachmentUnknown(t *testing.T) {
	s := testStore(t, testProjectID)
	b := managed(t, s, "cmd_spawn")
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, id := range []string{"cmd_release_a", "cmd_release_b"} {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			_, _, _, e := s.Reserve(context.Background(), MutationRequest{CommandID: id, InputDigest: digest(id), BindingID: b.ID, Operation: "controller.release", ExpectedRevision: b.Revision})
			errs <- e
		}(id)
	}
	wg.Wait()
	close(errs)
	success := 0
	var winner string
	for e := range errs {
		if e == nil {
			success++
		} else if !errors.Is(e, ErrRevision) && !errors.Is(e, ErrReserved) {
			t.Fatalf("race=%v", e)
		}
	}
	if success != 1 {
		t.Fatalf("successes=%d", success)
	}
	current, _ := s.Get(context.Background(), b.ID)
	winner = current.ActiveCommandID
	done, err := s.Complete(context.Background(), winner, "succeeded", Patch{Result: json.RawMessage(`{"ok":true}`)})
	if err != nil {
		t.Fatal(err)
	}
	if done.ControllerState != "none" || done.AttachmentState != "unknown" || done.ActiveCommandID != "" {
		t.Fatalf("release=%+v", done)
	}
}

func TestUnknownClearsReservationButFencesEffects(t *testing.T) {
	s := testStore(t, testProjectID)
	b := managed(t, s, "cmd_spawn")
	reserved, _, _, err := s.Reserve(context.Background(), MutationRequest{CommandID: "cmd_release", InputDigest: digest("release"), BindingID: b.ID, Operation: "controller.release", ExpectedRevision: b.Revision})
	if err != nil {
		t.Fatal(err)
	}
	unknown, err := s.Complete(context.Background(), "cmd_release", "outcome_unknown", Patch{})
	if err != nil {
		t.Fatal(err)
	}
	if unknown.ActiveCommandID != "" || unknown.ControllerState != "unknown" || unknown.TurnState != "unknown" {
		t.Fatalf("unknown=%+v", unknown)
	}
	_, _, _, err = s.Reserve(context.Background(), MutationRequest{CommandID: "cmd_again", InputDigest: digest("again"), BindingID: b.ID, Operation: "controller.acquire", ExpectedRevision: unknown.Revision})
	if !errors.Is(err, ErrUnsafeState) {
		t.Fatalf("unsafe reserve=%v; reserved rev=%d", err, reserved.Revision)
	}
}

func TestPartialSpawnLookupAndReconciliationEvidence(t *testing.T) {
	s := testStore(t, testProjectID)
	b, _, _, _ := s.CreateSpawn(context.Background(), spawn("cmd_failed"))
	failed, err := s.ReconcileAbandoned(context.Background(), "cmd_failed", EvidenceNoEffect, Patch{FailureCode: "no_effect", FailureSummary: "fixture"})
	if err != nil || failed.BindingState != "failed" {
		t.Fatalf("failed=%+v %v", failed, err)
	}
	if failed.LastFailure == nil || failed.LastFailure.Code != "no_effect" {
		t.Fatalf("last failure=%+v", failed.LastFailure)
	}
	if found, err := s.GetByOrigin(context.Background(), "cmd_failed"); err != nil || found.ID != b.ID {
		t.Fatalf("lookup=%+v %v", found, err)
	}
	if _, err = s.ReconcileAbandoned(context.Background(), "missing", Evidence("guess"), Patch{}); err == nil {
		t.Fatal("accepted unclassified evidence")
	}
	unknownBinding, _, _, err := s.CreateSpawn(context.Background(), spawn("cmd_unknown"))
	if err != nil {
		t.Fatal(err)
	}
	unknown, err := s.ReconcileAbandoned(context.Background(), "cmd_unknown", EvidenceUnknown, Patch{})
	if err != nil {
		t.Fatal(err)
	}
	if found, err := s.GetByOrigin(context.Background(), "cmd_unknown"); err != nil || found.ID != unknownBinding.ID || unknown.ControllerState != "unknown" || unknown.ActiveCommandID != "" {
		t.Fatalf("unknown partial=%+v lookup=%+v %v", unknown, found, err)
	}
}

func TestAlreadyReleasedIsJournaledNoOp(t *testing.T) {
	s := testStore(t, testProjectID)
	b := managed(t, s, "cmd_spawn")
	reserved, _, _, err := s.Reserve(context.Background(), MutationRequest{CommandID: "cmd_release", InputDigest: digest("release"), BindingID: b.ID, Operation: "controller.release", ExpectedRevision: b.Revision})
	if err != nil {
		t.Fatal(err)
	}
	released, err := s.Complete(context.Background(), "cmd_release", "succeeded", Patch{})
	if err != nil {
		t.Fatal(err)
	}
	_, journal, replay, err := s.Reserve(context.Background(), MutationRequest{CommandID: "cmd_noop", InputDigest: digest("noop"), BindingID: b.ID, Operation: "controller.release", ExpectedRevision: released.Revision})
	if err != nil || replay || journal.Terminal != "succeeded" {
		t.Fatalf("no-op=%+v %v %v", journal, replay, err)
	}
	after, _ := s.Get(context.Background(), b.ID)
	if after.Revision != released.Revision || after.ActiveCommandID != "" {
		t.Fatalf("changed no-op: reserved=%d after=%+v", reserved.Revision, after)
	}
}

func TestListProjectionAndProjectBindingOnReopen(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "state.sqlite3")
	s, err := Open(context.Background(), path, testProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("database mode=%v %v", info.Mode().Perm(), err)
	}
	managed(t, s, "cmd_one")
	managed(t, s, "cmd_two")
	page, next, err := s.List(context.Background(), "", 1)
	if err != nil || len(page) != 1 || next == "" {
		t.Fatalf("list=%d %q %v", len(page), next, err)
	}
	projection := page[0].Projection()
	expectedHash := sha256.Sum256([]byte(page[0].AdapterID + "\x00" + page[0].SubjectNamespace + "\x00" + page[0].NativeLocator))
	expectedRef := "sha256:" + hex.EncodeToString(expectedHash[:])
	if projection.NativeConversationRef == nil || *projection.NativeConversationRef != expectedRef {
		t.Fatalf("native ref=%v want %s", projection.NativeConversationRef, expectedRef)
	}
	encoded, _ := json.Marshal(projection)
	if json.Valid(encoded) == false || projection.BindingID == "" {
		t.Fatalf("projection=%s", encoded)
	}
	var document map[string]any
	if err := json.Unmarshal(encoded, &document); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"binding_id", "origin_command_id", "revision", "binding_state", "profile_id", "workspace", "member_id", "adapter_id", "adapter_version", "subject_namespace", "native_conversation_ref", "requested_settings", "effective_settings", "conversation_state", "controller_state", "turn_state", "attachment_state", "availability", "timestamps", "last_failure"} {
		if _, ok := document[key]; !ok {
			t.Fatalf("projection omits %s: %s", key, encoded)
		}
	}
	availability := document["availability"].(map[string]any)
	for _, key := range []string{"code", "observed_at", "retry_at", "summary"} {
		if _, ok := availability[key]; !ok {
			t.Fatalf("availability omits %s", key)
		}
	}
	s.Close()
	reopened, err := Open(context.Background(), path, testProjectID)
	if err != nil {
		t.Fatal(err)
	}
	reopened.Close()
	if _, err = Open(context.Background(), path, "prj_1123456789abcdefghjkmnpqrs"); err == nil {
		t.Fatal("cross-project reopen accepted")
	}
}

func TestOpenRejectsUnsafePathsProjectsAndNewerSchemaWithoutMigration(t *testing.T) {
	ctx := context.Background()
	private := t.TempDir()
	if err := os.Chmod(private, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(ctx, filepath.Join(private, "bad.sqlite3"), "not-a-project"); err == nil {
		t.Fatal("invalid project accepted")
	}
	public := t.TempDir()
	if err := os.Chmod(public, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(ctx, filepath.Join(public, "state.sqlite3"), testProjectID); err == nil {
		t.Fatal("public parent accepted")
	}
	real := t.TempDir()
	if err := os.Chmod(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "linked")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(ctx, filepath.Join(link, "state.sqlite3"), testProjectID); err == nil {
		t.Fatal("symlink parent accepted")
	}
	path := filepath.Join(private, "newer.sqlite3")
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	file.Close()
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: path}).String())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`PRAGMA user_version=99`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if _, err = Open(ctx, path, testProjectID); err == nil {
		t.Fatal("newer schema accepted")
	}
	db, err = sql.Open("sqlite", (&url.URL{Scheme: "file", Path: path}).String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version, count int
	if err = db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if err = db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name IN ('manager_meta','bindings','journals')`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if version != 99 || count != 0 {
		t.Fatalf("newer database mutated: version=%d tables=%d", version, count)
	}
}

func TestSpawnValidationBoundsAndObjectSnapshot(t *testing.T) {
	s := testStore(t, testProjectID)
	tests := []SpawnRequest{spawn("cmd_valid_array"), spawn("cmd_missing_version"), spawn("cmd_oversized")}
	tests[0].ProfileSnapshot = json.RawMessage(`[]`)
	tests[1].AdapterVersion = ""
	tests[2].ProfileSnapshot = json.RawMessage(`{"value":"` + strings.Repeat("x", maximumProfileSnapshot) + `"}`)
	for index, request := range tests {
		if _, _, _, err := s.CreateSpawn(context.Background(), request); err == nil {
			t.Fatalf("invalid spawn %d accepted", index)
		}
	}
}

func testStore(t *testing.T, project string) *Store {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := Open(context.Background(), filepath.Join(dir, "state.sqlite3"), project)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}
func spawn(command string) SpawnRequest {
	return SpawnRequest{CommandID: command, InputDigest: digest(command), ProfileID: "default", AdapterID: "codex-app-server", AdapterVersion: "0.153.4", SubjectNamespace: "codex-root", Workspace: "/tmp/project", ProfileSnapshot: json.RawMessage(`{"model":"luna","reasoning_effort":"low","sandbox":"danger-full-access"}`)}
}
func managed(t *testing.T, s *Store, command string) Binding {
	t.Helper()
	b, _, _, err := s.CreateSpawn(context.Background(), spawn(command))
	if err != nil {
		t.Fatal(err)
	}
	if err = s.SetNativeIdentity(context.Background(), command, "codex-root", "thread-"+command); err != nil {
		t.Fatal(err)
	}
	member := "member-" + command
	b, err = s.Complete(context.Background(), command, "succeeded", Patch{MemberID: &member, Result: json.RawMessage(`{"ok":true}`)})
	if err != nil {
		t.Fatal(err)
	}
	return b
}
func digest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}
