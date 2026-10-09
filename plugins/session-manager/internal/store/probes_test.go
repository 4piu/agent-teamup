package store

import (
	"context"
	"errors"
	"testing"
)

func TestProbeAttemptOwnsOnlyOneExactProcess(t *testing.T) {
	ctx := context.Background()
	state := testStore(t, testProjectID)
	p, err := state.BeginProbe(ctx, "codex-app-server")
	if err != nil || p.State != "attempted" {
		t.Fatalf("probe=%+v err=%v", p, err)
	}
	identity, other := nativeIdentity(61), nativeIdentity(62)
	if err := state.FinishProbe(ctx, p.ID, &identity); !errors.Is(err, ErrCommandConflict) {
		t.Fatalf("missing capture closed: %v", err)
	}
	if err := state.RecordProbeProcess(ctx, p.ID, identity); err != nil {
		t.Fatal(err)
	}
	if err := state.RecordProbeProcess(ctx, p.ID, identity); err != nil {
		t.Fatal(err)
	}
	if err := state.RecordProbeProcess(ctx, p.ID, other); !errors.Is(err, ErrCommandConflict) {
		t.Fatalf("changed identity: %v", err)
	}
	if err := state.FinishProbe(ctx, p.ID, &other); !errors.Is(err, ErrCommandConflict) {
		t.Fatalf("unowned absence: %v", err)
	}
	if err := state.FinishProbe(ctx, p.ID, &identity); err != nil {
		t.Fatal(err)
	}
	got, err := state.ProbeAttempt(ctx, p.ID)
	if err != nil || got.State != "closed" || got.ProcessEvidence == nil || *got.ProcessEvidence != identity {
		t.Fatalf("closed=%+v err=%v", got, err)
	}
	if err := state.FinishProbe(ctx, p.ID, &identity); err != nil {
		t.Fatal(err)
	}
	if err := state.RecordProbeProcess(ctx, p.ID, other); !errors.Is(err, ErrPhase) {
		t.Fatalf("closed attempt reopened: %v", err)
	}
	var bindings, journals int
	if err := state.db.QueryRow(`SELECT count(*) FROM bindings`).Scan(&bindings); err != nil {
		t.Fatal(err)
	}
	if err := state.db.QueryRow(`SELECT count(*) FROM journals`).Scan(&journals); err != nil {
		t.Fatal(err)
	}
	if bindings != 0 || journals != 0 {
		t.Fatalf("probe invented worker identity: %d bindings, %d journals", bindings, journals)
	}
}

func TestProbeCaptureGapAndUnprovedExitStayUnresolved(t *testing.T) {
	for _, capture := range []bool{false, true} {
		ctx := context.Background()
		state := testStore(t, testProjectID)
		p, err := state.BeginProbe(ctx, "opencode")
		if err != nil {
			t.Fatal(err)
		}
		if capture {
			if err := state.RecordProbeProcess(ctx, p.ID, nativeIdentity(71)); err != nil {
				t.Fatal(err)
			}
		}
		if err := state.FinishProbe(ctx, p.ID, nil); err != nil {
			t.Fatal(err)
		}
		got, err := state.ProbeAttempt(ctx, p.ID)
		if err != nil || got.State != "unresolved" {
			t.Fatalf("uncertain exit=%+v err=%v", got, err)
		}
		if err := state.FinishProbe(ctx, p.ID, nil); err != nil {
			t.Fatal(err)
		}
		if err := state.RecordProbeProcess(ctx, p.ID, nativeIdentity(72)); !errors.Is(err, ErrPhase) {
			t.Fatalf("unresolved attempt relaunched: %v", err)
		}
	}
}
