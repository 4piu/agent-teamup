package worker

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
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

// storeCreatedWith opens a store file whose tables were created from ddl, with
// the meta row of room "room" and host "host".
func storeCreatedWith(t *testing.T, ddl string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "host.sqlite3")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ddl + `; INSERT INTO meta VALUES(1,4,'room','host',1)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// A store created before the comments inside its table definitions were
// reworded still opens, because only the tables, columns and constraints are
// compared.
func TestHostStoreAcceptsDefinitionsThatDifferOnlyInCommentsAndSpacing(t *testing.T) {
	older := hostDDL
	for _, change := range [][2]string{
		{"NULL when no app is running", "NULL when no app is running (older wording)"},
		{"-- At most one operation in progress per worker.", "-- At most one operation in progress per worker (older wording)."},
		{"a committed operation never undoes", "a committed operation never undoes (older wording)"},
		{"RemoveResult or UndoResult", "RemoveResult or UndoResult (older wording)"},
	} {
		if !strings.Contains(older, change[0]) {
			t.Fatalf("the schema has no comment %q to reword", change[0])
		}
		older = strings.Replace(older, change[0], change[1], 1)
	}
	spaced := strings.Replace(older, "CREATE TABLE workers (", "CREATE   TABLE\tworkers  (\n\n", 1)
	if !strings.Contains(hostDDL, "CHECK (id = 1)") {
		t.Fatal("the schema has no CHECK (id = 1) to respace")
	}
	tight := strings.Replace(hostDDL, "CHECK (id = 1)", "CHECK(id=1)", 1)
	commented := strings.Replace(hostDDL, "CHECK (id = 1)", "CHECK (id /* delimiter */=1)", 1)
	formFeed := strings.Replace(hostDDL, "CHECK (id = 1)", "CHECK (id\f=\f1)", 1)
	quotedBoundary := strings.Replace(hostDDL, "'forward' OR commit_state", "'forward'OR commit_state", 1)
	if quotedBoundary == hostDDL {
		t.Fatal("the schema has no 'forward' OR to respace")
	}
	for name, ddl := range map[string]string{"older comments": older, "extra spacing": spaced, "no spaces around an operator": tight,
		"comment between tokens": commented, "form feed": formFeed, "quoted text against a keyword": quotedBoundary} {
		path := storeCreatedWith(t, ddl)
		store, err := OpenHostStore(context.Background(), path, "room", "host")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		_ = store.Close()
	}
}

// A store whose tables really differ is still refused, whatever its comments.
func TestHostStoreRefusesRealDefinitionDifferencesDespiteMatchingComments(t *testing.T) {
	for name, change := range map[string][2]string{
		"column type":   {"  reason              TEXT,", "  reason              INTEGER,"},
		"constraint":    {"CHECK (phase = 'forward' OR commit_state <> 'committed')", "CHECK (phase = 'forward')"},
		"default value": {"acked_at_us    INTEGER", "acked_at_us    INTEGER DEFAULT 0"},
	} {
		if !strings.Contains(hostDDL, change[0]) {
			t.Fatalf("%s: the schema has no %q to change", name, change[0])
		}
		path := storeCreatedWith(t, strings.Replace(hostDDL, change[0], change[1], 1))
		_, err := OpenHostStore(context.Background(), path, "room", "host")
		if err == nil || err.Error() != "The worker store is from an older Teamup. Run the release upgrade first. ("+path+")" {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

func TestNormalizeSchemaSQLKeepsQuotedText(t *testing.T) {
	got := normalizeSchemaSQL("CREATE TABLE t (\n  a TEXT DEFAULT '-- not a  comment',  -- real comment\n  b TEXT /* block */ CHECK (b IN ('x',  'y'))\n)")
	want := normalizeSchemaSQL("CREATE TABLE t(a TEXT DEFAULT '-- not a  comment', b TEXT CHECK (b IN ('x','y')))")
	if got != want || !strings.Contains(got, "'-- not a  comment'") {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	for _, pair := range [][2]string{{"x<=1", "x < = 1"}, {"a||b", "a| |b"}, {"x = -1", "x = - 1"}} {
		if (normalizeSchemaSQL(pair[0]) == normalizeSchemaSQL(pair[1])) != (pair[0] == "x = -1") {
			t.Fatalf("%q and %q: compared equal = %v", pair[0], pair[1], normalizeSchemaSQL(pair[0]) == normalizeSchemaSQL(pair[1]))
		}
	}
	if normalizeSchemaSQL("x =-1") != normalizeSchemaSQL("x = -1") || normalizeSchemaSQL("'a'OR b") != normalizeSchemaSQL("'a' OR  b") {
		t.Fatal("optional whitespace between tokens changed the result")
	}
	if got := normalizeSchemaSQL("NOT   NULL /* c */ DEFAULT 1"); got != "NOT NULL DEFAULT 1" {
		t.Fatalf("words ran together: %q", got)
	}
}

// recordedHostSchemas holds, for each schema version, a hash of the store's
// structure (every table, index and constraint, after comments and spacing
// are removed). Raising hostSchemaVersion adds the new version's hash here.
var recordedHostSchemas = map[int]string{
	4: "d64c3aa51bb3bd75b1cd4dbc6c18717ebd8744740a43b0746a0848f4ff10d6f4",
}

// A change to the store's structure needs a new version number and a hand
// migration of the stores people already have. This fails when the structure
// changes while hostSchemaVersion stays the same; a comment or spacing edit is
// not a change.
func TestHostStoreStructureChangeNeedsANewVersion(t *testing.T) {
	rows, err := referenceHostSchema(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var structure strings.Builder
	for _, row := range rows {
		structure.WriteString(strings.Join(row[:], "\x1f") + "\x1e")
	}
	sum := sha256.Sum256([]byte(structure.String()))
	got := hex.EncodeToString(sum[:])
	recorded, ok := recordedHostSchemas[hostSchemaVersion]
	if !ok || recorded != got {
		t.Fatalf("the worker store's structure for schema version %d is %s, but %q is recorded.\n"+
			"If the structure changed on purpose, raise hostSchemaVersion, write the hand migration for existing stores, "+
			"and record the new version's hash in recordedHostSchemas. If only a comment or spacing changed, this test would not fail.",
			hostSchemaVersion, got, recorded)
	}
}
