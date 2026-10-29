package worker

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

// Verbatim normative fixture, dev-notes 3cb4cda. This exercises the real seam
// and its constraints, without opening a second runtime store or supporting the
// old binding schema. The actor/store replacement remains a separate checkpoint.
//
//go:embed testdata/host-store.sql
var testHostDDL string

func hostJournalFixture(t *testing.T, kind string, steps []journalStep) (*sql.DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "host.sqlite3")
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	db := reopenHostFixture(t, path)
	if _, err := db.Exec(testHostDDL); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO meta VALUES (1,1,'room','host',1);
		INSERT INTO workers(member_id,adapter,folder,template_id,template_json,run_switch,state,created_at_us,updated_at_us)
		VALUES ('member','claude-stream-json','/project','template','{}','stopped','stopped',1,1)`); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(steps)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO operation(member_id,command_id,kind,args_json,phase,steps_json,snapshot_json,commit_state,started_at_us)
		VALUES ('member','command',?,'{}','forward',?,'{}','none',1)`, kind, string(encoded)); err != nil {
		t.Fatal(err)
	}
	return db, path
}

func reopenHostFixture(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func readJournalFixture(t *testing.T, db *sql.DB) (string, roomCommit, []journalStep) {
	t.Helper()
	var run, state, encoded string
	var request, route sql.NullString
	err := db.QueryRow(`SELECT w.run_switch,o.commit_state,o.steps_json,o.commit_request_json,o.commit_route
		FROM workers w JOIN operation o USING(member_id) WHERE w.member_id='member'`).Scan(&run, &state, &encoded, &request, &route)
	if err != nil {
		t.Fatal(err)
	}
	var steps []journalStep
	if err := json.Unmarshal([]byte(encoded), &steps); err != nil {
		t.Fatal(err)
	}
	commit := roomCommit{State: state}
	if request.Valid {
		commit.Request = json.RawMessage(request.String)
	}
	if route.Valid {
		commit.Route = route.String
	}
	return run, commit, steps
}

func TestLocalCommitIsAtomicWithSwitchAndStepAcrossReopen(t *testing.T) {
	for _, rollback := range []bool{false, true} {
		t.Run(map[bool]string{false: "committed", true: "failed transaction"}[rollback], func(t *testing.T) {
			db, path := hostJournalFixture(t, "start", []journalStep{{Step: "set_switch", Status: "pending"}})
			injected := errors.New("write failed after worker change")
			writes := 0
			persist := func(next roomCommit) error {
				writes++
				tx, err := db.Begin()
				if err != nil {
					return err
				}
				defer tx.Rollback()
				if _, err := tx.Exec(`UPDATE workers SET run_switch='run' WHERE member_id='member'`); err != nil {
					return err
				}
				if rollback {
					return injected
				}
				encoded, err := json.Marshal([]journalStep{{Step: "set_switch", Status: "done"}})
				if err != nil {
					return err
				}
				if _, err := tx.Exec(`UPDATE operation SET steps_json=?,commit_state=?,commit_request_json=NULL,commit_route=NULL WHERE member_id='member'`, string(encoded), next.State); err != nil {
					return err
				}
				return tx.Commit()
			}
			got, err := commitLocal(roomCommit{State: "none"}, persist)
			if rollback && !errors.Is(err, injected) {
				t.Fatal(err)
			}
			if !rollback {
				if err != nil || got.State != "committed" || got.Request != nil || got.Route != "" {
					t.Fatalf("%+v %v", got, err)
				}
				if _, err := commitLocal(got, persist); err != nil {
					t.Fatal(err)
				}
			}
			if writes != 1 {
				t.Fatalf("local commit repeated %d writes", writes)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			restarted := reopenHostFixture(t, path)
			run, saved, steps := readJournalFixture(t, restarted)
			if saved.Request != nil || saved.Route != "" {
				t.Fatal("local commit fabricated an HTTP request")
			}
			if rollback {
				if run != "stopped" || saved.State != "none" || steps[0].Status != "pending" {
					t.Fatalf("partial commit: %s %+v %+v", run, saved, steps)
				}
			} else if run != "run" || saved.State != "committed" || steps[0].Status != "done" {
				t.Fatalf("lost commit: %s %+v %+v", run, saved, steps)
			}
		})
	}
}

func TestNormativeCommitConstraintsSeparateLocalAndRemote(t *testing.T) {
	db, _ := hostJournalFixture(t, "compact", []journalStep{{Step: "compact", Status: "pending"}})
	for _, tc := range []struct {
		name, state    string
		request, route any
		valid          bool
	}{
		{"before commit", "none", nil, nil, true},
		{"none with request", "none", "{}", "PUT /report", false},
		{"missing replay", "in_flight", nil, nil, false},
		{"missing route", "in_flight", "{}", nil, false},
		{"missing request", "committed", nil, "PUT /report", false},
		{"local committed", "committed", nil, nil, true},
		{"remote in flight", "in_flight", "{}", "PUT /report", true},
		{"remote committed", "committed", "{}", "PUT /report", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := db.Exec(`UPDATE operation SET commit_state=?,commit_request_json=?,commit_route=?`, tc.state, tc.request, tc.route)
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v err=%v", tc.valid, err)
			}
		})
	}
}

func TestUnknownCreateEffectSurvivesReopenWithVisibleDetail(t *testing.T) {
	db, path := hostJournalFixture(t, "create", []journalStep{{Step: "reserve", Status: "done"}, {Step: "create_conversation", Status: "pending"}})
	_, _, steps := readJournalFixture(t, db)
	in := pendingInput("create_conversation")
	in.Step = steps[1]
	resolution, err := resolvePendingEffect(context.Background(), in, &pendingApp{})
	if err != nil {
		t.Fatal(err)
	}
	steps[1].Status = "not_undone"
	steps[1].Detail = &resolution.NotUndone.Detail
	encoded, err := json.Marshal(steps)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE operation SET phase='undo',steps_json=?`, string(encoded)); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	_, commit, saved := readJournalFixture(t, reopenHostFixture(t, path))
	if commit.State != "none" || saved[1].Status != "not_undone" || saved[1].Detail == nil || *saved[1].Detail != resolution.NotUndone.Detail {
		t.Fatalf("unknown effect lost: %+v %+v", commit, saved)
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
