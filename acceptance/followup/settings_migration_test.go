//go:build acceptance && workerhost

package followup

import (
	"database/sql"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/storage"
)

// the migration on a populated copy. The 6add2d78 core (FU_BINARY_BASE
// with FU_EXPECTED_SHA256_BASE) populates a store; the room is stopped; a
// VACUUM INTO copy is opened the way the production room opens it
// (storage.Open, as acceptance/sandbox/setup.sh does), which upgrades it with
// the candidate's own migrations after writing a copy of the old file.

type currentSettingsShape struct {
	counts    map[string]int      // table -> rows, for agent_members, messages and every table referencing messages
	columns   map[string][]string // table -> ordered column names
	objects   map[string]string   // index/trigger name -> normalised SQL
	fts       map[string][]int64  // search word -> message_fts rowids
	fkCheck   int
	populated map[string]int // messages rows with the column set
	hasTable  map[string]bool
}

var currentSettingsSpace = regexp.MustCompile(`\s+`)

func currentSettingsRead(t *testing.T, path string, words []string) currentSettingsShape {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := currentSettingsShape{populated: map[string]int{}, counts: map[string]int{}, columns: map[string][]string{}, objects: map[string]string{}, fts: map[string][]int64{}, hasTable: map[string]bool{}}
	all := currentSettingsStrings(t, db, `SELECT name FROM sqlite_master WHERE type = 'table'`)
	for _, n := range all {
		s.hasTable[n] = true
	}
	tables := []string{"agent_members", "messages"}
	for _, n := range all {
		if n == "messages" || n == "agent_members" || strings.HasPrefix(n, "sqlite_") || strings.HasPrefix(n, "messages_fts") {
			continue
		}
		if currentSettingsStrings(t, db, `SELECT 1 FROM pragma_foreign_key_list(?) WHERE "table" = 'messages' LIMIT 1`, n) != nil {
			tables = append(tables, n)
		}
	}
	for _, n := range tables {
		var c int
		if err := db.QueryRow(`SELECT count(*) FROM "` + n + `"`).Scan(&c); err != nil {
			t.Fatalf("count %s: %v", n, err)
		}
		s.counts[n] = c
	}
	for _, col := range []string{"reply_to_message_id", "reply_by_us", "regarding_message_id"} {
		var c int
		if err := db.QueryRow(`SELECT count(*) FROM messages WHERE "` + col + `" IS NOT NULL`).Scan(&c); err != nil {
			t.Fatalf("count messages with %s: %v", col, err)
		}
		s.populated[col] = c
	}
	for _, n := range []string{"agent_members", "messages"} {
		s.columns[n] = currentSettingsStrings(t, db, `SELECT name FROM pragma_table_info(?) ORDER BY cid`, n)
	}
	rows, err := db.Query(`SELECT name, sql FROM sqlite_master WHERE type IN ('index', 'trigger') AND sql IS NOT NULL AND (tbl_name IN ('agent_members', 'messages'))`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var name, stmt string
		_ = rows.Scan(&name, &stmt)
		s.objects[name] = strings.TrimSpace(currentSettingsSpace.ReplaceAllString(stmt, " "))
	}
	rows.Close()
	for _, w := range words {
		r, err := db.Query(`SELECT rowid FROM messages_fts WHERE messages_fts MATCH ? ORDER BY rowid`, w)
		if err != nil {
			t.Fatalf("full-text search %q: %v", w, err)
		}
		for r.Next() {
			var id int64
			_ = r.Scan(&id)
			s.fts[w] = append(s.fts[w], id)
		}
		r.Close()
	}
	fk, err := db.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	for fk.Next() {
		s.fkCheck++
	}
	fk.Close()
	return s
}

