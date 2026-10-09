package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
)

func TestNoStartProofRequiresExactOwnerAndAnUncapturedAttempt(t *testing.T) {
	ctx := context.Background()
	proof := nativeprocess.WrapLaunchError(errors.New("exec failed"), false, nativeprocess.Identity{})
	for _, captured := range []bool{false, true} {
		t.Run(map[bool]string{false: "uncaptured", true: "captured"}[captured], func(t *testing.T) {
			s := testStore(t, testProjectID)
			b, _, _, err := s.CreateSpawn(ctx, spawn("cmd_no_start"))
			if err != nil {
				t.Fatal(err)
			}
			a, owner, err := s.BeginWorkerLaunch(ctx, b.ID, b.OriginCommandID, "worker")
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(a.ID, owner.hash()) || len(a.ID) != len("wla_")+32 {
				t.Fatal("attempt identity exposes the owner capability hash")
			}
			if captured {
				if err := s.RecordWorkerLaunchProcess(ctx, a.ID, owner, nativeIdentity(82)); err != nil {
					t.Fatal(err)
				}
			}
			recovery := owner
			recovery.recovery = true
			for _, bad := range []ReservationAttempt{{}, recovery} {
				if err := s.FinishWorkerLaunchNotStarted(ctx, a.ID, bad, proof); !errors.Is(err, ErrPhase) {
					t.Fatalf("unowned or recovery no-start evidence accepted: %v", err)
				}
			}
			for _, bad := range []error{errors.New("launch failed"), nativeprocess.WrapLaunchError(errors.New("failed"), true, nativeprocess.Identity{})} {
				if err := s.FinishWorkerLaunchNotStarted(ctx, a.ID, owner, bad); !errors.Is(err, ErrPhase) {
					t.Fatalf("inferred no-start: %v", err)
				}
			}
			err = s.FinishWorkerLaunchNotStarted(ctx, a.ID, owner, proof)
			if captured {
				if !errors.Is(err, ErrPhase) {
					t.Fatalf("no-start overwrote process proof: %v", err)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				if pending, err := s.ListWorkerLaunchAttempts(ctx); err != nil || len(pending) != 0 {
					t.Fatalf("no-start left a live gate: %+v %v", pending, err)
				}
				if _, _, err := s.BeginWorkerLaunch(ctx, b.ID, b.OriginCommandID, "worker"); err != nil {
					t.Fatalf("proved failed exec permanently fenced worker: %v", err)
				}
			}
		})
	}
}

func TestReservationAndProbeNoStartProofIsPersistedAndCannotOverwriteCapture(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	proof := nativeprocess.WrapLaunchError(errors.New("exec failed"), false, nativeprocess.Identity{})
	r := reservationRequest("cmd_reservation_no_start")
	if _, _, err := s.ReserveBinding(ctx, r); err != nil {
		t.Fatal(err)
	}
	if err := s.RegisterReservation(ctx, r.CommandID, "", 0); err != nil {
		t.Fatal(err)
	}
	owner, err := s.AttemptReservation(ctx, r.CommandID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.FinishReservationNotStarted(ctx, r.CommandID, ReservationAttempt{}, proof, "exec_failed", "exec never started"); !errors.Is(err, ErrPhase) {
		t.Fatalf("wrong owner accepted: %v", err)
	}
	if err := s.FinishReservationNotStarted(ctx, r.CommandID, owner, proof, "exec_failed", "exec never started"); err != nil {
		t.Fatal(err)
	}
	got := requireReservation(t, s, r.CommandID)
	if got.State != "failed" || got.ProcessEvidence != nil || !got.ReportPending {
		t.Fatalf("no-start reservation: %+v", got)
	}
	for _, captured := range []bool{false, true} {
		p, err := s.BeginProbe(ctx, "codex-app-server")
		if err != nil {
			t.Fatal(err)
		}
		if captured {
			if err := s.RecordProbeProcess(ctx, p.ID, nativeIdentity(85)); err != nil {
				t.Fatal(err)
			}
		}
		err = s.FinishProbeNotStarted(ctx, p.ID, proof)
		if captured {
			if !errors.Is(err, ErrPhase) {
				t.Fatalf("no-start overwrote probe capture: %v", err)
			}
		} else {
			if err != nil {
				t.Fatal(err)
			}
			got, err := s.ProbeAttempt(ctx, p.ID)
			if err != nil || got.State != "closed" {
				t.Fatalf("no-start probe: %+v %v", got, err)
			}
		}
	}
}
