package store

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
)

const reservedMember = "mem_0123456789abcdefghjkmnpqrs"

func reservationRequest(command string) BindingReservationRequest {
	r := spawn(command)
	return BindingReservationRequest{CommandID: command, InputDigest: r.InputDigest, Operation: "worker.spawn",
		ProfileID: r.ProfileID, AdapterID: r.AdapterID, SubjectNamespace: r.SubjectNamespace}
}

func requireReservation(t *testing.T, state *Store, command string) BindingReservation {
	t.Helper()
	r, found, err := state.BindingReservation(context.Background(), command)
	if err != nil || !found {
		t.Fatalf("reservation: found=%v err=%v", found, err)
	}
	return r
}

func TestBindingReservationReplayPinsAllInputs(t *testing.T) {
	ctx := context.Background()
	state := testStore(t, testProjectID)
	request := reservationRequest("cmd_reserved")
	request.Operation, request.NativeLocator = "worker.enroll", "linked-thread"
	want, replayed, err := state.ReserveBinding(ctx, request)
	if err != nil || replayed || want.State != "reserved" || want.BindingID == "" {
		t.Fatalf("first reserve: %+v replayed=%v err=%v", want, replayed, err)
	}
	got, replayed, err := state.ReserveBinding(ctx, request)
	if err != nil || !replayed || !reflect.DeepEqual(want, got) {
		t.Fatalf("replay: %+v replayed=%v err=%v", got, replayed, err)
	}
	changes := []func(*BindingReservationRequest){
		func(r *BindingReservationRequest) { r.InputDigest = digest("different") },
		func(r *BindingReservationRequest) { r.ProfileID = "different" },
		func(r *BindingReservationRequest) { r.AdapterID = "different" },
		func(r *BindingReservationRequest) { r.SubjectNamespace = "different" },
		func(r *BindingReservationRequest) { r.Operation, r.NativeLocator = "worker.spawn", "" },
	}
	for index, change := range changes {
		changed := request
		change(&changed)
		if _, _, err := state.ReserveBinding(ctx, changed); !errors.Is(err, ErrCommandConflict) {
			t.Fatalf("changed field %d: %v", index, err)
		}
	}
	if _, err := state.AttemptReservation(ctx, request.CommandID); !errors.Is(err, ErrPhase) {
		t.Fatalf("launch before registration: %v", err)
	}
	if err := state.RegisterReservation(ctx, request.CommandID, reservedMember, 4); err != nil {
		t.Fatal(err)
	}
	if err := state.RegisterReservation(ctx, request.CommandID, reservedMember, 5); !errors.Is(err, ErrPhase) {
		t.Fatalf("changed epoch: %v", err)
	}
	registered := requireReservation(t, state, request.CommandID)
	if registered.RegisteredMemberID != reservedMember || registered.RegisteredMemberEpoch != 4 || registered.State != "registered" {
		t.Fatalf("registration link: %+v", registered)
	}
}

func TestBindingReservationLaunchBoundaryIsSetOnceAndDurable(t *testing.T) {
	ctx := context.Background()
	state := testStore(t, testProjectID)
	request := reservationRequest("cmd_attempt_once")
	if _, _, err := state.ReserveBinding(ctx, request); err != nil {
		t.Fatal(err)
	}
	if err := state.RegisterReservation(ctx, request.CommandID, "", 0); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results := make(chan error, 8)
	tokens := make(chan ReservationAttempt, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a, err := state.AttemptReservation(ctx, request.CommandID)
			results <- err
			if err == nil {
				tokens <- a
			}
		}()
	}
	wg.Wait()
	close(results)
	winners := 0
	for err := range results {
		if err == nil {
			winners++
		} else if !errors.Is(err, ErrPhase) {
			t.Fatal(err)
		}
	}
	if winners != 1 {
		t.Fatalf("launch owners=%d, want 1", winners)
	}
	attempt := <-tokens
	identity := nativeIdentity(41)
	if err := state.RecordReservationProcess(ctx, request.CommandID, attempt, identity); err != nil {
		t.Fatal(err)
	}
	if err := state.RecordReservationProcess(ctx, request.CommandID, attempt, identity); err != nil {
		t.Fatalf("process replay: %v", err)
	}
	if err := state.RecordReservationProcess(ctx, request.CommandID, attempt, nativeIdentity(42)); !errors.Is(err, ErrCommandConflict) {
		t.Fatalf("changed process: %v", err)
	}
	// Inspect through a separately reopened connection, not an in-memory copy.
	var path string
	var sequence int
	var name string
	if err := state.db.QueryRow(`PRAGMA database_list`).Scan(&sequence, &name, &path); err != nil {
		t.Fatal(err)
	}
	before := requireReservation(t, state, request.CommandID)
	if err := state.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, path, testProjectID)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if got := requireReservation(t, reopened, request.CommandID); !reflect.DeepEqual(before, got) || got.AttemptStartedAt == nil {
		t.Fatalf("reopened attempt: %+v, want %+v", got, before)
	}
	if _, err := reopened.AttemptReservation(ctx, request.CommandID); !errors.Is(err, ErrPhase) {
		t.Fatalf("restart permitted another launch: %v", err)
	}
}

