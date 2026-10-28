package manager

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

type failedLaunchRuntime struct {
	CodexRuntime
	err   error
	calls int
}

func (r *failedLaunchRuntime) Launch(context.Context, RegisteredBinding, config.Profile) (CodexController, error) {
	r.calls++
	return nil, r.err
}

func TestFailedLaunchProofSettlesReservationAndTerminalReplay(t *testing.T) {
	for _, kind := range []string{"never_started", "started_gone", "unobservable"} {
		t.Run(kind, func(t *testing.T) {
			ctx := authorizedContext()
			m, s, original := nativeManagerFixture(t)
			m.processObserver = processObserverFixture(t)
			launchErr := errors.New("startup failed")
			if kind == "never_started" {
				launchErr = nativeprocess.WrapLaunchError(launchErr, false, nativeprocess.Identity{})
			}
			if kind == "started_gone" {
				identity, err := m.processObserver.Capture(301)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(filepath.Join(m.processObserver.ProcRoot, "301", "stat")); err != nil {
					t.Fatal(err)
				}
				m.processObserver.GroupExists = func(int) (bool, error) { return false, nil }
				launchErr = nativeprocess.WrapLaunchError(launchErr, true, identity)
			}
			runtime := &failedLaunchRuntime{CodexRuntime: original, err: launchErr}
			m.runtime = runtime
			trace := &registrationTrace{BindingRegistrationClient: m.registrationClient}
			m.registrationClient = trace
			request := EnrollRequest{CommandID: testCommand, InputDigest: testDigest(kind), Input: operations.EnrollInput{HarnessID: "codex", ProfileID: "default", NativeConversationID: nativeThread}}
			first := m.Enroll(ctx, request)
			want := "failed"
			if kind == "unobservable" {
				want = "outcome_unknown"
			}
			if first.Terminal != want || first.Fatal != nil {
				t.Fatalf("failure=%+v", first)
			}
			r, found, err := s.BindingReservation(ctx, testCommand)
			wantState := "failed"
			if kind == "unobservable" {
				wantState = "launch_unresolved"
			}
			if err != nil || !found || r.State != wantState {
				t.Fatalf("reservation=%+v %v", r, err)
			}
			calls := trace.requests
			if replay := m.Enroll(ctx, request); !reflect.DeepEqual(first, replay) || trace.requests != calls || runtime.calls != 1 {
				t.Fatalf("terminal replay re-entered effects: %+v calls=%d/%d launches=%d", replay, trace.requests, calls, runtime.calls)
			}
			if kind != "unobservable" {
				m.runtime = original
				request.CommandID = "cmd_relaunch"
				request.InputDigest = testDigest("relaunch")
				successfulProjection(t, m.Enroll(ctx, request)) // locator was released, no permanent orphan.
			}
		})
	}
}