func currentSettingsCopyFile(t *testing.T, src, dst string) {
	t.Helper()
	in, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestCurrentSettingsMigration(t *testing.T) {
	base, baseSHA := os.Getenv("FU_BINARY_BASE"), os.Getenv("FU_EXPECTED_SHA256_BASE")
	if base == "" || baseSHA == "" {
		t.Skip("FU_BINARY_BASE and FU_EXPECTED_SHA256_BASE name the 6add2d78 core that populates the store")
	}
	oldBinary, oldSHA := binary, os.Getenv("FU_EXPECTED_SHA256")
	binary = base
	_ = os.Setenv("FU_EXPECTED_SHA256", baseSHA)
	f := newFixture(t)
	binary = oldBinary
	_ = os.Setenv("FU_EXPECTED_SHA256", oldSHA)

	f.up()
	human := f.sender()
	a := f.liveActor("migrated-settings-a")
	b := f.liveActor("migrated-settings-b")
	c := f.liveActor("migrated-settings-c")
	words := []string{"zebrafish", "quokka", "marmoset"}
	ch := f.channelID(human)
	send := func(to, text string, within int) string {
		body := map[string]any{"channel_id": ch, "recipient_member_ids": []string{to}, "priority": "normal", "content": map[string]any{"format": "text/plain", "text": text}}
		if within > 0 {
			body["reply_within_ms"] = within
		}
		r := f.liveJSON("POST", "/v1/messages", human, body)
		liveSetupCheck(t, r, 201, "")
		var d struct {
			Message struct {
				ID string `json:"id"`
			} `json:"message"`
		}
		_ = json.Unmarshal(r.body, &d)
		return d.Message.ID
	}
	first := send(a.id, "t8 zebrafish request", 600000)
	send(a.id, "t8 quokka plain", 0)
	send(b.id, "t8 marmoset to be dismissed", 0)
	send(c.id, "t8 reply deadline soon", 2000) // overdue: the room mails a reminder that regards it
	r := f.liveJSON("POST", "/v1/messages", a.handle, map[string]any{"channel_id": ch, "recipient_member_ids": []string{f.humanID(human)}, "priority": "normal", "reply_to_message_id": first,
		"content": map[string]any{"format": "text/plain", "text": "t8 a answers"}})
	if r.status != 201 {
		t.Fatalf("CURRENT_SETTINGS_SETUP_FAILURE: the reply to %s was refused (%d %s)", first, r.status, r.body)
	}
	// An attachment and a reaction, so the tables that reference messages are populated.
	if m := f.post(human, ch, a.id, "t8 marmoset attachment", []byte("t8 attached file")); len(m.Attachments) == 0 {
		t.Fatalf("CURRENT_SETTINGS_SETUP_FAILURE: the attachment send returned no attachment")
	}
	if rr := f.liveJSON("POST", "/v1/messages/"+first+"/reactions", human, map[string]any{"emoji": "👍"}); rr.status != 200 && rr.status != 201 && rr.status != 204 {
		t.Fatalf("CURRENT_SETTINGS_SETUP_FAILURE: the reaction: %d %s", rr.status, rr.body)
	}
	mb := f.currentSettingsMember(human, b.id)
	dr := f.liveJSON("POST", "/v1/members/"+b.id+":dismiss", f.operator(), map[string]any{"expected_revision": mb.Revision, "confirm": true, "options": map[string]any{"delete_native_session": false}, "idempotency_key": "migrated-settings-dismiss"})
	if dr.status != 200 && dr.status != 202 {
		t.Fatalf("CURRENT_SETTINGS_SETUP_FAILURE: dismissal: %d %s", dr.status, dr.body)
	}
	time.Sleep(5 * time.Second) // the deadline passes and the room's mail is written
	f.down()

	// The populated store, as the base core left it, and its migrated twin.
	before := filepath.Join(f.root, "migrated-settings-before.sqlite3")
	live, err := sql.Open("sqlite", "file:"+filepath.Join(f.teamup(), "data", "room.sqlite3")+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := live.Exec("VACUUM INTO ?", before); err != nil {
		t.Fatalf("CURRENT_SETTINGS_SETUP_FAILURE: VACUUM INTO: %v", err)
	}
	live.Close()
	if err := os.Chmod(before, 0o600); err != nil {
		t.Fatal(err)
	}
	after := filepath.Join(f.root, "migrated-settings-after.sqlite3")
	currentSettingsCopyFile(t, before, after)
	projectRaw, err := os.ReadFile(filepath.Join(f.teamup(), "project.json"))
	if err != nil {
		t.Fatal(err)
	}
	var project struct {
		ID string `json:"project_id"`
	}
	if err := json.Unmarshal(projectRaw, &project); err != nil || project.ID == "" {
		t.Fatalf("CURRENT_SETTINGS_SETUP_FAILURE: project.json: %v %s", err, projectRaw)
	}
	store, err := storage.Open(project.ID, after)
	if err != nil {
		t.Fatalf("CURRENT_SETTINGS_PRODUCT_FAILURE: the candidate's migrations on the populated copy: %v", err)
	}
	if _, statErr := os.Stat(after + ".pre-migration.bak"); statErr != nil {
		t.Errorf("CURRENT_SETTINGS_PRODUCT_FAILURE: the upgrade left no copy of the older file beside it: %v", statErr)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	was, now := currentSettingsRead(t, before, words), currentSettingsRead(t, after, words)
	if was.counts["messages"] < 4 || was.counts["agent_members"] < 3 {
		t.Fatalf("CURRENT_SETTINGS_SETUP_FAILURE: the populated store is too small: %v", was.counts)
	}
	// Positive preconditions (Rex, 20:29): the relationships the contract names exist at the base.
	for _, col := range []string{"reply_to_message_id", "reply_by_us", "regarding_message_id"} {
		if was.populated[col] == 0 {
			t.Fatalf("CURRENT_SETTINGS_SETUP_FAILURE: no message at the base has %s set; the store does not exercise that relationship (%v)", col, was.populated)
		}
	}
	for _, kind := range []string{"attach", "reaction"} {
		found := false
		for table, n := range was.counts {
			if strings.Contains(table, kind) && n > 0 {
				found = true
			}
		}
		if !found {
			t.Fatalf("CURRENT_SETTINGS_SETUP_FAILURE: no populated table named like %q references messages at the base (%v)", kind, was.counts)
		}
	}
	if !reflect.DeepEqual(was.counts, now.counts) {
		t.Errorf("CURRENT_SETTINGS_PRODUCT_FAILURE: row counts changed: %v then %v", was.counts, now.counts)
	}
	for _, w := range words {
		if len(was.fts[w]) == 0 || !reflect.DeepEqual(was.fts[w], now.fts[w]) {
			t.Errorf("CURRENT_SETTINGS_PRODUCT_FAILURE: full-text search %q: %v then %v", w, was.fts[w], now.fts[w])
		}
	}
	if now.fkCheck != 0 {
		t.Errorf("CURRENT_SETTINGS_PRODUCT_FAILURE: foreign_key_check returned %d rows", now.fkCheck)
	}
	// (a): agent_members keeps exactly these columns, in this order.
	wantAgent := []string{"member_id", "member_kind", "connector_namespace", "connector_subject_value", "profile", "byoc_enrolled_at_us", "byoc_enrollment_revision", "retired_at_us", "mail_paused", "control_mode"}
	if !reflect.DeepEqual(now.columns["agent_members"], wantAgent) {
		t.Errorf("CURRENT_SETTINGS_PRODUCT_FAILURE: agent_members columns %v, want %v", now.columns["agent_members"], wantAgent)
	}
	// (b): messages loses only sender_session_id; the order of the rest is kept.
	var wantMessages []string
	for _, col := range was.columns["messages"] {
		if col != "sender_session_id" {
			wantMessages = append(wantMessages, col)
		}
	}
	if !reflect.DeepEqual(now.columns["messages"], wantMessages) || len(wantMessages) != len(was.columns["messages"])-1 {
		t.Errorf("CURRENT_SETTINGS_PRODUCT_FAILURE: messages columns %v, want the base's %v without sender_session_id", now.columns["messages"], was.columns["messages"])
	}
	// Indexes and triggers equal the base text, except those that named a removed column.
	var names []string
	for name := range was.objects {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		stmt := was.objects[name]
		if strings.Contains(stmt, "current_session_id") || strings.Contains(stmt, "sender_session_id") || strings.Contains(stmt, "logical_sessions") {
			if _, still := now.objects[name]; still {
				t.Errorf("CURRENT_SETTINGS_PRODUCT_FAILURE: %s names a removed column and must be gone or rewritten without it", name)
			}
			continue
		}
		if now.objects[name] != stmt {
			t.Errorf("CURRENT_SETTINGS_PRODUCT_FAILURE: %s differs from the base text:\n base: %s\n now:  %s", name, stmt, now.objects[name])
		}
	}
	// (c): the session table and its index are gone.
	if now.hasTable["logical_sessions"] {
		t.Errorf("CURRENT_SETTINGS_PRODUCT_FAILURE: logical_sessions still exists after the migration")
	}
}