func TestBindingReservationFailureRequiresExactProcessAbsence(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		attempt, capture, prove bool
		want                    string
	}{
		{"before_attempt", false, false, false, "failed"},
		{"capture_gap", true, false, false, "launch_unresolved"},
		{"close_uncertain", true, true, false, "launch_unresolved"},
		{"proved_gone", true, true, true, "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			state := testStore(t, testProjectID)
			r := reservationRequest("cmd_failure")
			r.Operation, r.NativeLocator = "worker.enroll", "linked-thread"
			if _, _, err := state.ReserveBinding(ctx, r); err != nil {
				t.Fatal(err)
			}
			if err := state.RegisterReservation(ctx, r.CommandID, reservedMember, 2); err != nil {
				t.Fatal(err)
			}
			identity := nativeIdentity(51)
			var attempt ReservationAttempt
			if tc.attempt {
				var err error
				if attempt, err = state.AttemptReservation(ctx, r.CommandID); err != nil {
					t.Fatal(err)
				}
				wrong := nativeIdentity(52)
				if err := state.FinishReservation(ctx, r.CommandID, attempt, "launch_failed", "fixture", &wrong); !errors.Is(err, ErrCommandConflict) {
					t.Fatalf("unowned absence accepted: %v", err)
				}
			}
			if tc.capture {
				if err := state.RecordReservationProcess(ctx, r.CommandID, attempt, identity); err != nil {
					t.Fatal(err)
				}
			}
			var absent *nativeprocess.Identity
			if tc.prove {
				absent = &identity
			}
			if err := state.FinishReservation(ctx, r.CommandID, attempt, "launch_failed", "fixture", absent); err != nil {
				t.Fatal(err)
			}
			got := requireReservation(t, state, r.CommandID)
			if got.State != tc.want || !got.ReportPending || got.RegisteredMemberID != reservedMember || got.RegisteredMemberEpoch != 2 {
				t.Fatalf("failure dropped ownership or evidence: %+v", got)
			}
			if err := state.FinishReservation(ctx, r.CommandID, attempt, "launch_failed", "fixture", absent); err != nil {
				t.Fatal(err)
			}
			if err := state.FinishReservation(ctx, r.CommandID, attempt, "different", "fixture", absent); !errors.Is(err, ErrCommandConflict) {
				t.Fatalf("rewrote result: %v", err)
			}
			if _, err := state.AttemptReservation(ctx, r.CommandID); !errors.Is(err, ErrPhase) {
				t.Fatalf("terminal relaunched: %v", err)
			}
		})
	}
}

func TestEnrollmentReservationExcludesOtherCommands(t *testing.T) {
	ctx := context.Background()
	state := testStore(t, testProjectID)
	r := reservationRequest("cmd_first")
	r.Operation, r.NativeLocator = "worker.enroll", "exact-thread"
	if _, _, err := state.ReserveBinding(ctx, r); err != nil {
		t.Fatal(err)
	}
	r.CommandID, r.InputDigest = "cmd_second", digest("second")
	if _, _, err := state.ReserveBinding(ctx, r); !errors.Is(err, ErrIdentity) {
		t.Fatalf("duplicate locator: %v", err)
	}
}

