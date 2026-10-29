package storage

import (
	"database/sql"
	"testing"
)

const workerCommandA = "cmd_00000000000000000000000000"

// These checks exercise the stored interface, including constraints that an
// application-only validation check cannot protect after a restart.
func TestWorkerCoreMigrationStoredInterface(t *testing.T) {
	s := openTestStore(t, testProjectA, privateDBPath(t))
	db := s.DB()
	insertAgentMember(t, db, testMemberA, "worker")
	for _, table := range []string{"worker_reports", "worker_commands", "host_reports"} {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM sqlite_schema WHERE type='table' AND name=?`, table).Scan(&n); err != nil || n != 1 {
			t.Fatalf("missing %s: count=%d error=%v", table, n, err)
		}
	}
	assertSingleInt(t, db, `SELECT count(*) FROM agent_members WHERE control_mode='byoc' AND mail_paused=0`, 1)
	mustExec(t, db, `UPDATE agent_members SET control_mode='managed',mail_paused=1 WHERE member_id=?`, testMemberA)
	if _, err := db.Exec(`UPDATE agent_members SET control_mode='other' WHERE member_id=?`, testMemberA); err == nil {
		t.Fatal("invalid control mode accepted")
	}
	mustExec(t, db, `INSERT INTO worker_reports(member_id,adapter,host_id,state,detail_json,reported_at_us) VALUES(?,'claude-stream-json','svc_00000000000000000000000000','starting','{}',1)`, testMemberA)
	for _, query := range []string{
		`UPDATE worker_reports SET state='running'`,
		`UPDATE worker_reports SET sub_state='busy'`,
		`UPDATE worker_reports SET detail_json='[]'`,
		`UPDATE worker_reports SET state='invented'`,
		`UPDATE worker_reports SET adapter=NULL`,
		`UPDATE worker_reports SET adapter='invented'`,
	} {
		if _, err := db.Exec(query); err == nil {
			t.Fatalf("invalid report accepted: %s", query)
		}
	}
	mustExec(t, db, `UPDATE worker_reports SET state='running',sub_state='busy'`)
	mustExec(t, db, `INSERT INTO host_reports(host_id,default_folder,adapters_json,reported_at_us) VALUES('svc_00000000000000000000000000','/fixture','[]',1)`)
	if _, err := db.Exec(`UPDATE host_reports SET adapters_json='{}'`); err == nil {
		t.Fatal("non-array capabilities accepted")
	}
	for _, query := range []string{`UPDATE host_reports SET default_folder=''`, `UPDATE host_reports SET default_folder=NULL`, `UPDATE host_reports SET default_folder=printf('%4097s','x')`} {
		if _, err := db.Exec(query); err == nil {
			t.Fatalf("invalid host folder accepted: %s", query)
		}
	}
}

func insertWorkerCommandForMigration(t *testing.T, db *sql.DB, id, senderKind string, sender any, key string) error {
	t.Helper()
	_, err := db.Exec(`INSERT INTO worker_commands(command_id,member_id,kind,args_json,sender_kind,sender_member_id,idempotency_key,state,created_at_us,updated_at_us) VALUES(?,?,'start','{}',?,?,?,'pending',1,1)`, id, testMemberA, senderKind, sender, key)
	return err
}

func TestWorkerCoreCommandReplayAndSessionColumns(t *testing.T) {
	s := openTestStore(t, testProjectA, privateDBPath(t))
	db := s.DB()
	insertAgentMember(t, db, testMemberA, "worker")
	if err := insertWorkerCommandForMigration(t, db, workerCommandA, "operator", nil, "key"); err != nil {
		t.Fatal(err)
	}
	if err := insertWorkerCommandForMigration(t, db, "cmd_10000000000000000000000000", "operator", nil, "key"); err == nil {
		t.Fatal("nullable operator replay key is not unique")
	}
	if err := insertWorkerCommandForMigration(t, db, "cmd_20000000000000000000000000", "member", testMemberA, "key"); err != nil {
		t.Fatal(err)
	}
	if err := insertWorkerCommandForMigration(t, db, "cmd_30000000000000000000000000", "member", testMemberA, "key"); err == nil {
		t.Fatal("member replay key is not unique")
	}
	if err := insertWorkerCommandForMigration(t, db, "cmd_40000000000000000000000000", "member", nil, "other"); err == nil {
		t.Fatal("member sender without identity accepted")
	}
	mustExec(t, db, `UPDATE worker_commands SET admitted_session_id='A',dispatched_session_id='B' WHERE command_id=?`, workerCommandA)
	for _, query := range []string{
		`UPDATE worker_commands SET state='done'`,
		`UPDATE worker_commands SET result_text='done'`,
		`UPDATE worker_commands SET rebind_from_value='conversation'`,
		`UPDATE worker_commands SET kind='start',rebind_from_namespace='app',rebind_from_value='conversation'`,
	} {
		if _, err := db.Exec(query); err == nil {
			t.Fatalf("invalid command accepted: %s", query)
		}
	}
	mustExec(t, db, `UPDATE worker_commands SET state='done',result_text=''`)
}

func TestWorkerCoreMigrationDismissalReferenceAndReopen(t *testing.T) {
	path := privateDBPath(t)
	old, err := OpenWithOptions(testProjectA, path, Options{Migrations: migrationPrefixFS(t, 36)})
	if err != nil {
		t.Fatal(err)
	}
	insertAgentMember(t, old.DB(), testMemberA, "worker")
	mustExec(t, old.DB(), `UPDATE agent_members SET mail_paused=1 WHERE member_id=?`, testMemberA)
	mustExec(t, old.DB(), `INSERT INTO member_dismissals(dismissal_id,member_id,kind,actor_scope,revision_confirmed,delete_native_session,epoch_before,epoch_after,created_at_us,delivery_disposition,notice_disposition) VALUES('dsm_00000000000000000000000000',?,'dismiss','operator',1,0,1,2,1,'entries_closed','created')`, testMemberA)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	current := openMigrationTestStore(t, testProjectA, path)
	db := current.DB()
	assertSingleInt(t, db, `SELECT mail_paused FROM agent_members`, 1)
	assertSingleInt(t, db, `SELECT count(*) FROM member_dismissals WHERE kind='dismiss' AND revision_confirmed=1 AND command_id IS NULL`, 1)
	if _, err := db.Exec(`UPDATE member_dismissals SET command_id=?`, workerCommandA); err == nil {
		t.Fatal("dismissal accepted a command that was not inserted first")
	}
	if err := insertWorkerCommandForMigration(t, db, workerCommandA, "operator", nil, "remove"); err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, `UPDATE member_dismissals SET kind='system',actor_scope='system',revision_confirmed=NULL,command_id=?`, workerCommandA)
	for _, query := range []string{
		`UPDATE member_dismissals SET revision_confirmed=1`,
		`UPDATE member_dismissals SET actor_scope='operator'`,
		`UPDATE member_dismissals SET delete_native_session=1`,
	} {
		if _, err := db.Exec(query); err == nil {
			t.Fatalf("invalid system dismissal accepted: %s", query)
		}
	}
	if err := current.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := openMigrationTestStore(t, testProjectA, path)
	assertSingleInt(t, reopened.DB(), `SELECT count(*) FROM member_dismissals WHERE command_id='`+workerCommandA+`'`, 1)
}
