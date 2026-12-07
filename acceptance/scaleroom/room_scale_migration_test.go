//go:build acceptance

package scaleroom

// the migration rehearsal on a copy of the owner's live room, then start
// and use it. A live-data run: it runs only inside the bubblewrap sandbox of
// the card's run folder (acceptance/sandbox/ns.sh), from a compiled test binary.
// It is skipped unless SR_MIGRATION_PRE names the VACUUM INTO snapshot.
//
//	SR_MIGRATION_PRE      snapshot of the live room database
//	SR_MIGRATION_PROJECT  the live project.json
//	SR_MIGRATION_CONFIG   a copy of the live .teamup/config folder
//	SR_MIGRATION_ATT      a copy of the live .teamup/data/attachments folder
//	SR_MIGRATION_MIGRATE  the hand-migration tool (applies the compiled-in migrations to a copy)

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

func (f *fixture) queryStrings(db *sql.DB, q string, args ...any) []string {
	f.t.Helper()
	rows, err := db.Query(q, args...)
	if err != nil {
		f.t.Fatalf("%s: %v", q, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		cols, _ := rows.Columns()
		vals := make([]any, len(cols))
		ptr := make([]any, len(cols))
		for i := range vals {
			ptr[i] = &vals[i]
		}
		_ = rows.Scan(ptr...)
		parts := make([]string, len(cols))
		for i, v := range vals {
			parts[i] = fmt.Sprint(v)
		}
		out = append(out, strings.Join(parts, "|"))
	}
	sort.Strings(out)
	return out
}

func tableCounts(t *testing.T, db *sql.DB) map[string]int64 {
	t.Helper()
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' AND name NOT LIKE '%_fts%'`)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for rows.Next() {
		var n string
		_ = rows.Scan(&n)
		names = append(names, n)
	}
	rows.Close()
	out := map[string]int64{}
	for _, n := range names {
		var c int64
		if err := db.QueryRow(`SELECT count(*) FROM "` + n + `"`).Scan(&c); err != nil {
			t.Fatalf("count %s: %v", n, err)
		}
		out[n] = c
	}
	return out
}