func TestConsumeBindingReservationTransfersEvidenceAtomically(t *testing.T) {
	for _, operation := range []string{"worker.spawn", "worker.enroll"} {
		t.Run(operation, func(t *testing.T) {
			ctx := context.Background()
			state := testStore(t, testProjectID)
			r := reservationRequest("cmd_consume")
			r.Operation = operation
			if operation == "worker.enroll" {
				r.NativeLocator = "owned-thread"
			}
			reservation, _, err := state.ReserveBinding(ctx, r)
			if err != nil {
				t.Fatal(err)
			}
			var attempt ReservationAttempt
			create := func(reservedID string) (Binding, Journal, bool, error) {
				if operation == "worker.enroll" {
					request := enroll(r.CommandID, r.NativeLocator)
					request.ReservedBindingID = reservedID
					request.ReservationAttempt = attempt
					return state.CreateEnroll(ctx, request)
				}
				request := spawn(r.CommandID)
				request.ReservedBindingID = reservedID
				request.ReservationAttempt = attempt
				return state.CreateSpawn(ctx, request)
			}
			if _, _, _, err := create(""); !errors.Is(err, ErrCommandConflict) {
				t.Fatalf("bypassed reservation: %v", err)
			}
			if _, _, _, err := create("bnd_other"); !errors.Is(err, ErrCommandConflict) {
				t.Fatalf("different reservation: %v", err)
			}
			if err := state.RegisterReservation(ctx, r.CommandID, "", 0); err != nil {
				t.Fatal(err)
			}
			if _, _, _, err := create(reservation.BindingID); !errors.Is(err, ErrPhase) {
				t.Fatalf("consumed without launch: %v", err)
			}
			if attempt, err = state.AttemptReservation(ctx, r.CommandID); err != nil {
				t.Fatal(err)
			}
			if _, _, _, err := create(reservation.BindingID); !errors.Is(err, ErrPhase) {
				t.Fatalf("consumed capture gap: %v", err)
			}
			identity := nativeIdentity(81)
			if err := state.RecordReservationProcess(ctx, r.CommandID, attempt, identity); err != nil {
				t.Fatal(err)
			}
			// An error after binding/journal creation must roll back their rows
			// and leave the original process attempt owned by the reservation.
			if _, err := state.db.Exec(`CREATE TRIGGER fail_transfer BEFORE INSERT ON native_processes BEGIN SELECT RAISE(ABORT, 'injected transfer failure'); END`); err != nil {
				t.Fatal(err)
			}
			if _, _, _, err := create(reservation.BindingID); err == nil {
				t.Fatal("injected transfer succeeded")
			}
			if got := requireReservation(t, state, r.CommandID); got.State != "launch_attempted" {
				t.Fatalf("lost attempt on rollback: %+v", got)
			}
			if _, found, err := state.Journal(ctx, r.CommandID); err != nil || found {
				t.Fatalf("journal survived rollback: found=%v err=%v", found, err)
			}
			if _, err := state.db.Exec(`DROP TRIGGER fail_transfer`); err != nil {
				t.Fatal(err)
			}
			binding, journal, replayed, err := create(reservation.BindingID)
			if err != nil || replayed || binding.ID != reservation.BindingID {
				t.Fatalf("consume: %+v replayed=%v err=%v", binding, replayed, err)
			}
			assertNativeProcess(t, state, NativeProcessRecord{BindingID: binding.ID, CommandID: r.CommandID, AcquisitionID: AcquisitionID(journal), Identity: identity})
			if got := requireReservation(t, state, r.CommandID); got.State != "consumed" {
				t.Fatalf("not consumed: %+v", got)
			}
			if _, _, replayed, err := create(reservation.BindingID); err != nil || !replayed {
				t.Fatalf("consume replay: replayed=%v err=%v", replayed, err)
			}
			if _, _, _, err := create("bnd_other"); !errors.Is(err, ErrCommandConflict) {
				t.Fatalf("changed replay binding: %v", err)
			}
		})
	}
}

