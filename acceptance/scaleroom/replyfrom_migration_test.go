//go:build acceptance

package scaleroom

import (
	"crypto/sha256"
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// migration 0046 (with 0045 before it) on a fresh snapshot of
// the owner's live room, inside the bubblewrap sandbox like TestRoomScaleMigration
// (same SR_MIGRATION_* inputs, from a compiled test binary). Every receipt is
// backfilled as the contract's Interfaces say (owes_reply = 1 for each
// recipient other than the sender of a message with a reply deadline, 0
// otherwise), nothing else changes, the room starts at schema 46, and the
// Open deadlines are the same receipts as before.
func TestReplyFromMigration(t *testing.T) {
	pre := os.Getenv("SR_MIGRATION_PRE")
	if pre == "" {
		t.Skip("SR_MIGRATION_PRE not set: the live snapshot is required for the reply-target migration rehearsal")
	}
	f := newFixture(t)
	root := f.teamup()
	dbPath := filepath.Join(root, "data", "room.sqlite3")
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
	raw, _ := os.ReadFile(filepath.Join(root, "project.json"))
	projectID := ""
	if i := strings.Index(string(raw), `"project_id"`); i >= 0 {
		rest := string(raw)[i+len(`"project_id"`):]
		rest = rest[strings.Index(rest, `"`)+1:]
		projectID = rest[:strings.Index(rest, `"`)]
	}
	db := f.openDB("rwc")
	if _, err := db.Exec(`UPDATE plugin_enablements SET enabled=0, disabled_at_us=?`, time.Now().UnixMicro()); err != nil {
		t.Fatal(err)
	}
	one := func(q string) int64 {
		var c int64
		if err := db.QueryRow(q).Scan(&c); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return c
	}
	applied := one(`SELECT count(*) FROM schema_migrations`)
	receipts := one(`SELECT count(*) FROM message_receipts`)
	msgs := one(`SELECT count(*) FROM messages`)
	// What the room treated as owing before: every receipt of a message with a
	// reply deadline whose recipient isn't its sender.
	owing := one(`SELECT count(*) FROM message_receipts r JOIN messages m ON m.message_id=r.message_id WHERE m.reply_by_us IS NOT NULL AND m.sender_member_id<>r.member_id`)
	deadlines := one(`SELECT count(*) FROM messages WHERE reply_by_us IS NOT NULL`)
	openBefore := idSet(t, db, `SELECT group_concat(message_id||':'||member_id||':'||open_reply_by_us, ',') FROM (SELECT message_id, member_id, open_reply_by_us FROM message_receipts WHERE open_reply_by_us IS NOT NULL ORDER BY message_id, member_id)`)
	t.Logf("snapshot: %d migrations applied, %d messages, %d receipts; %d messages with a deadline, %d owing receipts, open deadlines hash %s", applied, msgs, receipts, deadlines, owing, openBefore.short)
	db.Close()
	started := time.Now()
	out, err := exec.Command(os.Getenv("SR_MIGRATION_MIGRATE"), projectID, dbPath).CombinedOutput()
	t.Logf("MIGRATION %s: %s", time.Since(started).Round(time.Millisecond), strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatalf("hand migration: %v\n%s", err, out)
	}
	db = f.openDB("ro")
	one = func(q string) int64 {
		var c int64
		if err := db.QueryRow(q).Scan(&c); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return c
	}
	if after := one(`SELECT count(*) FROM schema_migrations`); after != applied+2 {
		t.Errorf("schema_migrations holds %d rows after, %d before; want two more (0045, 0046)", after, applied)
	}
	if n := one(`SELECT count(*) FROM schema_migrations WHERE migration_name LIKE '0046%'`); n != 1 {
		t.Errorf("%d rows for migration 0046", n)
	}
	if got := one(`SELECT count(*) FROM message_receipts WHERE owes_reply=1`); got != owing {
		t.Errorf("%d receipts owe a reply after, the old rule says %d", got, owing)
	}
	if got := one(`SELECT count(*) FROM message_receipts r JOIN messages m ON m.message_id=r.message_id WHERE r.owes_reply<>(CASE WHEN m.reply_by_us IS NOT NULL AND m.sender_member_id<>r.member_id THEN 1 ELSE 0 END)`); got != 0 {
		t.Errorf("%d receipts whose owes_reply differs from the old rule", got)
	}
	if got := one(`SELECT count(*) FROM message_receipts WHERE owes_reply=0 AND open_reply_by_us IS NOT NULL`); got != 0 {
		t.Errorf("%d open deadlines on receipts that don't owe a reply", got)
	}
	openAfter := idSet(t, db, `SELECT group_concat(message_id||':'||member_id||':'||open_reply_by_us, ',') FROM (SELECT message_id, member_id, open_reply_by_us FROM message_receipts WHERE open_reply_by_us IS NOT NULL ORDER BY message_id, member_id)`)
	if openAfter.hash != openBefore.hash || openAfter.n != openBefore.n {
		t.Errorf("open deadlines changed across the migration: %d before, %d after", openBefore.n, openAfter.n)
	}
	if one(`SELECT count(*) FROM messages`) != msgs || one(`SELECT count(*) FROM message_receipts`) != receipts {
		t.Errorf("row counts changed across the migration")
	}
	var integrity string
	_ = db.QueryRow(`PRAGMA integrity_check`).Scan(&integrity)
	if integrity != "ok" {
		t.Errorf("integrity_check: %s", integrity)
	}
	if rows, err := db.Query(`PRAGMA foreign_key_check`); err != nil {
		t.Errorf("foreign_key_check: %v", err)
	} else {
		n := 0
		for rows.Next() {
			n++
		}
		rows.Close()
		if n != 0 {
			t.Errorf("foreign_key_check reports %d rows", n)
		}
	}
	t.Logf("%d open deadlines unchanged; %d of %d receipts owe a reply", openAfter.n, owing, receipts)
	db.Close()
	f.up()
	if r := f.do("GET", "/v1/members", f.sender(), nil); r.Status != 200 {
		t.Errorf("the migrated room answers GET /v1/members with %d", r.Status)
	}
}

type rfSet struct {
	n           int64
	hash, short string
}

// idSet reads one group_concat of comma-separated entries and returns its
// count and digest, so two reads of the same set compare equal.
func idSet(t *testing.T, db *sql.DB, q string) rfSet {
	t.Helper()
	var joined sql.NullString
	if err := db.QueryRow(q).Scan(&joined); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	var n int64
	if joined.String != "" {
		n = int64(strings.Count(joined.String, ",") + 1)
	}
	h := fmt.Sprintf("%x", sha256.Sum256([]byte(joined.String)))
	return rfSet{n: n, hash: h, short: h[:12]}
}
