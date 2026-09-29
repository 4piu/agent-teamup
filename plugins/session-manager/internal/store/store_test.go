package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const testProjectID = "prj_0123456789abcdefghjkmnpqrs"

func TestCreateEnrollAtomicallyReservesPrivateIdentityAndAdoptedSettings(t *testing.T) {
	s := testStore(t, testProjectID)
	request := enroll("cmd_enroll", "thread-private-enrollment")
	binding, journal, replay, err := s.CreateEnroll(context.Background(), request)
	if err != nil || replay {
		t.Fatalf("create enrollment: binding=%+v journal=%+v replay=%v err=%v", binding, journal, replay, err)
	}
	if binding.OriginCommandID != request.CommandID || binding.NativeLocator != request.NativeLocator || binding.BindingState != "creating" || binding.ControllerState != "starting" || binding.ActiveCommandID != request.CommandID {
		t.Fatalf("reserved binding=%+v", binding)
	}
	if !settingsEqual(binding.RequestedSettings, request.RequestedSettings) || !jsonEquivalent(binding.ProfileSnapshot, request.ProfileSnapshot) {
		t.Fatalf("adopted settings/profile were not retained: settings=%+v profile=%s", binding.RequestedSettings, binding.ProfileSnapshot)
	}
	if journal.Operation != "worker.enroll" || journal.BindingID != binding.ID || journal.Phase != "reserved" || journal.Terminal != "" {
		t.Fatalf("enrollment journal=%+v", journal)
	}

	projection := binding.Projection()
	wantRef := request.NativeLocator
	if projection.NativeConversationID == nil || *projection.NativeConversationID != wantRef {
		t.Fatalf("native ref=%v want %s", projection.NativeConversationID, wantRef)
	}
	public, err := json.Marshal(projection)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(public), request.NativeLocator) {
		t.Fatalf("public projection omitted exact native ID: %s", public)
	}
}

func TestCreateEnrollReplayAndConflictAreBoundToExactReservation(t *testing.T) {
	s := testStore(t, testProjectID)
	request := enroll("cmd_enroll_replay", "thread-enroll-replay")
	first, _, replay, err := s.CreateEnroll(context.Background(), request)
	if err != nil || replay {
		t.Fatalf("create: replay=%v err=%v", replay, err)
	}
	second, secondJournal, replay, err := s.CreateEnroll(context.Background(), request)
	if err != nil || !replay || second.ID != first.ID || secondJournal.Operation != "worker.enroll" {
		t.Fatalf("replay: binding=%+v journal=%+v replay=%v err=%v", second, secondJournal, replay, err)
	}
	relocated := request
	relocated.Workspace = "/tmp/relocated-project"
	relocated.ProfileSnapshot = json.RawMessage(`{"model":"terra","reasoning_effort":"medium","sandbox":"danger-full-access","workspace":"/tmp/relocated-project"}`)
	if replayed, _, wasReplay, replayErr := s.CreateEnroll(context.Background(), relocated); replayErr != nil || !wasReplay || replayed.ID != first.ID {
		t.Fatalf("relocated replay: binding=%+v replay=%v err=%v", replayed, wasReplay, replayErr)
	}

	differentDigest := request
	differentDigest.InputDigest = digest("different enrollment input")
	if _, _, _, err = s.CreateEnroll(context.Background(), differentDigest); !errors.Is(err, ErrCommandConflict) {
		t.Fatalf("digest conflict=%v", err)
	}
	differentLocator := request
	differentLocator.NativeLocator = "thread-different"
	if _, _, _, err = s.CreateEnroll(context.Background(), differentLocator); !errors.Is(err, ErrCommandConflict) {
		t.Fatalf("locator conflict with reused digest=%v", err)
	}
	differentProfile := request
	differentProfile.ProfileID = "other"
	if _, _, _, err = s.CreateEnroll(context.Background(), differentProfile); !errors.Is(err, ErrCommandConflict) {
		t.Fatalf("profile conflict with reused digest=%v", err)
	}
	if _, _, _, err = s.CreateSpawn(context.Background(), SpawnRequest{
		CommandID: request.CommandID, InputDigest: request.InputDigest, ProfileID: request.ProfileID,
		AdapterID: request.AdapterID, AdapterVersion: request.AdapterVersion,
		SubjectNamespace: request.SubjectNamespace, Workspace: request.Workspace,
		ProfileSnapshot: request.ProfileSnapshot,
	}); !errors.Is(err, ErrCommandConflict) {
		t.Fatalf("operation conflict=%v", err)
	}
}

func TestConcurrentEnrollmentsReserveOneBindingBeforeNativeEffect(t *testing.T) {
	s := testStore(t, testProjectID)
	const contenders = 12
	results := make(chan error, contenders)
	var group sync.WaitGroup
	for index := 0; index < contenders; index++ {
		group.Add(1)
		go func(index int) {
			defer group.Done()
			request := enroll(fmt.Sprintf("cmd_enroll_race_%d", index), "thread-enroll-race")
			_, _, _, err := s.CreateEnroll(context.Background(), request)
			results <- err
		}(index)
	}
	group.Wait()
	close(results)
	successes, collisions := 0, 0
	for err := range results {
		switch {
		case err == nil:
			successes++
		case errors.Is(err, ErrIdentity):
			collisions++
		default:
			t.Fatalf("unexpected enrollment result: %v", err)
		}
	}
	if successes != 1 || collisions != contenders-1 {
		t.Fatalf("successes=%d collisions=%d", successes, collisions)
	}
	var bindings, journals int
	if err := s.db.QueryRow(`SELECT count(*) FROM bindings WHERE native_locator='thread-enroll-race'`).Scan(&bindings); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT count(*) FROM journals WHERE operation='worker.enroll'`).Scan(&journals); err != nil {
		t.Fatal(err)
	}
	if bindings != 1 || journals != 1 {
		t.Fatalf("losing transactions leaked records: bindings=%d journals=%d", bindings, journals)
	}
}

func TestEnrollmentIdentityCollidesWithSpawnBinding(t *testing.T) {
	s := testStore(t, testProjectID)
	spawnRequest := spawn("cmd_spawn_before_enroll")
	if _, _, _, err := s.CreateSpawn(context.Background(), spawnRequest); err != nil {
		t.Fatal(err)
	}
	beginThreadStart(t, s, spawnRequest.CommandID)
	if err := s.SetNativeIdentity(context.Background(), spawnRequest.CommandID, spawnRequest.SubjectNamespace, "thread-shared-origin"); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.CreateEnroll(context.Background(), enroll("cmd_enroll_after_spawn", "thread-shared-origin")); !errors.Is(err, ErrIdentity) {
		t.Fatalf("enrollment did not preserve cross-origin native uniqueness: %v", err)
	}
	var count int
	if err := s.db.QueryRow(`SELECT count(*) FROM bindings WHERE native_locator='thread-shared-origin'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("identity count=%d err=%v", count, err)
	}
}