func TestJournalFirstEnrollmentCannotBypassAnotherReservation(t *testing.T) {
	ctx := context.Background()
	state := testStore(t, testProjectID)
	r := reservationRequest("cmd_holds_locator")
	r.Operation, r.NativeLocator = "worker.enroll", "held-thread"
	if _, _, err := state.ReserveBinding(ctx, r); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := state.CreateEnroll(ctx, enroll("cmd_bypass", r.NativeLocator)); !errors.Is(err, ErrIdentity) {
		t.Fatalf("bypassed exact locator: %v", err)
	}
}

func TestReservationAttemptOwnerGuardsEveryMutation(t *testing.T) {
	ctx := context.Background()
	state := testStore(t, testProjectID)
	r, _, err := state.ReserveBinding(ctx, reservationRequest("cmd_owner"))
	if err != nil {
		t.Fatal(err)
	}
	if err := state.RegisterReservation(ctx, r.CommandID, "", 0); err != nil {
		t.Fatal(err)
	}
	winner, err := state.AttemptReservation(ctx, r.CommandID)
	if err != nil {
		t.Fatal(err)
	}
	loser, err := state.AttemptReservation(ctx, r.CommandID)
	if !errors.Is(err, ErrPhase) {
		t.Fatalf("duplicate acquired attempt: %v", err)
	}
	stray, err := newReservationAttempt()
	if err != nil {
		t.Fatal(err)
	}
	identity := nativeIdentity(91)
	for _, bad := range []ReservationAttempt{loser, stray} {
		if err := state.RecordReservationProcess(ctx, r.CommandID, bad, identity); !errors.Is(err, ErrPhase) {
			t.Fatalf("non-owner recorded: %v", err)
		}
		if err := state.FinishReservation(ctx, r.CommandID, bad, "failed", "stray path", nil); !errors.Is(err, ErrPhase) {
			t.Fatalf("non-owner finished: %v", err)
		}
	}
	if err := state.RecordReservationProcess(ctx, r.CommandID, winner, identity); err != nil {
		t.Fatal(err)
	}
	request := spawn(r.CommandID)
	request.ReservedBindingID = r.BindingID
	for _, bad := range []ReservationAttempt{loser, stray} {
		request.ReservationAttempt = bad
		if _, _, _, err := state.CreateSpawn(ctx, request); !errors.Is(err, ErrPhase) {
			t.Fatalf("non-owner consumed: %v", err)
		}
	}
	if got := requireReservation(t, state, r.CommandID); got.State != "launch_attempted" {
		t.Fatalf("winner overwritten: %+v", got)
	}
	request.ReservationAttempt = winner
	if _, _, _, err := state.CreateSpawn(ctx, request); err != nil {
		t.Fatalf("winner could not consume: %v", err)
	}
}

func TestReservationRecoveryRotatesAttemptOwnership(t *testing.T) {
	ctx := context.Background()
	state := testStore(t, testProjectID)
	r, _, err := state.ReserveBinding(ctx, reservationRequest("cmd_old_lifetime"))
	if err != nil {
		t.Fatal(err)
	}
	if err := state.RegisterReservation(ctx, r.CommandID, "", 0); err != nil {
		t.Fatal(err)
	}
	old, err := state.AttemptReservation(ctx, r.CommandID)
	if err != nil {
		t.Fatal(err)
	}
	identity := nativeIdentity(92)
	if err := state.RecordReservationProcess(ctx, r.CommandID, old, identity); err != nil {
		t.Fatal(err)
	}
	recovered, err := state.ClaimReservationRecovery(ctx)
	if err != nil || len(recovered) != 1 {
		t.Fatalf("recovery=%+v err=%v", recovered, err)
	}
	if err := state.FinishReservation(ctx, r.CommandID, old, "late", "old handler", &identity); !errors.Is(err, ErrPhase) {
		t.Fatalf("old owner finished: %v", err)
	}
	if err := state.RecordReservationProcess(ctx, r.CommandID, old, identity); !errors.Is(err, ErrPhase) {
		t.Fatalf("old owner recorded: %v", err)
	}
	request := spawn(r.CommandID)
	request.ReservedBindingID = r.BindingID
	request.ReservationAttempt = old
	if _, _, _, err := state.CreateSpawn(ctx, request); !errors.Is(err, ErrPhase) {
		t.Fatalf("old owner consumed: %v", err)
	}
	request.ReservationAttempt = recovered[0].Attempt
	if _, _, _, err := state.CreateSpawn(ctx, request); !errors.Is(err, ErrPhase) {
		t.Fatalf("recovery acquired effect authority: %v", err)
	}
	if err := state.RecordReservationProcess(ctx, r.CommandID, recovered[0].Attempt, identity); !errors.Is(err, ErrPhase) {
		t.Fatalf("recovery changed process evidence: %v", err)
	}
	if err := state.FinishReservation(ctx, r.CommandID, recovered[0].Attempt, "interrupted_before_create", "observed gone", &identity); err != nil {
		t.Fatal(err)
	}
}

