package store

import (
	"context"
	"errors"
	"testing"
)

func TestWorkerLaunchWritesAheadAndTransfersExactOwnership(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b, _, _, err := s.CreateSpawn(ctx, spawn("cmd_worker_attempt"))
	if err != nil {
		t.Fatal(err)
	}
	a, owner, err := s.BeginWorkerLaunch(ctx, b.ID, b.OriginCommandID, "worker")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.BeginWorkerLaunch(ctx, b.ID, b.OriginCommandID, "worker"); !errors.Is(err, ErrAlreadyAcquired) {
		t.Fatalf("second launch: %v", err)
	}
	identity := nativeIdentity(81)
	if err := s.TransferWorkerLaunch(ctx, a.ID, owner, b.ID, b.OriginCommandID, identity); !errors.Is(err, ErrPhase) {
		t.Fatalf("transfer before capture: %v", err)
	}
	if _, found, err := s.NativeProcess(ctx, b.ID); err != nil || found {
		t.Fatalf("failed transfer leaked ownership: %t %v", found, err)
	}
	if err := s.RecordWorkerLaunchProcess(ctx, a.ID, ReservationAttempt{}, identity); !errors.Is(err, ErrPhase) {
		t.Fatalf("unowned capture: %v", err)
	}
	if err := s.RecordWorkerLaunchProcess(ctx, a.ID, owner, identity); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishWorkerLaunch(ctx, a.ID, ReservationAttempt{}, &identity); !errors.Is(err, ErrPhase) {
		t.Fatalf("unowned finish: %v", err)
	}
	if err := s.RecordWorkerLaunchProcess(ctx, a.ID, owner, nativeIdentity(82)); !errors.Is(err, ErrPhase) {
		t.Fatalf("capture changed: %v", err)
	}
	if err := s.TransferWorkerLaunch(ctx, a.ID, ReservationAttempt{}, b.ID, b.OriginCommandID, identity); !errors.Is(err, ErrPhase) {
		t.Fatalf("unowned transfer: %v", err)
	}
	if err := s.TransferWorkerLaunch(ctx, a.ID, owner, b.ID, b.OriginCommandID, identity); err != nil {
		t.Fatal(err)
	}
	if err := s.TransferWorkerLaunch(ctx, a.ID, owner, b.ID, b.OriginCommandID, identity); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishWorkerLaunch(ctx, a.ID, owner, &identity); !errors.Is(err, ErrPhase) {
		t.Fatalf("rewrote transferred owner: %v", err)
	}
	if attempts, err := s.ListWorkerLaunchAttempts(ctx); err != nil || len(attempts) != 0 {
		t.Fatalf("transferred residue: %+v %v", attempts, err)
	}
}

func TestWorkerLaunchRestartNeverRecapturesOrReplays(t *testing.T) {
	for _, capture := range []bool{false, true} {
		s := testStore(t, testProjectID)
		ctx := context.Background()
		b, _, _, err := s.CreateSpawn(ctx, spawn("cmd_restart_attempt"))
		if err != nil {
			t.Fatal(err)
		}
		a, owner, err := s.BeginWorkerLaunch(ctx, b.ID, b.OriginCommandID, "inspection")
		if err != nil {
			t.Fatal(err)
		}
		identity := nativeIdentity(91)
		if capture {
			if err := s.RecordWorkerLaunchProcess(ctx, a.ID, owner, identity); err != nil {
				t.Fatal(err)
			}
		}
		recovered, err := s.ClaimWorkerLaunchRecovery(ctx)
		if err != nil || len(recovered) != 1 {
			t.Fatalf("recovery: %+v %v", recovered, err)
		}
		if err := s.RecordWorkerLaunchProcess(ctx, a.ID, owner, identity); !errors.Is(err, ErrPhase) {
			t.Fatalf("old owner: %v", err)
		}
		if err := s.RecordWorkerLaunchProcess(ctx, a.ID, recovered[0].Owner, identity); !errors.Is(err, ErrPhase) {
			t.Fatalf("recovery recaptured: %v", err)
		}
		if err := s.TransferWorkerLaunch(ctx, a.ID, recovered[0].Owner, b.ID, b.OriginCommandID, identity); !errors.Is(err, ErrPhase) {
			t.Fatalf("recovery transferred: %v", err)
		}
		var absent = recovered[0].Attempt.ProcessEvidence
		if err := s.FinishWorkerLaunch(ctx, a.ID, recovered[0].Owner, absent); err != nil {
			t.Fatal(err)
		}
		pending, err := s.ListWorkerLaunchAttempts(ctx)
		if err != nil || (capture && len(pending) != 0) || (!capture && (len(pending) != 1 || pending[0].State != "unresolved")) {
			t.Fatalf("restart evidence: %+v %v", pending, err)
		}
		if !capture {
			if _, _, err := s.BeginWorkerLaunch(ctx, b.ID, b.OriginCommandID, "inspection"); !errors.Is(err, ErrAlreadyAcquired) {
				t.Fatalf("unresolved creator allowed relaunch: %v", err)
			}
		}
		if again, err := s.ClaimWorkerLaunchRecovery(ctx); err != nil || len(again) != 0 {
			t.Fatalf("repeated startup: %+v %v", again, err)
		}
	}
}