func TestEnrollCompletionUsesExistingEvidencePathWithoutLeakingLocator(t *testing.T) {
	s := testStore(t, testProjectID)
	request := enroll("cmd_enroll_complete", "thread-enroll-complete")
	binding, _, _, err := s.CreateEnroll(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Advance(context.Background(), request.CommandID, "reserved", "resume_requested"); err != nil {
		t.Fatal(err)
	}
	if err = s.Advance(context.Background(), request.CommandID, "resume_requested", "native_identity_recorded"); err != nil {
		t.Fatal(err)
	}
	if err = s.RecordCorrelation(context.Background(), request.CommandID, "native_identity_recorded", "onboarding_requested", "enroll-correlation"); err != nil {
		t.Fatal(err)
	}
	member := "member-existing"
	if err = s.RecordMemberEvidence(context.Background(), request.CommandID, member); err != nil {
		t.Fatal(err)
	}
	if err = s.RecordMemberEvidence(context.Background(), request.CommandID, member); err != nil {
		t.Fatalf("idempotent member evidence: %v", err)
	}
	observedAt := "2026-09-21T12:00:00Z"
	effective := request.RequestedSettings
	effective.ObservedAt = &observedAt
	wrongModel := "luna"
	wrongEffective := effective
	wrongEffective.Model = &wrongModel
	if _, err = s.Complete(context.Background(), request.CommandID, "succeeded", Patch{EffectiveSettings: &wrongEffective}); !errors.Is(err, ErrUnsafeState) {
		t.Fatalf("accepted mismatched native settings observation: %v", err)
	}
	done, err := s.Complete(context.Background(), request.CommandID, "succeeded", Patch{EffectiveSettings: &effective})
	if err != nil {
		t.Fatal(err)
	}
	if done.ID != binding.ID || done.NativeLocator != request.NativeLocator || done.MemberID != member || done.BindingState != "managed" || done.ControllerState != "ready" || done.AttachmentState != "online" || done.LastAcquiredAt == nil || !settingsEqual(done.EffectiveSettings, effective) {
		t.Fatalf("completed enrollment=%+v", done)
	}
	journal, found, err := s.Journal(context.Background(), request.CommandID)
	if err != nil || !found || journal.Terminal != "succeeded" || !journal.ReportPending {
		t.Fatalf("terminal journal=%+v found=%v err=%v", journal, found, err)
	}
	if !strings.Contains(string(journal.Result), request.NativeLocator) {
		t.Fatalf("terminal result omitted exact native ID: %s", journal.Result)
	}
}

func TestEnrollValidationAndTerminalSafety(t *testing.T) {
	s := testStore(t, testProjectID)
	request := enroll("cmd_enroll_invalid", "thread-enroll-invalid")
	wrongModel := "different"
	request.RequestedSettings.Model = &wrongModel
	if _, _, _, err := s.CreateEnroll(context.Background(), request); err == nil {
		t.Fatal("accepted settings that differ from adopted profile")
	}
	request = enroll("cmd_enroll_bad_locator", " thread-enroll-invalid ")
	if _, _, _, err := s.CreateEnroll(context.Background(), request); err == nil {
		t.Fatal("accepted invalid private locator")
	}

	request = enroll("cmd_enroll_missing_effective", "thread-enroll-missing-effective")
	if _, _, _, err := s.CreateEnroll(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	member := "member-enroll-missing-effective"
	if err := s.Advance(context.Background(), request.CommandID, "reserved", "onboarding_requested"); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordMemberEvidence(context.Background(), request.CommandID, member); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Complete(context.Background(), request.CommandID, "succeeded", Patch{}); !errors.Is(err, ErrUnsafeState) {
		t.Fatalf("success without effective native settings=%v", err)
	}
	failed, err := s.Complete(context.Background(), request.CommandID, "failed", Patch{FailureCode: "provider_unavailable", FailureSummary: "onboarding failed after native effect"})
	if err != nil {
		t.Fatal(err)
	}
	if failed.BindingState != "failed" || failed.ControllerState != "none" || failed.NativeLocator != request.NativeLocator || failed.LastFailure == nil || failed.LastFailure.Code != "provider_unavailable" {
		t.Fatalf("failed enrollment=%+v", failed)
	}
}

func TestDefinitePreEffectEnrollFailureReleasesNativeIdentity(t *testing.T) {
	s := testStore(t, testProjectID)
	request := enroll("cmd_enroll_busy", "thread-enroll-busy")
	if _, _, _, err := s.CreateEnroll(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	if err := s.Advance(context.Background(), request.CommandID, "reserved", "resume_requested"); err != nil {
		t.Fatal(err)
	}
	failed, err := s.Complete(context.Background(), request.CommandID, "failed", Patch{ClearNativeLocator: true, FailureCode: "busy", FailureSummary: "native controller is active"})
	if err != nil || failed.NativeLocator != "" || failed.Projection().NativeConversationID != nil {
		t.Fatalf("failed enrollment retained identity: binding=%+v err=%v", failed, err)
	}
	replayed, _, replay, err := s.CreateEnroll(context.Background(), request)
	if err != nil || !replay || replayed.ID != failed.ID || replayed.NativeLocator != "" {
		t.Fatalf("same-command terminal replay=%+v replay=%v err=%v", replayed, replay, err)
	}
	retry := enroll("cmd_enroll_after_busy", request.NativeLocator)
	if _, _, replay, retryErr := s.CreateEnroll(context.Background(), retry); retryErr != nil || replay {
		t.Fatalf("definite-no-effect failure did not release native identity: replay=%v err=%v", replay, retryErr)
	}
}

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
	beginThreadStart(t, s, "cmd_one")
	beginThreadStart(t, s, "cmd_two")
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
	beginThreadStart(t, s, request.CommandID)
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

func TestCorrelationAndObservedProjectionPersist(t *testing.T) {
	s := testStore(t, testProjectID)
	request := spawn("cmd_observed")
	requestedAccount := "sha256:" + strings.Repeat("1", 64)
	request.ProfileSnapshot = json.RawMessage(`{"model":"luna","reasoning_effort":"low","sandbox":"danger-full-access","account_context":"` + requestedAccount + `"}`)
	binding, _, _, err := s.CreateSpawn(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	beginThreadStart(t, s, request.CommandID)
	if err = s.SetNativeIdentity(context.Background(), request.CommandID, request.SubjectNamespace, "thread-observed"); err != nil {
		t.Fatal(err)
	}
	if err = s.RecordCorrelation(context.Background(), request.CommandID, "native_identity_recorded", "onboarding_requested", "correlation-1"); err != nil {
		t.Fatal(err)
	}
	afterFirst, _ := s.Get(context.Background(), binding.ID)
	if err = s.RecordCorrelation(context.Background(), request.CommandID, "native_identity_recorded", "onboarding_requested", "correlation-1"); err != nil {
		t.Fatalf("idempotent correlation: %v", err)
	}
	afterReplay, _ := s.Get(context.Background(), binding.ID)
	if afterReplay.Revision != afterFirst.Revision {
		t.Fatalf("correlation replay advanced revision %d -> %d", afterFirst.Revision, afterReplay.Revision)
	}
	if err = s.RecordCorrelation(context.Background(), request.CommandID, "native_identity_recorded", "onboarding_requested", "correlation-2"); !errors.Is(err, ErrCommandConflict) {
		t.Fatalf("correlation replacement=%v", err)
	}
	journal, found, err := s.Journal(context.Background(), request.CommandID)
	if err != nil || !found || journal.CorrelationKey != "correlation-1" || journal.Phase != "onboarding_requested" {
		t.Fatalf("journal=%+v found=%v err=%v", journal, found, err)
	}
	member := "member-observed"
	model, effort, sandbox, account := "luna", "low", "danger-full-access", "sha256:"+strings.Repeat("2", 64)
	observedAt := "2026-09-20T21:00:00Z"
	retryAt := "2026-09-20T22:00:00Z"
	summary := "provider observation"
	settings := Settings{Model: &model, ReasoningEffort: &effort, Sandbox: &sandbox, AccountContext: &account, ObservedAt: &observedAt}
	done, err := s.Complete(context.Background(), request.CommandID, "succeeded", Patch{MemberID: &member, EffectiveSettings: &settings, AvailabilityRetryAt: &retryAt, AvailabilitySummary: &summary, Result: json.RawMessage(`{"ok":true}`)})
	if err != nil {
		t.Fatal(err)
	}
	projection := done.Projection()
	if projection.RequestedSettings.AccountContext == nil || *projection.RequestedSettings.AccountContext != requestedAccount || !settingsEqual(projection.EffectiveSettings, settings) || projection.Availability.RetryAt == nil || *projection.Availability.RetryAt != retryAt || projection.Availability.Summary == nil || *projection.Availability.Summary != summary {
		t.Fatalf("observed projection=%+v", projection)
	}
	otherModel := "other"
	settings.Model = &otherModel
	if _, err = s.Complete(context.Background(), request.CommandID, "succeeded", Patch{MemberID: &member, EffectiveSettings: &settings, AvailabilityRetryAt: &retryAt, AvailabilitySummary: &summary, Result: json.RawMessage(`{"ok":true}`)}); !errors.Is(err, ErrCommandConflict) {
		t.Fatalf("conflicting observed replay=%v", err)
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
	beginThreadStart(t, s, spawnRequest.CommandID)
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
	beginThreadStart(t, s, request.CommandID)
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

func TestConfigureUsesOrdinaryReservationAndPersistsSettings(t *testing.T) {
	s := testStore(t, testProjectID)
	binding := managed(t, s, "cmd_configure_base")
	model, effort, sandbox := "terra", "medium", "danger-full-access"
	target := Settings{Model: &model, ReasoningEffort: &effort, Sandbox: &sandbox}

	reserved, journal, replay, err := s.Reserve(context.Background(), MutationRequest{
		CommandID: "cmd_configure", InputDigest: digest("configure"), BindingID: binding.ID,
		Operation: "worker.configure", ExpectedRevision: binding.Revision, TargetSettings: &target,
	})
	if err != nil || replay || journal.Phase != "reserved" || journal.Terminal != "" {
		t.Fatalf("reserve: binding=%+v journal=%+v replay=%v err=%v", reserved, journal, replay, err)
	}
	if reserved.Revision != binding.Revision+1 || reserved.ControllerState != "ready" || reserved.TurnState != "idle" || reserved.ActiveCommandID != "cmd_configure" {
		t.Fatalf("configure reservation=%+v", reserved)
	}
	if err = s.Advance(context.Background(), "cmd_configure", "reserved", "settings_update_requested"); err != nil {
		t.Fatal(err)
	}
	observedAt := "2026-09-21T01:00:00Z"
	effective := target
	effective.ObservedAt = &observedAt
	done, err := s.Complete(context.Background(), "cmd_configure", "succeeded", Patch{RequestedSettings: &target, EffectiveSettings: &effective})
	if err != nil {
		t.Fatal(err)
	}
	if done.Revision != reserved.Revision+2 || !settingsEqual(done.RequestedSettings, target) || !settingsEqual(done.EffectiveSettings, effective) || done.ControllerState != "ready" || done.TurnState != "idle" || done.AttachmentState != "online" {
		t.Fatalf("configured binding=%+v", done)
	}

	// Same-pair commands deliberately use the same durable reservation path;
	// the manager may skip only the effectful native update after fresh reads.
	secondReserved, _, replay, err := s.Reserve(context.Background(), MutationRequest{
		CommandID: "cmd_configure_same", InputDigest: digest("configure-same"), BindingID: done.ID,
		Operation: "worker.configure", ExpectedRevision: done.Revision, TargetSettings: &target,
	})
	if err != nil || replay || secondReserved.Revision != done.Revision+1 {
		t.Fatalf("same-pair reserve=%+v replay=%v err=%v", secondReserved, replay, err)
	}
	secondDone, err := s.Complete(context.Background(), "cmd_configure_same", "succeeded", Patch{RequestedSettings: &target, EffectiveSettings: &effective})
	if err != nil || secondDone.Revision != secondReserved.Revision+1 {
		t.Fatalf("same-pair terminal=%+v err=%v", secondDone, err)
	}
}

func TestConfigurePreservesIndependentStateAxes(t *testing.T) {
	s := testStore(t, testProjectID)
	binding := managed(t, s, "cmd_configure_axes")
	availabilityObservedAt := "2026-09-20T12:00:00Z"
	if _, err := s.db.Exec(`UPDATE bindings SET turn_state='working',attachment_state='unknown',availability_code='quota_exhausted',availability_observed_at=? WHERE id=?`, availabilityObservedAt, binding.ID); err != nil {
		t.Fatal(err)
	}
	binding, err := s.Get(context.Background(), binding.ID)
	if err != nil {
		t.Fatal(err)
	}
	model, effort, sandbox := "terra", "medium", "danger-full-access"
	target := Settings{Model: &model, ReasoningEffort: &effort, Sandbox: &sandbox}
	reserved, _, _, err := s.Reserve(context.Background(), MutationRequest{
		CommandID: "cmd_configure_axes_update", InputDigest: digest("configure-axes"), BindingID: binding.ID,
		Operation: "worker.configure", ExpectedRevision: binding.Revision, TargetSettings: &target,
	})
	if err != nil {
		t.Fatal(err)
	}
	observedAt := "2026-09-21T02:00:00Z"
	effective := target
	effective.ObservedAt = &observedAt
	done, err := s.Complete(context.Background(), "cmd_configure_axes_update", "succeeded", Patch{RequestedSettings: &target, EffectiveSettings: &effective})
	if err != nil {
		t.Fatal(err)
	}
	if done.Revision != reserved.Revision+1 || done.TurnState != "working" || done.AttachmentState != "unknown" || done.AvailabilityCode != "quota_exhausted" || done.AvailabilityObservedAt == nil || done.AvailabilityObservedAt.Format(time.RFC3339Nano) != availabilityObservedAt {
		t.Fatalf("independent axes changed: %+v", done)
	}

	failedReserved, _, _, err := s.Reserve(context.Background(), MutationRequest{
		CommandID: "cmd_configure_axes_failure", InputDigest: digest("configure-axes-failure"), BindingID: binding.ID,
		Operation: "worker.configure", ExpectedRevision: done.Revision, TargetSettings: &target,
	})
	if err != nil {
		t.Fatal(err)
	}
	providerUnavailable := "provider_unavailable"
	failed, err := s.Complete(context.Background(), "cmd_configure_axes_failure", "failed", Patch{
		AvailabilityCode: &providerUnavailable, FailureCode: providerUnavailable, FailureSummary: "fresh provider failure",
	})
	if err != nil {
		t.Fatal(err)
	}
	if failed.Revision != failedReserved.Revision+1 || failed.AvailabilityCode != providerUnavailable || failed.AvailabilityObservedAt == nil || failed.AvailabilityObservedAt.Format(time.RFC3339Nano) == availabilityObservedAt {
		t.Fatalf("fresh failed availability was not timestamped: %+v", failed)
	}
}

func TestConfigureFailureAndUnknownPreserveSafety(t *testing.T) {
	s := testStore(t, testProjectID)
	binding := managed(t, s, "cmd_configure_failure_base")
	model, effort, sandbox := "terra", "medium", "danger-full-access"
	target := Settings{Model: &model, ReasoningEffort: &effort, Sandbox: &sandbox}

	failed, _, _, err := s.Reserve(context.Background(), MutationRequest{
		CommandID: "cmd_configure_failed", InputDigest: digest("configure-failed"), BindingID: binding.ID,
		Operation: "worker.configure", ExpectedRevision: binding.Revision, TargetSettings: &target,
	})
	if err != nil {
		t.Fatal(err)
	}
	failed, err = s.Complete(context.Background(), "cmd_configure_failed", "failed", Patch{FailureCode: "provider_unavailable", FailureSummary: "definite no effect"})
	if err != nil || failed.ControllerState != "ready" || failed.TurnState != "idle" || failed.AttachmentState != "online" || failed.AvailabilityCode != "ready" {
		t.Fatalf("failed configure=%+v err=%v", failed, err)
	}

	reserved, _, _, err := s.Reserve(context.Background(), MutationRequest{
		CommandID: "cmd_configure_unknown", InputDigest: digest("configure-unknown"), BindingID: binding.ID,
		Operation: "worker.configure", ExpectedRevision: failed.Revision, TargetSettings: &target,
	})
	if err != nil {
		t.Fatal(err)
	}
	unknown, err := s.Complete(context.Background(), "cmd_configure_unknown", "outcome_unknown", Patch{
		ConfigureControllerAbsent: true, ClearEffectiveSettings: true,
		FailureCode: "state_unknown", FailureSummary: "native update outcome is unknown",
	})
	if err != nil {
		t.Fatal(err)
	}
	if unknown.Revision != reserved.Revision+1 || unknown.ControllerState != "none" || unknown.TurnState != "idle" || unknown.AttachmentState != "unknown" || unknown.AvailabilityCode != "unknown" || !settingsEqual(unknown.EffectiveSettings, Settings{}) || !settingsEqual(unknown.RequestedSettings, binding.RequestedSettings) {
		t.Fatalf("unknown configure=%+v", unknown)
	}
}

func TestLiveObservationReconcilesVolatileAxesWithoutChangingIdentityOrIntent(t *testing.T) {
	s := testStore(t, testProjectID)
	binding := managed(t, s, "cmd_live_observation")
	originalRequested := binding.RequestedSettings
	originalLocator, originalMember := binding.NativeLocator, binding.MemberID
	model, effort, sandbox := "terra", "high", "danger-full-access"
	account := "sha256:" + strings.Repeat("a", 64)
	observedAt := "2026-09-22T12:00:00Z"
	effective := Settings{Model: &model, ReasoningEffort: &effort, Sandbox: &sandbox, AccountContext: &account, ObservedAt: &observedAt}

	working, err := s.ReconcileLiveObservation(context.Background(), binding.ID, binding.Revision, "working", &effective)
	if err != nil {
		t.Fatal(err)
	}
	if working.Revision != binding.Revision+1 || working.TurnState != "working" || working.AvailabilityCode != "busy" ||
		!settingsEqual(working.EffectiveSettings, effective) || !settingsEqual(working.RequestedSettings, originalRequested) ||
		working.NativeLocator != originalLocator || working.MemberID != originalMember || working.ControllerState != "ready" || working.AttachmentState != "online" {
		t.Fatalf("working observation changed durable identity or intent: %+v", working)
	}

	// A newer timestamp with identical observed axes is intentionally a no-op;
	// this keeps a retained observer from invalidating callers' revisions on
	// every status notification.
	later := "2026-09-22T12:01:00Z"
	same := effective
	same.ObservedAt = &later
	unchanged, err := s.ReconcileLiveObservation(context.Background(), binding.ID, working.Revision, "working", &same)
	if err != nil || unchanged.Revision != working.Revision || !settingsEqual(unchanged.EffectiveSettings, effective) {
		t.Fatalf("unchanged observation=%+v err=%v", unchanged, err)
	}
	if _, err = s.ReconcileLiveObservation(context.Background(), binding.ID, binding.Revision, "idle", &effective); !errors.Is(err, ErrRevision) {
		t.Fatalf("stale observer revision=%v", err)
	}

	unknown, err := s.ReconcileLiveObservation(context.Background(), binding.ID, working.Revision, "unknown", nil)
	if err != nil {
		t.Fatal(err)
	}
	if unknown.Revision != working.Revision+1 || unknown.TurnState != "unknown" || unknown.AvailabilityCode != "unknown" ||
		!settingsEqual(unknown.EffectiveSettings, Settings{}) || !settingsEqual(unknown.RequestedSettings, originalRequested) ||
		unknown.NativeLocator != originalLocator || unknown.MemberID != originalMember {
		t.Fatalf("unknown observation=%+v", unknown)
	}
	if _, _, _, err = s.Reserve(context.Background(), MutationRequest{
		CommandID: "cmd_live_observation_configure", InputDigest: digest("live-observation-configure"), BindingID: binding.ID,
		Operation: "worker.configure", ExpectedRevision: unknown.Revision, TargetSettings: &originalRequested,
	}); !errors.Is(err, ErrUnsafeState) {
		t.Fatalf("unknown observation did not fence mutation: %v", err)
	}
}

func TestLiveObservationRejectsIncompleteReservedAndReleasedBindings(t *testing.T) {
	s := testStore(t, testProjectID)
	binding := managed(t, s, "cmd_live_observation_guards")
	model, effort, sandbox := "terra", "medium", "danger-full-access"
	observedAt := "2026-09-22T13:00:00Z"
	incomplete := Settings{Model: &model, ReasoningEffort: &effort, Sandbox: &sandbox, ObservedAt: &observedAt}
	if _, err := s.ReconcileLiveObservation(context.Background(), binding.ID, binding.Revision, "idle", &incomplete); err == nil {
		t.Fatal("incomplete effective settings observation was accepted")
	}
	if _, err := s.ReconcileLiveObservation(context.Background(), binding.ID, binding.Revision, "unknown", &incomplete); err == nil {
		t.Fatal("unknown observation retained partial settings")
	}

	reserved, _, _, err := s.Reserve(context.Background(), MutationRequest{
		CommandID: "cmd_live_observation_release", InputDigest: digest("live-observation-release"), BindingID: binding.ID,
		Operation: "controller.release", ExpectedRevision: binding.Revision,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.ReconcileLiveObservation(context.Background(), binding.ID, reserved.Revision, "unknown", nil); !errors.Is(err, ErrReserved) {
		t.Fatalf("reserved binding observation=%v", err)
	}
	released, err := s.Complete(context.Background(), "cmd_live_observation_release", "succeeded", Patch{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.ReconcileLiveObservation(context.Background(), binding.ID, released.Revision, "unknown", nil); !errors.Is(err, ErrUnsafeState) {
		t.Fatalf("released binding observation=%v", err)
	}
}

func TestConcurrentLiveObservationHasOneRevisionWinner(t *testing.T) {
	s := testStore(t, testProjectID)
	binding := managed(t, s, "cmd_live_observation_race")
	model, effort, sandbox := "terra", "medium", "danger-full-access"
	account := "sha256:" + strings.Repeat("b", 64)
	observedAt := "2026-09-22T14:00:00Z"
	effective := Settings{Model: &model, ReasoningEffort: &effort, Sandbox: &sandbox, AccountContext: &account, ObservedAt: &observedAt}
	errs := make(chan error, 2)
	var group sync.WaitGroup
	for _, turn := range []string{"idle", "working"} {
		group.Add(1)
		go func(turn string) {
			defer group.Done()
			_, err := s.ReconcileLiveObservation(context.Background(), binding.ID, binding.Revision, turn, &effective)
			errs <- err
		}(turn)
	}
	group.Wait()
	close(errs)
	successes, conflicts := 0, 0
	for err := range errs {
		switch {
		case err == nil:
			successes++
		case errors.Is(err, ErrRevision):
			conflicts++
		default:
			t.Fatalf("unexpected race result: %v", err)
		}
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("successes=%d conflicts=%d", successes, conflicts)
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

func TestRestartInvalidatesLiveObservationsAndRequiresAbsenceEvidence(t *testing.T) {
	s := testStore(t, testProjectID)
	binding := managed(t, s, "cmd_restart")
	affected, err := s.BeginRestartReconciliation(context.Background())
	if err != nil || len(affected) != 1 || affected[0].ID != binding.ID {
		t.Fatalf("restart affected=%+v err=%v", affected, err)
	}
	unknown := affected[0]
	if unknown.Revision != binding.Revision+1 || unknown.ControllerState != "unknown" || unknown.TurnState != "unknown" || unknown.AttachmentState != "unknown" || unknown.AvailabilityCode != "unknown" {
		t.Fatalf("restart projection=%+v", unknown)
	}
	if again, err := s.BeginRestartReconciliation(context.Background()); err != nil || len(again) != 0 {
		t.Fatalf("repeated restart changed state: %+v %v", again, err)
	}
	if _, err := s.ReconcileControllerAbsent(context.Background(), binding.ID, unknown.Revision, ControllerAbsenceEvidence("guess")); err == nil {
		t.Fatal("unclassified process absence accepted")
	}
	if _, err := s.ReconcileControllerAbsent(context.Background(), binding.ID, binding.Revision, EvidenceOwnedProcessAbsent); !errors.Is(err, ErrRevision) {
		t.Fatalf("stale reconciliation=%v", err)
	}
	absent, err := s.ReconcileControllerAbsent(context.Background(), binding.ID, unknown.Revision, EvidenceOwnedProcessAbsent)
	if err != nil {
		t.Fatal(err)
	}
	if absent.ControllerState != "none" || absent.TurnState != "idle" || absent.AttachmentState != "unknown" || absent.Revision != unknown.Revision+1 {
		t.Fatalf("absent projection=%+v", absent)
	}
}

func TestRestartPreservesInFlightReservationForJournalReconciliation(t *testing.T) {
	s := testStore(t, testProjectID)
	binding := managed(t, s, "cmd_restart_reserved")
	reserved, _, _, err := s.Reserve(context.Background(), MutationRequest{
		CommandID: "cmd_restart_release", InputDigest: digest("restart-release"), BindingID: binding.ID,
		Operation: "controller.release", ExpectedRevision: binding.Revision,
	})
	if err != nil {
		t.Fatal(err)
	}
	affected, err := s.BeginRestartReconciliation(context.Background())
	if err != nil || len(affected) != 1 {
		t.Fatalf("restart affected=%+v err=%v", affected, err)
	}
	unknown := affected[0]
	if unknown.ActiveCommandID != "cmd_restart_release" || unknown.Revision != reserved.Revision+1 {
		t.Fatalf("reservation was lost: %+v", unknown)
	}
	incomplete, err := s.ListIncompleteJournals(context.Background(), 100)
	if err != nil || len(incomplete) != 1 || incomplete[0].CommandID != "cmd_restart_release" || incomplete[0].Terminal != "" {
		t.Fatalf("incomplete journals=%+v err=%v", incomplete, err)
	}
	if _, err := s.ReconcileControllerAbsent(context.Background(), binding.ID, unknown.Revision, EvidenceOwnedProcessAbsent); !errors.Is(err, ErrReserved) {
		t.Fatalf("generic absence bypassed journal: %v", err)
	}
	done, err := s.ReconcileAbandoned(context.Background(), "cmd_restart_release", EvidenceSuccess, Patch{Result: json.RawMessage(`{"ok":true}`)})
	if err != nil {
		t.Fatal(err)
	}
	if done.ControllerState != "none" || done.TurnState != "idle" || done.AttachmentState != "unknown" || done.ActiveCommandID != "" {
		t.Fatalf("journal reconciliation=%+v", done)
	}
	if incomplete, err = s.ListIncompleteJournals(context.Background(), 100); err != nil || len(incomplete) != 0 {
		t.Fatalf("terminal journal remained incomplete: %+v %v", incomplete, err)
	}
}

func TestIncompleteJournalListIsBounded(t *testing.T) {
	s := testStore(t, testProjectID)
	for _, commandID := range []string{"cmd_incomplete_one", "cmd_incomplete_two"} {
		if _, _, _, err := s.CreateSpawn(context.Background(), spawn(commandID)); err != nil {
			t.Fatal(err)
		}
	}
	listed, err := s.ListIncompleteJournals(context.Background(), 1)
	if err != nil || len(listed) != 1 {
		t.Fatalf("bounded journals=%+v err=%v", listed, err)
	}
	for _, limit := range []int{0, 1001} {
		if _, err := s.ListIncompleteJournals(context.Background(), limit); err == nil {
			t.Fatalf("accepted invalid journal limit %d", limit)
		}
	}
}

func TestPendingReportsIncludeOnlyProvenUnsettledTerminals(t *testing.T) {
	s := testStore(t, testProjectID)
	succeeded := managed(t, s, "cmd_report_success")
	failedRequest := spawn("cmd_report_failure")
	if _, _, _, err := s.CreateSpawn(context.Background(), failedRequest); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReconcileAbandoned(context.Background(), failedRequest.CommandID, EvidenceNoEffect, Patch{FailureCode: "no_effect", FailureSummary: "nothing happened"}); err != nil {
		t.Fatal(err)
	}
	unknownRequest := spawn("cmd_report_unknown")
	if _, _, _, err := s.CreateSpawn(context.Background(), unknownRequest); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReconcileAbandoned(context.Background(), unknownRequest.CommandID, EvidenceUnknown, Patch{}); err != nil {
		t.Fatal(err)
	}

	pending, err := s.ListPendingReports(context.Background(), 100)
	if err != nil || len(pending) != 2 {
		t.Fatalf("pending=%+v err=%v", pending, err)
	}
	byID := map[string]Journal{}
	for _, journal := range pending {
		byID[journal.CommandID] = journal
	}
	if journal := byID["cmd_report_success"]; journal.Terminal != "succeeded" || !journal.ReportPending || len(journal.Result) == 0 || journal.BindingID != succeeded.ID {
		t.Fatalf("successful report=%+v", journal)
	}
	if journal := byID["cmd_report_failure"]; journal.Terminal != "failed" || !journal.ReportPending || journal.FailureCode != "no_effect" || journal.FailureSummary != "nothing happened" {
		t.Fatalf("failed report=%+v", journal)
	}
	if _, exists := byID[unknownRequest.CommandID]; exists {
		t.Fatal("uncertain terminal was eligible for late proof")
	}
	if err = s.MarkReportSettled(context.Background(), "cmd_report_success"); err != nil {
		t.Fatal(err)
	}
	if err = s.MarkReportSettled(context.Background(), "cmd_query_without_journal"); err != nil {
		t.Fatalf("untracked query settlement=%v", err)
	}
	pending, err = s.ListPendingReports(context.Background(), 100)
	if err != nil || len(pending) != 1 || pending[0].CommandID != "cmd_report_failure" {
		t.Fatalf("after settlement=%+v err=%v", pending, err)
	}
	for _, limit := range []int{0, 1001} {
		if _, err = s.ListPendingReports(context.Background(), limit); err == nil {
			t.Fatalf("accepted invalid pending report limit %d", limit)
		}
	}
}

func TestPendingReportSurvivesReopenUntilDurablySettled(t *testing.T) {
	ctx := context.Background()
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "state.sqlite3")
	state, err := Open(ctx, path, testProjectID)
	if err != nil {
		t.Fatal(err)
	}
	request := spawn("cmd_durable_report")
	if _, _, _, err = state.CreateSpawn(ctx, request); err != nil {
		t.Fatal(err)
	}
	if _, err = state.ReconcileAbandoned(ctx, request.CommandID, EvidenceNoEffect, Patch{FailureCode: "no_effect", FailureSummary: "nothing happened"}); err != nil {
		t.Fatal(err)
	}
	if err = state.Close(); err != nil {
		t.Fatal(err)
	}

	state, err = Open(ctx, path, testProjectID)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := state.ListPendingReports(ctx, 100)
	if err != nil || len(pending) != 1 || pending[0].CommandID != request.CommandID || pending[0].Terminal != "failed" {
		t.Fatalf("reopened pending=%+v err=%v", pending, err)
	}
	if err = state.MarkReportSettled(ctx, request.CommandID); err != nil {
		t.Fatal(err)
	}
	if err = state.Close(); err != nil {
		t.Fatal(err)
	}

	state, err = Open(ctx, path, testProjectID)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	pending, err = state.ListPendingReports(ctx, 100)
	if err != nil || len(pending) != 0 {
		t.Fatalf("settled report replayed after reopen: %+v %v", pending, err)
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
	var recorded PublicBinding
	if err = json.Unmarshal(journal.Result, &recorded); err != nil || recorded.BindingID != b.ID || recorded.Revision != released.Revision {
		t.Fatalf("no-op result=%s decoded=%+v err=%v", journal.Result, recorded, err)
	}
	after, _ := s.Get(context.Background(), b.ID)
	if after.Revision != released.Revision || after.ActiveCommandID != "" {
		t.Fatalf("changed no-op: reserved=%d after=%+v", reserved.Revision, after)
	}
}

func TestAcquireRejectsPartialBindingWithoutPinnedMember(t *testing.T) {
	s := testStore(t, testProjectID)
	request := spawn("cmd_partial_without_member")
	binding, _, _, err := s.CreateSpawn(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	beginThreadStart(t, s, request.CommandID)
	if err = s.SetNativeIdentity(context.Background(), request.CommandID, request.SubjectNamespace, "thread-partial"); err != nil {
		t.Fatal(err)
	}
	available, idle := "available", "idle"
	failed, err := s.Complete(context.Background(), request.CommandID, "failed", Patch{
		ConversationState: &available, TurnState: &idle, FailureCode: "provider_unavailable", FailureSummary: "attachment missing",
	})
	if err != nil || failed.MemberID != "" || failed.NativeLocator == "" {
		t.Fatalf("partial binding=%+v err=%v", failed, err)
	}
	_, _, _, err = s.Reserve(context.Background(), MutationRequest{
		CommandID: "cmd_partial_acquire_rejected", InputDigest: digest("partial-acquire"), BindingID: binding.ID,
		Operation: "controller.acquire", ExpectedRevision: failed.Revision,
	})
	if !errors.Is(err, ErrUnsafeState) {
		t.Fatalf("memberless partial acquire=%v", err)
	}
}

func TestSuccessfulCompletionRecordsProjectionWhenResultIsOmitted(t *testing.T) {
	s := testStore(t, testProjectID)
	request := spawn("cmd_automatic_result")
	binding, _, _, err := s.CreateSpawn(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	beginThreadStart(t, s, request.CommandID)
	if err = s.SetNativeIdentity(context.Background(), request.CommandID, request.SubjectNamespace, "thread-automatic-result"); err != nil {
		t.Fatal(err)
	}
	member := "member-automatic-result"
	done, err := s.Complete(context.Background(), request.CommandID, "succeeded", Patch{MemberID: &member})
	if err != nil {
		t.Fatal(err)
	}
	if done.ActiveCommandID != "" {
		t.Fatalf("committed binding retained active command: %+v", done)
	}
	journal, found, err := s.Journal(context.Background(), request.CommandID)
	if err != nil || !found {
		t.Fatalf("journal found=%v err=%v", found, err)
	}
	var recorded PublicBinding
	if err = json.Unmarshal(journal.Result, &recorded); err != nil {
		t.Fatal(err)
	}
	if recorded.BindingID != binding.ID || recorded.Revision != done.Revision || recorded.ControllerState != "ready" || recorded.MemberID == nil || *recorded.MemberID != member || recorded.Timestamps.LastAcquiredAt == nil {
		t.Fatalf("recorded=%+v done=%+v", recorded, done.Projection())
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
	expectedRef := page[0].NativeLocator
	if projection.NativeConversationID == nil || *projection.NativeConversationID != expectedRef {
		t.Fatalf("native ref=%v want %s", projection.NativeConversationID, expectedRef)
	}
	encoded, _ := json.Marshal(projection)
	if json.Valid(encoded) == false || projection.BindingID == "" {
		t.Fatalf("projection=%s", encoded)
	}
	var document map[string]any
	if err := json.Unmarshal(encoded, &document); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"binding_id", "origin_command_id", "revision", "binding_state", "profile_id", "member_id", "adapter_id", "adapter_version", "subject_namespace", "native_conversation_id", "requested_settings", "effective_settings", "conversation_state", "controller_state", "turn_state", "attachment_state", "availability", "timestamps", "last_failure"} {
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

func TestOpenMigratesVersionOneObservationAndCorrelationColumns(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "version-one.sqlite3")
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: path}).String())
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
CREATE TABLE manager_meta (singleton INTEGER PRIMARY KEY CHECK(singleton=1), project_id TEXT NOT NULL);
INSERT INTO manager_meta(singleton,project_id) VALUES(1,'` + testProjectID + `');
CREATE TABLE bindings (
 id TEXT PRIMARY KEY, origin_command_id TEXT NOT NULL UNIQUE, profile_id TEXT NOT NULL, adapter_id TEXT NOT NULL,
 adapter_version TEXT NOT NULL, subject_namespace TEXT NOT NULL, native_locator TEXT, member_id TEXT,
 workspace TEXT NOT NULL, profile_snapshot BLOB NOT NULL, revision INTEGER NOT NULL CHECK(revision>0),
 binding_state TEXT NOT NULL, conversation_state TEXT NOT NULL, controller_state TEXT NOT NULL,
 turn_state TEXT NOT NULL, attachment_state TEXT NOT NULL, availability_code TEXT NOT NULL,
 availability_observed_at TEXT, active_command_id TEXT, created_at TEXT NOT NULL, updated_at TEXT NOT NULL,
 last_acquired_at TEXT,last_released_at TEXT,last_online_at TEXT,last_failure_at TEXT,
 last_failure_code TEXT,last_failure_summary TEXT);
CREATE TABLE journals (
 command_id TEXT PRIMARY KEY, input_digest TEXT NOT NULL, operation TEXT NOT NULL, binding_id TEXT NOT NULL REFERENCES bindings(id),
 target_revision INTEGER NOT NULL, phase TEXT NOT NULL, terminal TEXT NOT NULL DEFAULT '', result BLOB,
 failure_code TEXT NOT NULL DEFAULT '', failure_summary TEXT NOT NULL DEFAULT '', resulting_revision INTEGER NOT NULL DEFAULT 0,
 created_at TEXT NOT NULL, updated_at TEXT NOT NULL);
INSERT INTO bindings(id,origin_command_id,profile_id,adapter_id,adapter_version,subject_namespace,workspace,profile_snapshot,revision,binding_state,conversation_state,controller_state,turn_state,attachment_state,availability_code,created_at,updated_at)
VALUES('legacy','cmd_legacy_origin','default','codex-app-server','0.153.4','codex-root','/tmp/project',CAST('{"model":"luna","reasoning_effort":"low","sandbox":"danger-full-access"}' AS BLOB),1,'managed','available','none','idle','unknown','ready','2026-09-20T00:00:00Z','2026-09-20T00:00:00Z');
INSERT INTO journals(command_id,input_digest,operation,binding_id,target_revision,phase,terminal,result,resulting_revision,created_at,updated_at)
VALUES('cmd_legacy_terminal','` + strings.Repeat("0", 64) + `','worker.spawn','legacy',0,'terminal','succeeded','{}',1,'2026-09-20T00:00:00Z','2026-09-20T00:00:00Z');
PRAGMA user_version=1;`)
	if closeErr := db.Close(); err != nil || closeErr != nil {
		t.Fatalf("create v1 database: %v", errors.Join(err, closeErr))
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, path, testProjectID)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var version int
	if err = s.db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil || version != 4 {
		t.Fatalf("migrated version=%d err=%v", version, err)
	}
	for table, columns := range map[string][]string{
		"bindings": {"availability_retry_at", "availability_summary", "effective_model", "effective_reasoning_effort", "effective_sandbox", "effective_account_context", "effective_settings_observed_at", "requested_model", "requested_reasoning_effort", "requested_sandbox", "requested_account_context"},
		"journals": {"correlation_key", "report_pending"},
	} {
		rows, err := s.db.QueryContext(ctx, `PRAGMA table_info(`+table+`)`)
		if err != nil {
			t.Fatal(err)
		}
		found := make(map[string]bool)
		for rows.Next() {
			var cid int
			var name, kind string
			var notNull, primaryKey int
			var defaultValue any
			if err := rows.Scan(&cid, &name, &kind, &notNull, &defaultValue, &primaryKey); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			found[name] = true
		}
		rows.Close()
		for _, column := range columns {
			if !found[column] {
				t.Fatalf("migration omitted %s.%s", table, column)
			}
		}
	}
	pending, err := s.ListPendingReports(ctx, 100)
	if err != nil || len(pending) != 1 || pending[0].CommandID != "cmd_legacy_terminal" || pending[0].Terminal != "succeeded" {
		t.Fatalf("legacy terminal proof was not retained: %+v %v", pending, err)
	}
	legacy, err := s.Get(ctx, "legacy")
	if err != nil || legacy.RequestedSettings.Model == nil || *legacy.RequestedSettings.Model != "luna" || legacy.RequestedSettings.ReasoningEffort == nil || *legacy.RequestedSettings.ReasoningEffort != "low" || legacy.RequestedSettings.Sandbox == nil || *legacy.RequestedSettings.Sandbox != "danger-full-access" || legacy.RequestedSettings.ObservedAt != nil {
		t.Fatalf("legacy requested settings were not backfilled: %+v err=%v", legacy.RequestedSettings, err)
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
func enroll(command, locator string) EnrollRequest {
	model, effort, sandbox := "terra", "medium", "danger-full-access"
	profile := json.RawMessage(`{"model":"terra","reasoning_effort":"medium","sandbox":"danger-full-access"}`)
	return EnrollRequest{
		CommandID: command, InputDigest: digest(command), ProfileID: "default",
		AdapterID: "codex-app-server", AdapterVersion: "0.153.4", SubjectNamespace: "codex-root",
		Workspace: "/tmp/project", ProfileSnapshot: profile, NativeLocator: locator,
		RequestedSettings: Settings{Model: &model, ReasoningEffort: &effort, Sandbox: &sandbox},
	}
}
func managed(t *testing.T, s *Store, command string) Binding {
	t.Helper()
	b, _, _, err := s.CreateSpawn(context.Background(), spawn(command))
	if err != nil {
		t.Fatal(err)
	}
	beginThreadStart(t, s, command)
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

func beginThreadStart(t *testing.T, state *Store, commandID string) {
	t.Helper()
	if err := state.Advance(context.Background(), commandID, "reserved", "thread_start_requested"); err != nil {
		t.Fatal(err)
	}
}
func digest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}