func TestReservationSchemaRejectsInvalidStatesAndLinkedSpawn(t *testing.T) {
	ctx := context.Background()
	state := testStore(t, testProjectID)
	r, _, err := state.ReserveBinding(ctx, reservationRequest("cmd_schema"))
	if err != nil {
		t.Fatal(err)
	}
	if err := state.RegisterReservation(ctx, r.CommandID, reservedMember, 1); !errors.Is(err, ErrIdentity) {
		t.Fatalf("linked spawn: %v", err)
	}
	for _, sql := range []string{
		`UPDATE binding_reservations SET registered_member_id='` + reservedMember + `',registered_member_epoch=1`,
		`UPDATE binding_reservations SET state='consumed',attempt_started_at='now',attempt_nonce='` + strings.Repeat("a", 64) + `'`,
		`UPDATE binding_reservations SET report_pending=1`,
	} {
		if _, err := state.db.Exec(sql); err == nil {
			t.Fatalf("schema accepted %s", sql)
		}
	}
	if got := requireReservation(t, state, r.CommandID); got.State != "reserved" || got.RegisteredMemberID != "" || got.ReportPending {
		t.Fatalf("invalid update persisted: %+v", got)
	}
}

func TestReservationStartupRecoveryCannotFenceLiveCommands(t *testing.T) {
	ctx := context.Background()
	state := testStore(t, testProjectID)
	if recovered, err := state.ClaimReservationRecovery(ctx); err != nil || len(recovered) != 0 {
		t.Fatalf("initial recovery=%+v err=%v", recovered, err)
	}
	for _, phase := range []string{"reserved", "registered", "launch_attempted"} {
		t.Run(phase, func(t *testing.T) {
			r, _, err := state.ReserveBinding(ctx, reservationRequest("cmd_live_"+phase))
			if err != nil {
				t.Fatal(err)
			}
			if phase != "reserved" {
				if err := state.RegisterReservation(ctx, r.CommandID, "", 0); err != nil {
					t.Fatal(err)
				}
			}
			var owner ReservationAttempt
			if phase == "launch_attempted" {
				owner, err = state.AttemptReservation(ctx, r.CommandID)
				if err != nil {
					t.Fatal(err)
				}
			}
			before := requireReservation(t, state, r.CommandID)
			var wg sync.WaitGroup
			for range 8 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					if got, err := state.ClaimReservationRecovery(ctx); err != nil || len(got) != 0 {
						t.Errorf("repeated recovery=%+v err=%v", got, err)
					}
				}()
			}
			wg.Wait()
			if after := requireReservation(t, state, r.CommandID); !reflect.DeepEqual(before, after) {
				t.Fatalf("live attempt fenced: before=%+v after=%+v", before, after)
			}
			if phase == "launch_attempted" {
				if err := state.RecordReservationProcess(ctx, r.CommandID, owner, nativeIdentity(93)); err != nil {
					t.Fatalf("live winner lost authority: %v", err)
				}
				request := spawn(r.CommandID)
				request.ReservedBindingID = r.BindingID
				request.ReservationAttempt = owner
				if _, _, _, err := state.CreateSpawn(ctx, request); err != nil {
					t.Fatalf("live winner failed consume: %v", err)
				}
			}
		})
	}
}

func TestReservationStartupRecoveryFailureStaysFatalUntilReopen(t *testing.T) {
	state := testStore(t, testProjectID)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := state.ClaimReservationRecovery(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled startup=%v", err)
	}
	if _, err := state.ClaimReservationRecovery(context.Background()); !errors.Is(err, context.Canceled) {
		t.Fatalf("failed startup silently continued: %v", err)
	}
}
