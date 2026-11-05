package storage

import (
	"database/sql"
	"testing"
)

func TestWorkerLimitedMigrationPreservesReports(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`CREATE TABLE members(member_id TEXT PRIMARY KEY);
 CREATE TABLE worker_reports(member_id TEXT PRIMARY KEY REFERENCES members(member_id),adapter TEXT NOT NULL,host_id TEXT NOT NULL,state TEXT NOT NULL,sub_state TEXT,reason TEXT,detail_json TEXT NOT NULL,reported_at_us INTEGER NOT NULL);
 INSERT INTO members VALUES('member');
 INSERT INTO worker_reports VALUES('member','claude-stream-json','svc_0123456789abcdefghjkmnpqrst','running','idle',NULL,'{"context":{"used_tokens":12},"limits":[],"resumes_at":null}',10);`)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := embeddedMigrations.ReadFile("migrations/0048_worker_limited.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(string(raw)); err != nil {
		t.Fatal(err)
	}
	var state, detail string
	var at int64
	if err = db.QueryRow(`SELECT state,detail_json,reported_at_us FROM worker_reports WHERE member_id='member'`).Scan(&state, &detail, &at); err != nil {
		t.Fatal(err)
	}
	if state != "running" || detail != `{"context":{"used_tokens":12},"limits":[],"resumes_at":null}` || at != 10 {
		t.Fatalf("lost report %s %s %d", state, detail, at)
	}
	if _, err = db.Exec(`UPDATE worker_reports SET state='limited',sub_state=NULL,reason='Claude Code reached its usage limit.',detail_json='{"limits":[],"resumes_at":"2026-11-05T23:00:00Z"}'`); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`UPDATE worker_reports SET sub_state='idle'`); err == nil {
		t.Fatal("limited report allowed a sub-state")
	}
}
