package storage

import (
	"database/sql"
	"testing"
)

// AT-345: migration 0052 lets a worker report name antigravity-acp and keeps
// every existing row.
func TestWorkerAntigravityMigrationAdmitsTheAppAndKeepsReports(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	prior, err := embeddedMigrations.ReadFile("migrations/0048_worker_limited.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`CREATE TABLE members(member_id TEXT PRIMARY KEY);
 CREATE TABLE worker_reports(member_id TEXT PRIMARY KEY REFERENCES members(member_id),adapter TEXT NOT NULL,host_id TEXT NOT NULL,state TEXT NOT NULL,sub_state TEXT,reason TEXT,detail_json TEXT NOT NULL,reported_at_us INTEGER NOT NULL);
 INSERT INTO members VALUES('member'),('other')`); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(string(prior)); err != nil {
		t.Fatal(err)
	}
	const host = "svc_0123456789abcdefghjkmnpqrs"
	if _, err = db.Exec(`INSERT INTO worker_reports VALUES('member','copilot-acp','` + host + `','limited',NULL,'Copilot reached its usage limit.','{"limits":[],"resumes_at":"2026-11-05T23:00:00Z"}',10)`); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO worker_reports VALUES('other','antigravity-acp','` + host + `','stopped',NULL,NULL,'{}',11)`); err == nil {
		t.Fatal("antigravity-acp admitted before the migration")
	}
	raw, err := embeddedMigrations.ReadFile("migrations/0052_worker_antigravity.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(string(raw)); err != nil {
		t.Fatal(err)
	}
	var adapter, state, detail string
	var at int64
	if err = db.QueryRow(`SELECT adapter,state,detail_json,reported_at_us FROM worker_reports WHERE member_id='member'`).Scan(&adapter, &state, &detail, &at); err != nil {
		t.Fatal(err)
	}
	if adapter != "copilot-acp" || state != "limited" || detail != `{"limits":[],"resumes_at":"2026-11-05T23:00:00Z"}` || at != 10 {
		t.Fatalf("lost report %s %s %s %d", adapter, state, detail, at)
	}
	if _, err = db.Exec(`INSERT INTO worker_reports VALUES('other','antigravity-acp','` + host + `','running','idle',NULL,'{}',11)`); err != nil {
		t.Fatalf("antigravity-acp refused after the migration: %v", err)
	}
	if _, err = db.Exec(`UPDATE worker_reports SET adapter='not-an-app' WHERE member_id='other'`); err == nil {
		t.Fatal("unknown adapter admitted")
	}
	if _, err = db.Exec(`UPDATE worker_reports SET state='limited' WHERE member_id='other'`); err == nil {
		t.Fatal("other checks lost: limited with a sub-state")
	}
}
