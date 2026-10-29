package worker

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"
)

func TestLocalCommitIsAtomicWithSwitchAndStepAcrossReopen(t *testing.T) {
	for _, rollback := range []bool{false, true} {
		t.Run(map[bool]string{false: "committed", true: "failed transaction"}[rollback], func(t *testing.T) {
			ctx := context.Background()
			s, path := openActorStore(t)
			w := sampleWorker()
			op := operationRecord{MemberID: w.MemberID, CommandID: "command", Kind: "start", Args: json.RawMessage(`{}`), Phase: "forward", Steps: []journalStep{{Step: "set_switch", Status: "pending"}}, Snapshot: json.RawMessage(`{}`), Commit: roomCommit{State: "none"}, StartedAtUS: 1}
			if err := s.save(ctx, &w, &op); err != nil {
				t.Fatal(err)
			}
			if rollback {
				if _, err := s.db.Exec(`CREATE TRIGGER fail_commit BEFORE UPDATE ON operation BEGIN SELECT RAISE(ABORT,'injected'); END`); err != nil {
					t.Fatal(err)
				}
			}
			w.RunSwitch = "run"
			op.Steps[0].Status = "done"
			_, err := commitLocal(op.Commit, func(next roomCommit) error { op.Commit = next; return s.save(ctx, &w, &op) })
			if rollback {
				if err == nil {
					t.Fatal("wanted failed write")
				}
				if _, err := s.db.Exec(`DROP TRIGGER fail_commit`); err != nil {
					t.Fatal(err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			_ = s.Close()
			s, err = OpenHostStore(ctx, path, "room", "host")
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			saved, err := s.loadWorker(ctx, w.MemberID)
			if err != nil {
				t.Fatal(err)
			}
			journal, err := s.loadOperation(ctx, w.MemberID)
			if err != nil {
				t.Fatal(err)
			}
			if rollback {
				if saved.RunSwitch != "stopped" || journal.Commit.State != "none" || journal.Steps[0].Status != "pending" {
					t.Fatalf("partial transaction: %+v %+v", saved, journal)
				}
			} else if saved.RunSwitch != "run" || journal.Commit.State != "committed" || journal.Steps[0].Status != "done" {
				t.Fatalf("lost commit: %+v %+v", saved, journal)
			}
		})
	}
}
func TestNormativePhaseAndCommitConstraints(t *testing.T) {
	ctx := context.Background()
	s, _ := openActorStore(t)
	w := sampleWorker()
	op := operationRecord{MemberID: w.MemberID, CommandID: "command", Kind: "compact", Args: []byte(`{}`), Phase: "forward", Steps: []journalStep{{Step: "compact", Status: "pending"}}, Snapshot: []byte(`{}`), Commit: roomCommit{State: "none"}, StartedAtUS: 1}
	if err := s.save(ctx, &w, &op); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		phase, state string
		failure      any
		valid        bool
	}{
		{"forward", "none", nil, true}, {"forward", "in_flight", nil, true}, {"forward", "committed", nil, true},
		{"forward", "none", "failure", false}, {"undo", "none", nil, false}, {"undo", "none", "failure", true}, {"undo", "in_flight", "failure", true}, {"undo", "committed", "failure", false},
	} {
		_, err := s.db.Exec(`UPDATE operation SET phase=?,commit_state=?,failure_text=?`, tc.phase, tc.state, tc.failure)
		if (err == nil) != tc.valid {
			t.Fatalf("%+v: %v", tc, err)
		}
	}
}
func TestUnknownCreateEffectSurvivesReopenWithVisibleDetail(t *testing.T) {
	ctx := context.Background()
	s, path := openActorStore(t)
	w := sampleWorker()
	in := pendingInput("create_conversation")
	r, err := resolvePendingEffect(ctx, in, &pendingApp{})
	if err != nil {
		t.Fatal(err)
	}
	op := operationRecord{MemberID: w.MemberID, CommandID: "command", Kind: "create", Args: []byte(`{}`), Phase: "undo", FailureText: &r.FailureText, Steps: []journalStep{{Step: "reserve", Status: "done"}, {Step: "create_conversation", Status: "not_undone", Reason: r.NotUndone.Reason, Detail: &r.NotUndone.Detail}}, Snapshot: []byte(`{}`), Commit: roomCommit{State: "none"}, StartedAtUS: 1}
	if err := s.save(ctx, &w, &op); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	s, err = OpenHostStore(ctx, path, "room", "host")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	saved, err := s.loadOperation(ctx, w.MemberID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Steps[1].Reason != "unknown_effect" || *saved.Steps[1].Detail != *op.Steps[1].Detail {
		t.Fatalf("lost unknown effect: %+v", saved)
	}
}
func TestLocalCommitRejectsRemoteStateBeforeWriting(t *testing.T) {
	for _, saved := range []roomCommit{{State: "in_flight"}, {State: "bogus"}, {State: "none", Request: json.RawMessage(`{}`)}, {State: "committed", Route: "PUT /report"}} {
		called := false
		_, err := commitLocal(saved, func(roomCommit) error { called = true; return nil })
		if err == nil || called {
			t.Fatalf("accepted %+v; called=%v", saved, called)
		}
	}
}
func TestHostStoreACKNeedsLaterPendingList(t *testing.T) {
	ctx := context.Background()
	s, _ := openActorStore(t)
	o := outcomeRecord{CommandID: "command", MemberID: "member", Outcome: "done", RecordedAtUS: 1}
	if err := s.saveOutcome(ctx, o); err != nil {
		t.Fatal(err)
	}
	if err := s.acknowledgeOutcome(ctx, o, 10); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		fetched int64
		pending map[string]bool
	}{{9, nil}, {10, nil}, {11, map[string]bool{"command": true}}} {
		if err := s.pruneOutcomes(ctx, "member", tc.fetched, tc.pending); err != nil {
			t.Fatal(err)
		}
		if _, err := s.loadOutcome(ctx, "command"); err != nil {
			t.Fatal("early deletion", err)
		}
	}
	if err := s.pruneOutcomes(ctx, "member", 12, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.loadOutcome(ctx, "command"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
}
