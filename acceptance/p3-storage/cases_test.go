//go:build acceptance

package p3storage

import (
	"database/sql"
	"encoding/json"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// A1: the owner browses the project folder after a normal session. Names,
// modes and the absence of the old folders are contract A8 row A1.
func TestA1FiveFolderLayout(t *testing.T) {
	f := newFixture(t)
	f.up()
	op := f.operator()
	f.enroll("a1", "A1 Agent")
	conn := f.connect("a1", "A1 Agent", nil)
	if conn.Handle == "" {
		t.Fatalf("fixture precondition: scripted agent could not connect: %d %s", conn.Result.Status, conn.Result.Body)
	}
	var memberID string
	for _, m := range f.members(op) {
		if m.Kind == "agent" && m.Name == "A1 Agent" {
			memberID = m.ID
		}
	}
	if memberID == "" {
		t.Fatal("fixture precondition: the scripted agent is not a member")
	}
	sender := f.sender()
	f.post(sender, f.channelID(op), memberID, "a1 hello", nil)
	if m := f.post(sender, f.channelID(op), memberID, "a1 with a file", []byte("a1 attachment\n")); len(m.Attachments) != 1 {
		t.Fatalf("fixture precondition: the attachment was not admitted: %+v", m)
	}
	f.down()
	f.up() // a second start leaves server.previous.log
	f.down()

	var problems []string
	bad := func(format string, args ...any) { problems = append(problems, sprintf(format, args...)) }
	root := f.teamup()
	// .gitignore is written by init; plugin-bundles.json exists only when a plugin
	// is installed, and none is here (A12).
	want := []string{".gitignore", "config/", "data/", "logs/", "programs/", "project.json", "run/", "toolchain.json"}
	if got := topLevel(t, root); strings.Join(got, " ") != strings.Join(want, " ") {
		bad(".teamup holds %v, want exactly %v", got, want)
	}
	for _, rel := range []string{"data/room.sqlite3", "data/attachments", "programs/core/teamup-core", "run/exchange", "run/toolchain.lock", "logs/server.log", "logs/server.previous.log"} {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
			bad("missing %s", rel)
		}
	}
	for _, rel := range []string{"bin", "plugins", "exchange", "state", "plugin-config"} {
		if _, err := os.Lstat(filepath.Join(root, rel)); err == nil {
			bad("old top-level %s still exists", rel)
		}
	}
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		rel, _ := filepath.Rel(root, path)
		if err != nil || rel == "." || rel == "programs" || strings.HasPrefix(rel, "programs"+string(filepath.Separator)) {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		wantMode := os.FileMode(0o600)
		if d.IsDir() {
			wantMode = 0o700
		}
		if info.Mode().Perm() != wantMode && info.Mode().Type()&(os.ModeSocket|os.ModeNamedPipe) == 0 {
			bad("%s mode %v, want %v", rel, info.Mode().Perm(), wantMode)
		}
		return nil
	})
	if len(problems) > 0 {
		sort.Strings(problems)
		t.Fatalf("project layout does not match contract A8 row A1:\n  %s\nlisting: %v", strings.Join(problems, "\n  "), topLevel(t, root))
	}
}

// A7 (room half): a store with a different schema version is refused and the
// file is not touched. The session-manager store half is planned; see the
// catalog.
func TestA7WrongSchemaRefused(t *testing.T) {
	f := newFixture(t)
	f.up()
	f.down()
	var db string
	_ = filepath.WalkDir(f.teamup(), func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == "room.sqlite3" {
			db = path
		}
		return nil
	})
	if db == "" {
		t.Fatal("fixture precondition: no room.sqlite3 after a start and stop")
	}
	conn, err := sql.Open("sqlite", db)
	if err != nil {
		t.Fatal(err)
	}
	// A migration the executable has never heard of: another schema version.
	if _, err := conn.Exec(`INSERT INTO schema_migrations(migration_number, migration_name, checksum_sha256, applied_at_us) VALUES(9999, 'p3_other_version', zeroblob(32), 1)`); err != nil {
		t.Fatalf("fixture precondition: mark other schema version: %v", err)
	}
	if _, err := conn.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	for _, side := range []string{"-wal", "-shm"} {
		_ = os.Remove(db + side)
	}
	before := sha256File(t, db)
	out, errOut, code := f.run("server", "up", "-d")
	text := strings.ToLower(out + errOut)
	if code == 0 {
		t.Fatalf("a room started on a database with another schema version (exit 0):\n%s", out+errOut)
	}
	if !strings.Contains(text, "schema") {
		t.Fatalf("refusal does not name the schema mismatch (exit %d):\n%s", code, out+errOut)
	}
	if after := sha256File(t, db); after != before {
		t.Fatalf("refused start modified the database: sha256 %s -> %s", before, after)
	}
}

var connectionIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// C1: newest connection wins (contract A8 row C1).
func TestC1NewestConnectionWins(t *testing.T) {
	f := newFixture(t)
	f.up()
	op := f.operator()
	memberID := f.enroll("c1", "C1 Agent")
	a := f.connect("c1", "C1 Agent", nil)
	if a.Handle == "" {
		t.Fatalf("fixture precondition: first connection refused: %d %s", a.Result.Status, a.Result.Body)
	}
	// A valid cursor gets no snapshot frame (D6); the stream is open once the
	// server answered 200, which openLedger waits for.
	stream := f.openLedger(a.Handle, f.through(op))

	b := f.connect("c1", "C1 Agent", nil)
	if b.Handle == "" {
		t.Fatalf("second connection for the same member was not accepted: %d %s", b.Result.Status, b.Result.Body)
	}
	if !connectionIDPattern.MatchString(b.ConnectionID) {
		t.Fatalf("new connection's bootstrap connection_id %q is not 32 hex characters:\n%s", b.ConnectionID, b.Result.Body)
	}
	closedBy := time.Now().Add(5 * time.Second)
	f.waitFor(time.Until(closedBy), func() bool { _, ended := stream.ended(); return ended }, "old connection's stream closing within 5 s")
	if !streamHasReplacedEvent(stream) {
		t.Fatalf("old connection's stream did not end with {\"type\":\"connection.closed\",\"reason\":\"replaced\"}:\n%s", stream.text())
	}
	if r := f.do(http.MethodPost, "/v1/session:heartbeat", a.Handle, nil); r.Status < 400 || r.errorCode() != "replaced" {
		t.Fatalf("a request with the replaced handle must be refused with replaced, got %d %s", r.Status, r.Body)
	}
	if r := f.do(http.MethodPost, "/v1/session:heartbeat", b.Handle, nil); r.Status >= 400 {
		t.Fatalf("the new connection's handle was refused: %d %s", r.Status, r.Body)
	}
	for _, m := range f.members(op) {
		if m.ID == memberID && m.Presence != "online" {
			t.Fatalf("presence is %q after the swap, want online", m.Presence)
		}
	}
	// Only the new connection receives events afterwards.
	newer := f.openLedger(b.Handle, f.through(op))
	sent := f.post(f.sender(), f.channelID(op), memberID, "c1 after swap", nil)
	f.waitFor(5*time.Second, func() bool { return sawAll(newer, []string{sent.ID}) == 1 }, "the event about the new message on the new connection")
	if sawAll(stream, []string{sent.ID}) != 0 {
		t.Fatalf("the replaced connection still received events:\n%s", stream.text())
	}
}

// C7: a connector whose protocol differs from the room's is refused with
// teamup_updated on both attach routes and nothing changes (contract A8 row C7).
func TestC7OldConnectorRefused(t *testing.T) {
	f := newFixture(t)
	f.up()
	op := f.operator()
	before := len(f.members(op))
	for _, route := range []string{"/v1/sessions/agent:join", "/v1/sessions/agent"} {
		// A missing connector_protocol, 0 and 2 are all refused the same way.
		for name, mutate := range map[string]func(map[string]any){
			"missing": func(b map[string]any) { delete(b, "connector_protocol") },
			"zero":    func(b map[string]any) { b["connector_protocol"] = 0 },
			"two":     func(b map[string]any) { b["connector_protocol"] = 2 },
		} {
			body := agentBody("c7-"+name, "C7 Old")
			if route == "/v1/sessions/agent:join" {
				body["idempotency_key"] = "p3-c7-" + name
			}
			mutate(body)
			r := f.do(http.MethodPost, route, "", body)
			if r.Status < 400 || r.errorCode() != "teamup_updated" {
				t.Fatalf("%s with %s connector_protocol: want a refusal with error code teamup_updated, got %d %s", route, name, r.Status, r.Body)
			}
			if got := r.errorMessage(); got != "Teamup was updated. Restart this app to reconnect." {
				t.Fatalf("%s with %s connector_protocol: refusal message %q, want the exact update sentence", route, name, got)
			}
		}
	}
	if after := len(f.members(op)); after != before {
		t.Fatalf("refused attaches changed the member list: %d -> %d", before, after)
	}
}

// streamHasReplacedEvent requires the exact last event, connection.closed with
// reason replaced (contract A9), decoded from frame data, followed by the end
// of the stream.
func streamHasReplacedEvent(l *ledger) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := len(l.frames) - 1; i >= 0; i-- {
		var ev struct{ Type, Reason string }
		if l.frames[i].Data == "" || json.Unmarshal([]byte(l.frames[i].Data), &ev) != nil {
			continue
		}
		return ev.Type == "connection.closed" && ev.Reason == "replaced"
	}
	return false
}

func sprintf(format string, args ...any) string { return fmtSprintf(format, args...) }