func TestMigrationRehearsal(t *testing.T) {
	pre := os.Getenv("SR_MIGRATION_PRE")
	if pre == "" {
		t.Skip("SR_MIGRATION_PRE not set: the queued rehearsal needs its live-data input")
	}
	f := newFixture(t)
	root := filepath.Join(f.teamup())
	dbPath := filepath.Join(root, "data", "room.sqlite3")
	// the live project: its ID, config, snapshot and attachments
	copyFile(t, os.Getenv("SR_MIGRATION_PROJECT"), filepath.Join(root, "project.json"))
	for _, p := range []string{dbPath, dbPath + "-wal", dbPath + "-shm"} {
		_ = os.Remove(p)
	}
	copyFile(t, pre, dbPath)
	if out, err := exec.Command("cp", "-rf", os.Getenv("SR_MIGRATION_CONFIG")+"/.", filepath.Join(root, "config")).CombinedOutput(); err != nil {
		t.Fatalf("copy config: %v %s", err, out)
	}
	_ = os.RemoveAll(filepath.Join(root, "data", "attachments"))
	if out, err := exec.Command("cp", "-r", os.Getenv("SR_MIGRATION_ATT"), filepath.Join(root, "data", "attachments")).CombinedOutput(); err != nil {
		t.Fatalf("copy attachments: %v %s", err, out)
	}
	var projectDoc struct {
		ProjectID string `json:"project_id"`
	}
	raw, _ := os.ReadFile(filepath.Join(root, "project.json"))
	_ = json.Unmarshal(raw, &projectDoc)

	// the live room is already on the previous schema; plugins stay off in the copy
	db := f.openDB("rwc")
	if _, err := db.Exec(`UPDATE plugin_enablements SET enabled=0, disabled_at_us=?`, time.Now().UnixMicro()); err != nil {
		t.Fatal(err)
	}
	db.Close()

	// facts before
	db = f.openDB("ro")
	before := tableCounts(t, db)
	oldOpen := f.queryStrings(db, `SELECT e.message_id, e.member_id, m.reply_by_us FROM messages m INDEXED BY messages_by_reply_due JOIN message_receipts e ON e.message_id=m.message_id JOIN members recipient ON recipient.member_id=e.member_id AND recipient.kind='agent' WHERE m.reply_by_us IS NOT NULL AND e.reply_state IS NULL AND e.member_id<>m.sender_member_id AND NOT EXISTS(SELECT 1 FROM question_batches q WHERE q.message_id=m.message_id AND q.state='withdrawn')`)
	attBefore := f.queryStrings(db, `SELECT a.attachment_id, m.accepted_sequence FROM message_attachments a JOIN messages m ON m.message_id=a.message_id`)
	membersBefore := f.queryStrings(db, `SELECT member_id, kind, display_name FROM members WHERE status='active' AND kind IN ('agent','human')`)
	oldestMsg := f.queryStrings(db, `SELECT message_id FROM messages ORDER BY accepted_sequence LIMIT 1`)
	var word string
	_ = db.QueryRow(`SELECT content_text FROM messages WHERE length(content_text) > 40 ORDER BY accepted_sequence DESC LIMIT 1 OFFSET 50`).Scan(&word)
	var applied int
	_ = db.QueryRow(`SELECT count(*) FROM schema_migrations`).Scan(&applied)
	var evBefore, floorBefore int64
	_ = db.QueryRow(`SELECT count(*) FROM durable_events`).Scan(&evBefore)
	_ = db.QueryRow(`SELECT floor FROM project_sequence`).Scan(&floorBefore)
	db.Close()
	t.Logf("snapshot: %d migrations applied, %d events, %d messages, %d members, %d open deadlines by the old query, %d attachments", applied, evBefore, before["messages"], len(membersBefore), len(oldOpen), len(attBefore))

	// the hand migration
	started := time.Now()
	out, err := exec.Command(os.Getenv("SR_MIGRATION_MIGRATE"), projectDoc.ProjectID, dbPath).CombinedOutput()
	migrateDur := time.Since(started)
	if err != nil {
		t.Fatalf("hand migration: %v\n%s", err, out)
	}
	t.Logf("MIGRATION %s (tool says: %s)", migrateDur, strings.TrimSpace(string(out)))

	// invariants after
	db = f.openDB("ro")
	after := tableCounts(t, db)
	for table, n := range before {
		if table == "schema_migrations" {
			continue
		}
		if got, ok := after[table]; !ok {
			t.Errorf("table %s (%d rows) is gone after the migration", table, n)
		} else if got != n {
			t.Errorf("table %s: %d rows before, %d after", table, n, got)
		}
	}
	var fkRefs int
	_ = db.QueryRow(`SELECT count(*) FROM sqlite_master m, pragma_foreign_key_list(m.name) f WHERE m.type='table' AND f."table"='durable_events'`).Scan(&fkRefs)
	if fkRefs != 0 {
		t.Errorf("%d foreign keys to durable_events remain", fkRefs)
	}
	if bad := f.queryStrings(db, `SELECT * FROM pragma_foreign_key_check`); len(bad) != 0 {
		t.Errorf("foreign_key_check is not empty: %d rows, first %s", len(bad), bad[0])
	}
	var integrity string
	_ = db.QueryRow(`PRAGMA integrity_check`).Scan(&integrity)
	if integrity != "ok" {
		t.Errorf("integrity_check: %s", integrity)
	}
	newOpen := f.queryStrings(db, `SELECT e.message_id, e.member_id, e.open_reply_by_us FROM message_receipts e WHERE e.open_reply_by_us IS NOT NULL`)
	if strings.Join(newOpen, "\n") != strings.Join(oldOpen, "\n") {
		t.Errorf("open_reply_by_us is set on %d receipts; the old open-deadline query returned %d (sets differ)", len(newOpen), len(oldOpen))
	}
	if attAfter := f.queryStrings(db, `SELECT attachment_id, accepted_sequence FROM message_attachments`); strings.Join(attAfter, "\n") != strings.Join(attBefore, "\n") {
		t.Errorf("an attachment's accepted_sequence differs from its message's (%d vs %d rows)", len(attAfter), len(attBefore))
	}
	var nonEmpty int
	_ = db.QueryRow(`SELECT count(*) FROM durable_events WHERE payload_json <> '{}'`).Scan(&nonEmpty)
	if nonEmpty != 0 {
		t.Errorf("%d events keep a payload", nonEmpty)
	}
	db.Close()

	// start the room and use it as the owner does
	startedUp := time.Now()
	f.up()
	t.Logf("START %s", time.Since(startedUp))
	op := f.operator()
	person := f.sender()
	members := f.members(op)
	have := map[string]bool{}
	for _, m := range members {
		have[m.ID] = true
	}
	missing := 0
	for _, line := range membersBefore {
		if !have[strings.SplitN(line, "|", 2)[0]] {
			missing++
		}
	}
	if missing != 0 {
		t.Errorf("%d of %d existing members are not in the room's member list", missing, len(membersBefore))
	}
	var agent string
	for _, m := range members {
		if m.Kind == "agent" {
			agent = m.ID
			break
		}
	}
	// a reconnecting page: a recent cursor replays, a long-ago cursor starts from a reset snapshot
	w := f.dbQuerySeq()
	recent := f.openLedger(op, w-100)
	old := f.openLedger(op, 1)
	f.waitFor(30*time.Second, func() bool { return recent.count("durable.event") >= 50 && old.count("live.snapshot") >= 1 }, "the recent stream replays and the old one resets")
	if strings.Contains(recent.text(), `"cursor_reset":true`) {
		t.Errorf("a cursor 100 events behind was reset")
	}
	if !strings.Contains(old.text(), `"cursor_reset":true`) {
		t.Errorf("a cursor 14k events behind was not reset (bound 5,000)")
	}
	recent.stop()
	old.stop()
	// a send with a deadline to an existing agent
	chn := f.channelID(op)
	due := time.Now().Add(3 * time.Second).UTC().Format(time.RFC3339Nano)
	r := f.do(http.MethodPost, "/v1/messages", person, map[string]any{"channel_id": chn, "recipient_member_ids": []string{agent},
		"content": map[string]any{"format": "text/plain", "text": "Migrated deadline probe"}, "reply_by": due})
	var sent struct {
		Message struct {
			ID string `json:"id"`
		} `json:"message"`
	}
	r.decode(t, &sent)
	if r.Status != http.StatusCreated {
		t.Fatalf("send with a deadline: %d %s", r.Status, r.Body)
	}
	if n := f.dbQueryInt(`SELECT count(*) FROM message_receipts WHERE message_id=? AND open_reply_by_us IS NOT NULL`, sent.Message.ID); n != 1 {
		t.Errorf("the new request's receipt has no open deadline (%d)", n)
	}
	f.waitFor(time.Minute, func() bool {
		return f.dbQueryInt(`SELECT count(*) FROM messages WHERE (content_text LIKE 'Reply owed to %' OR content_text LIKE 'No reply from %') AND content_text LIKE '%Migrated deadline probe'`) >= 1
	}, "the reminder (or the sender's notice) for the request due in 3 s")
	time.Sleep(6 * time.Second)
	if n := f.dbQueryInt(`SELECT count(*) FROM messages WHERE (content_text LIKE 'Reply owed to %' OR content_text LIKE 'No reply from %') AND content_text LIKE '%Migrated deadline probe'`); n != 1 {
		t.Errorf("the deadline produced %d reminders, want 1", n)
	}
	// history and search
	hist := f.do(http.MethodGet, "/v1/messages?limit=50", op, nil)
	if hist.Status != http.StatusOK || strings.Count(hist.text(), `"id":"msg_`) < 50 {
		t.Errorf("history: %d, %d messages", hist.Status, strings.Count(hist.text(), `"id":"msg_`))
	}
	if len(oldestMsg) == 1 {
		if g := f.do(http.MethodGet, "/v1/messages/"+oldestMsg[0], op, nil); g.Status != http.StatusOK {
			t.Errorf("the room's oldest message: %d", g.Status)
		}
	}
	if fields := strings.Fields(word); len(fields) > 6 {
		q := fields[len(fields)/2]
		s := f.do(http.MethodGet, "/v1/messages?limit=20&q="+q, op, nil)
		if s.Status != http.StatusOK || !strings.Contains(s.text(), `"id":"msg_`) {
			t.Errorf("search for %q: %d %.120s", q, s.Status, s.text())
		}
	}
	by := f.do(http.MethodGet, "/v1/messages?limit=20&recipient_member_id="+agent, op, nil)
	if by.Status != http.StatusOK || !strings.Contains(by.text(), `"id":"msg_`) {
		t.Errorf("history by recipient: %d", by.Status)
	}
	// the first pruning pass: no event older than 7 days + 1 hour remains, except
	// each service's newest service.runtime.updated
	cutoff := time.Now().Add(-(7*24 + 1) * time.Hour).UnixMicro()
	oldEvents := func() int64 {
		return f.dbQueryInt(`SELECT count(*) FROM durable_events e WHERE e.committed_at_us < ? AND NOT (e.event_type='service.runtime.updated' AND e.sequence = (SELECT max(sequence) FROM durable_events x WHERE x.event_type='service.runtime.updated' AND x.affected_entity_id = e.affected_entity_id))`, cutoff)
	}
	oldBefore := int64(0)
	{
		pdb, perr := sql.Open("sqlite", "file:"+pre+"?mode=ro")
		if perr == nil {
			_ = pdb.QueryRow(`SELECT count(*) FROM durable_events e WHERE e.committed_at_us < ? AND NOT (e.event_type='service.runtime.updated' AND e.sequence = (SELECT max(sequence) FROM durable_events x WHERE x.event_type='service.runtime.updated' AND x.affected_entity_id = e.affected_entity_id))`, cutoff).Scan(&oldBefore)
			pdb.Close()
		}
	}
	passStarted := time.Now()
	f.waitFor(2*time.Minute, func() bool { return oldEvents() == 0 }, "the first pruning pass leaves no event older than 7 days + 1 hour")
	t.Logf("first pass: %d old events in the snapshot, %d now (pass took about %s)", oldBefore, oldEvents(), time.Since(passStarted).Round(time.Second))
	t.Logf("events: %d before, %d now; floor %d (started at %d)", evBefore, f.dbQueryInt(`SELECT count(*) FROM durable_events`), f.floor(), floorBefore)
	if g := f.do(http.MethodGet, "/v1/messages/"+sent.Message.ID, op, nil); g.Status != http.StatusOK {
		t.Errorf("the new request after the first pass: %d", g.Status)
	}
	t.Logf("Migration summary: migration %s, schema %d migrations before", migrateDur, applied)
}
