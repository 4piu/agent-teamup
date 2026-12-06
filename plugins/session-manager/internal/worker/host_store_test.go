package worker

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter/adaptertest"
)

func openActorStore(t *testing.T) (*HostStore, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "host.sqlite3")
	s, err := OpenHostStore(context.Background(), path, "room", "host")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, path
}
func sampleWorker() WorkerRecord {
	return WorkerRecord{MemberID: "member", Adapter: "claude-stream-json", Folder: ".", TemplateID: "template", TemplateJSON: []byte(`{}`), RunSwitch: "stopped", State: "stopped", CreatedAtUS: 1, UpdatedAtUS: 1}
}
func TestHostStoreRejectsUnsupportedShapeWithoutMutation(t *testing.T) {
	for _, setup := range []string{`CREATE TABLE old_bindings(id TEXT)`, `CREATE TABLE meta(id INTEGER)`, hostDDL + `; INSERT INTO meta VALUES(1,4,'another-room','host',1)`} {
		path := filepath.Join(t.TempDir(), "host.sqlite3")
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(setup); err != nil {
			t.Fatal(err)
		}
		before := schemaText(t, db)
		_ = db.Close()
		if err := os.Chmod(path, 0600); err != nil {
			t.Fatal(err)
		}
		_, err = OpenHostStore(context.Background(), path, "room", "host")
		if err == nil || err.Error() != "The worker store is from an older Teamup. Run the release upgrade first. ("+path+")" {
			t.Fatalf("%v", err)
		}
		db, err = sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		if after := schemaText(t, db); before != after {
			t.Fatal("unsupported store mutated")
		}
		_ = db.Close()
	}
}
func schemaText(t *testing.T, db *sql.DB) string {
	t.Helper()
	rows, err := db.Query(`SELECT type,name,tbl_name,coalesce(sql,'') FROM sqlite_master ORDER BY type,name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out strings.Builder
	for rows.Next() {
		var a, b, c, d string
		if err := rows.Scan(&a, &b, &c, &d); err != nil {
			t.Fatal(err)
		}
		out.WriteString(a + b + c + d)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out.String()
}
func TestHostStoreAtomicOutcomeAndReopen(t *testing.T) {
	ctx := context.Background()
	s, path := openActorStore(t)
	w := sampleWorker()
	op := operationRecord{MemberID: w.MemberID, CommandID: "command", Kind: "stop", Args: []byte(`{}`), Phase: "forward", Steps: []journalStep{{Step: "set_switch", Status: "pending"}}, Snapshot: []byte(`{}`), Commit: roomCommit{State: "none"}, StartedAtUS: 1}
	if err := s.save(ctx, &w, &op); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`CREATE TRIGGER fail_outcome BEFORE INSERT ON outcomes BEGIN SELECT RAISE(ABORT,'injected'); END`); err != nil {
		t.Fatal(err)
	}
	outcome := outcomeRecord{CommandID: op.CommandID, MemberID: w.MemberID, Outcome: "done", RecordedAtUS: 2}
	if err := s.finish(ctx, &w, op, outcome, false); err == nil {
		t.Fatal("wanted injected rollback")
	}
	if _, err := s.loadOperation(ctx, w.MemberID); err != nil {
		t.Fatal("journal deleted on failed finish", err)
	}
	if _, err := s.db.Exec(`DROP TRIGGER fail_outcome`); err != nil {
		t.Fatal(err)
	}
	if err := s.finish(ctx, &w, op, outcome, false); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	s, err := OpenHostStore(ctx, path, "room", "host")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.loadOperation(ctx, w.MemberID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("operation retained %v", err)
	}
	got, err := s.loadOutcome(ctx, op.CommandID)
	if err != nil || got.Outcome != "done" {
		t.Fatalf("%+v %v", got, err)
	}
	adaptertest.CheckPrivateFile(t, path)
}

func TestHostStoreForeignKeysSurviveConnectionReplacement(t *testing.T) {
	ctx := context.Background()
	s, _ := openActorStore(t)
	s.db.SetMaxIdleConns(0) // force each subsequent transaction onto a new connection
	w := sampleWorker()
	op := operationRecord{MemberID: w.MemberID, CommandID: "command", Kind: "remove", Args: []byte(`{"conversation":"keep"}`), Phase: "forward", Steps: []journalStep{}, Snapshot: []byte(`{"conversation":"keep"}`), Commit: roomCommit{State: "committed"}, StartedAtUS: 1}
	if err := s.save(ctx, &w, &op); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM workers WHERE member_id=?`, w.MemberID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.loadOperation(ctx, w.MemberID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("connection replacement lost cascade", err)
	}
}