func TestAcquireExecFailureDoesNotPermanentlyFenceBinding(t *testing.T) {
	ctx := authorizedContext()
	m, s, runtime := nativeManagerFixture(t)
	spawn := successfulProjection(t, m.Spawn(ctx, SpawnRequest{CommandID: testCommand, InputDigest: testDigest("spawn"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"}}))
	released := successfulProjection(t, m.Mutate(ctx, MutationRequest{CommandID: "cmd_release", InputDigest: testDigest("release"), Operation: "controller.release", Input: operations.MutationInput{BindingID: spawn.BindingID, ExpectedRevision: spawn.Revision}}))
	m.runtime = &failedLaunchRuntime{CodexRuntime: runtime, err: nativeprocess.WrapLaunchError(errors.New("exec failed"), false, nativeprocess.Identity{})}
	result := m.Mutate(ctx, MutationRequest{CommandID: "cmd_failed_acquire", InputDigest: testDigest("failed-acquire"), Operation: "controller.acquire", Input: operations.MutationInput{BindingID: released.BindingID, ExpectedRevision: released.Revision}})
	if result.Terminal != "failed" || result.Code != "provider_unavailable" {
		t.Fatalf("exec result=%+v", result)
	}
	b, err := s.Get(ctx, released.BindingID)
	if err != nil {
		t.Fatal(err)
	}
	m.runtime = runtime
	successfulProjection(t, m.Mutate(ctx, MutationRequest{CommandID: "cmd_retry_acquire", InputDigest: testDigest("retry-acquire"), Operation: "controller.acquire", Input: operations.MutationInput{BindingID: b.ID, ExpectedRevision: b.Revision}}))
}

type refusedRegistration struct{ err error }

func (r refusedRegistration) RegisterBinding(context.Context, teamup.BindingRegistration) (teamup.BindingRegistrationResult, error) {
	return teamup.BindingRegistrationResult{}, r.err
}

func TestPrelaunchRegistrationFailuresKeepCoreCodeAndNeverBecomeUnknown(t *testing.T) {
	for _, route := range []string{"codex", "claude"} {
		for _, code := range []string{"member_dismissed", "binding_conflict", "binding_not_registered", "idempotency_conflict", "transport", "server_error"} {
			t.Run(route+"/"+code, func(t *testing.T) {
				m, profile, _, hook := registrationRouteFixture(t, route)
				hook(func(any) { t.Fatal("failed registration launched a native process") })
				var err error = &teamup.ResponseError{Status: 409, Code: code}
				want := code
				if code == "transport" {
					err = errors.New("lost registration response")
					want = "registration_unavailable"
				}
				if code == "server_error" {
					err = &teamup.ResponseError{Status: 503, Code: "internal_error"}
					want = "registration_unavailable"
				}
				m.registrationClient = refusedRegistration{err}
				outcome := m.Spawn(authorizedContext(), SpawnRequest{CommandID: testCommand, InputDigest: testDigest(code), Input: operations.SpawnInput{HarnessID: route, ProfileID: profile}})
				if outcome.Terminal != "failed" || outcome.Code != want {
					t.Fatalf("registration result=%+v", outcome)
				}
			})
		}
	}
}

func TestClaimLinkWriteFailureRecoversOnlyThroughExactClaimReplay(t *testing.T) {
	ctx := authorizedContext()
	m, s, _ := nativeManagerFixture(t)
	snapshot, err := encodeProfileSnapshot(m.config.Profiles["default"], nativeAccount)
	if err != nil {
		t.Fatal(err)
	}
	b, _, _, err := s.CreateSpawn(ctx, store.SpawnRequest{CommandID: testCommand, InputDigest: testDigest("claim-gap"), ProfileID: "default", AdapterID: config.CodexAdapterID, AdapterVersion: "1", SubjectNamespace: "codex", ProfileSnapshot: snapshot})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Advance(ctx, testCommand, "reserved", "thread_start_requested"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetNativeIdentity(ctx, testCommand, "codex", nativeThread); err != nil {
		t.Fatal(err)
	}
	b, err = s.Get(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.registerCreatedBinding(ctx, testCommand, b); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", fixtureStatePath(m))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TRIGGER test_fail_link BEFORE UPDATE OF member_id ON binding_registrations WHEN NEW.member_id IS NOT NULL BEGIN SELECT RAISE(ABORT,'test link write failed'); END`); err != nil {
		t.Fatal(err)
	}
	_, release, err := m.claimControl(ctx, testCommand, b.ID, "default")
	if err == nil || release == nil {
		t.Fatalf("claim failure lost captured release: %+v %v", release, err)
	}
	b, err = s.Get(ctx, b.ID)
	if err != nil || b.PendingControlClaim == nil {
		t.Fatalf("claim recovery obligation lost: %+v %v", b, err)
	}
	// The production cleanup path must persist NativeExited even though the
	// local owner write never succeeded. The still-failing link write keeps
	// the exact claim pending, rather than silently losing the repair path.
	m.ownershipBeforeNativeLaunch(b.ID, testCommand, release)
	b, err = s.Get(ctx, b.ID)
	if err != nil || b.PendingControlClaim == nil || !b.PendingControlClaim.NativeExited {
		t.Fatalf("cleanup lost exited claim obligation: %+v %v", b, err)
	}
	if _, err := m.registerCreatedBinding(ctx, testCommand, b); err == nil {
		t.Fatal("failed link repair authorized a new launch")
	}
	if _, err := db.Exec(`DROP TRIGGER test_fail_link`); err != nil {
		t.Fatal(err)
	}
	// A later confirm repairs through exact claim replay before reading its
	// link; no restart or subject-selected adoption is required.
	if _, err := m.registerCreatedBinding(ctx, testCommand, b); err != nil {
		t.Fatalf("confirm did not repair exact prior claim: %v", err)
	}
	link, err := s.BindingRegistration(ctx, b.ID)
	if err != nil || link.MemberID != nativeMember || link.MemberEpoch != 1 {
		t.Fatalf("exact replay failed to repair link: %+v %v", link, err)
	}
	b, err = s.Get(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if b.PendingControlClaim != nil {
		t.Fatal("exact replay did not discharge claim")
	}
	if _, err := m.registerCreatedBinding(ctx, testCommand, b); err != nil {
		t.Fatalf("repaired link still cannot confirm: %v", err)
	}
}

func TestCommandFlightsRetainWaitersAndReleaseSettledEntries(t *testing.T) {
	m := &NativeManager{}
	var wg sync.WaitGroup
	var active int
	for range 30 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			release := m.singleCommand("same")
			active++
			if active != 1 {
				t.Error("duplicate command interleaved")
			}
			active--
			release()
		}()
	}
	wg.Wait()
	if len(m.commandFlights) != 0 {
		t.Fatalf("settled flights retained: %d", len(m.commandFlights))
	}
}

func TestUnlinkedClaimRepairNeverForgetsOrAdoptsASubjectReplacement(t *testing.T) {
	ctx := authorizedContext()
	m, s, _ := nativeManagerFixture(t)
	owners := m.owners.(*fakeControlOwnerClient)
	db, err := sql.Open("sqlite", fixtureStatePath(m))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TRIGGER test_fail_link BEFORE UPDATE OF member_id ON binding_registrations WHEN NEW.member_id IS NOT NULL BEGIN SELECT RAISE(ABORT,'test link write failed'); END`); err != nil {
		t.Fatal(err)
	}
	outcome := m.Spawn(ctx, SpawnRequest{CommandID: testCommand, InputDigest: testDigest("replacement-during-repair"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"}})
	if outcome.Terminal != "outcome_unknown" {
		t.Fatalf("claim gap: %+v", outcome)
	}
	b, err := s.GetByOrigin(ctx, testCommand)
	if err != nil || b.PendingControlClaim == nil || !b.PendingControlClaim.NativeExited {
		t.Fatalf("pending claim: %+v %v", b, err)
	}
	original := *b.PendingControlClaim
	if _, err := db.Exec(`DROP TRIGGER test_fail_link`); err != nil {
		t.Fatal(err)
	}
	// The original binding linked in core, but its exact replay is now
	// unavailable and a subject lookup would see a different incarnation.
	owners.mu.Lock()
	epoch := int64(1)
	owners.owners[ownerSubject("codex", nativeThread)] = teamup.ControlOwnerResult{MemberID: nativeMember2, MemberEpoch: &epoch, Owner: &teamup.ControlOwner{ControlMode: "byoc", Revision: original.ExpectedRevision + 9}}
	owners.claimErr, owners.claimNoCommit = &teamup.ResponseError{Status: 409, Code: "member_dismissed"}, true
	owners.mu.Unlock()
	m.reconcileBindingControlCleanup(ctx, b)
	b, err = s.Get(ctx, b.ID)
	if err != nil || b.PendingControlClaim == nil || *b.PendingControlClaim != original {
		t.Fatalf("subject replacement erased exact obligation: %+v %v", b, err)
	}
	link, err := s.BindingRegistration(ctx, b.ID)
	if err != nil || link.MemberID != "" {
		t.Fatalf("replacement was adopted: %+v %v", link, err)
	}
	_, err = m.registerCreatedBinding(ctx, testCommand, b)
	if got := registrationOutcome(err); got.Terminal != "failed" || got.Code != "claim_repair_pending" {
		t.Fatalf("unresolved claim mislabeled: %+v (%v)", got, err)
	}
}
