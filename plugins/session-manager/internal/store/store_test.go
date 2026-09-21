package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestReplayDigestConflictAndOriginLookup(t *testing.T) {
	s := testStore(t, "project-a")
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
	s := testStore(t, "project-a")
	b1, _, _, _ := s.CreateSpawn(context.Background(), spawn("cmd_one"))
	b2, _, _, _ := s.CreateSpawn(context.Background(), spawn("cmd_two"))
	if err := s.SetNativeIdentity(context.Background(), "cmd_one", "codex-root", "thread-1"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetNativeIdentity(context.Background(), "cmd_two", "codex-root", "thread-1"); !errors.Is(err, ErrIdentity) {
		t.Fatalf("collision=%v (%s %s)", err, b1.ID, b2.ID)
	}
}

func TestRevisionRaceAndReleaseAttachmentUnknown(t *testing.T) {
	s := testStore(t, "project-a")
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
	s := testStore(t, "project-a")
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
	s := testStore(t, "project-a")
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
	s := testStore(t, "project-a")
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
	path := filepath.Join(dir, "state.sqlite3")
	s, err := Open(context.Background(), path, "project-a")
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
	reopened, err := Open(context.Background(), path, "project-a")
	if err != nil {
		t.Fatal(err)
	}
	reopened.Close()
	if _, err = Open(context.Background(), path, "project-b"); err == nil {
		t.Fatal("cross-project reopen accepted")
	}
}

func testStore(t *testing.T, project string) *Store {
	t.Helper()
	s, err := Open(context.Background(), filepath.Join(t.TempDir(), "state.sqlite3"), project)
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
