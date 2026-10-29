package storage

import "testing"

func TestControlCleanupMigrationConvertsHistoricalSummariesAndDropsOldConflicts(t *testing.T) {
	path := privateDBPath(t)
	old, err := OpenWithOptions(testProjectA, path, Options{Migrations: migrationPrefixFS(t, 27)})
	if err != nil {
		t.Fatal(err)
	}
	db := old.DB()
	cases := []struct{ suffix, summary string }{
		{"a", `{"controller_process":"proved","native_session":{"state":"retained","subject_namespace":"codex","subject_value":"native-a"},"deletion":"not_requested","creators":{"state":"resolved","count":1}}`},
		{"b", `{"controller_process":"proved","native_session":{"state":"no_effect","subject_namespace":null,"subject_value":null},"deletion":"unsupported","creators":{"state":"resolved","count":0}}`},
		{"c", `{"controller_process":"proved","native_session":{"state":"retained","subject_namespace":"codex","subject_value":"native-c"},"deletion":"unsupported","creators":{"state":"resolved","count":0}}`},
		{"d", ""},
	}
	for i, c := range cases {
		member := "mem_000000000000000000000000" + c.suffix + "0"
		binding := "binding-" + c.suffix
		control := "ctl_0000000000000000000000000" + c.suffix
		dismissal := "dsm_0000000000000000000000000" + c.suffix
		mustExec(t, db, `INSERT INTO members(member_id, kind, display_name, status, created_at_us, updated_at_us) VALUES(?, 'agent', ?, 'active', 1, 1)`, member, "member-"+c.suffix)
		mustExec(t, db, `INSERT INTO agent_members(member_id, connector_namespace, connector_subject_value) VALUES(?, 'fixture', ?)`, member, "subject-"+c.suffix)
		mustExec(t, db, `INSERT INTO worker_bindings(binding_id, service_id, origin) VALUES(?, 'service-a', 'legacy')`, binding)
		mustExec(t, db, `INSERT INTO member_dismissals(dismissal_id, member_id, kind, actor_scope, revision_confirmed, delete_native_session, epoch_before, epoch_after, created_at_us, delivery_disposition, notice_disposition)
VALUES(?, ?, 'dismiss', 'operator', 1, 0, 1, 2, 4, 'p1_cancel_or_unknown', 'pending')`, dismissal, member)
		mustExec(t, db, `INSERT INTO control_outbox(control_id, target_kind, binding_id, member_id, member_epoch_captured, kind, options_json, dismissal_id, created_at_us)
VALUES(?, 'binding', ?, ?, 1, 'remove', '{}', ?, ?)`, control, binding, member, dismissal, 10+i)
		if c.summary != "" {
			mustExec(t, db, `UPDATE control_outbox SET consumed_at_us=20, result_json=? WHERE control_id=?`, c.summary, control)
		}
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded := openTestStoreWithMigrations(t, path, migrationPrefixFS(t, 37))
	db = upgraded.DB()
	ctl := func(suffix string) string { return "ctl_0000000000000000000000000" + suffix }
	assertSingleText(t, db, `SELECT result_json FROM control_outbox WHERE control_id='`+ctl("a")+`'`,
		`{"revision":1,"kind":"dismissal","outcome":"cleaned","links":[{"resource":"native_session","resource_id":"binding-a","action":"retain","disposition":"satisfied","item_state":"retained","subject":{"namespace":"codex","value":"native-a"}}]}`)
	assertSingleText(t, db, `SELECT result_json FROM control_outbox WHERE control_id='`+ctl("b")+`'`,
		`{"revision":1,"kind":"dismissal","outcome":"partial","links":[{"resource":"native_session","resource_id":"binding-b","action":"delete","disposition":"not_performed","item_state":"unsupported","reason":"native session deletion is unsupported"}]}`)
	assertSingleText(t, db, `SELECT result_json FROM control_outbox WHERE control_id='`+ctl("c")+`'`,
		`{"revision":1,"kind":"dismissal","outcome":"partial","links":[{"resource":"native_session","resource_id":"binding-c","action":"retain","disposition":"satisfied","item_state":"retained","subject":{"namespace":"codex","value":"native-c"}},{"resource":"native_session","resource_id":"binding-c","action":"delete","disposition":"not_performed","item_state":"unsupported","reason":"native session deletion is unsupported"}]}`)
	assertSingleInt(t, db, `SELECT count(*) FROM control_outbox WHERE control_id='`+ctl("d")+`' AND result_json IS NULL`, 1)
	// Each converted result is also the revision's recorded result.
	assertSingleInt(t, db, `SELECT count(*) FROM service_control_results r JOIN control_outbox c ON c.control_id=r.control_id
WHERE r.revision=1 AND r.service_id='service-a' AND r.kind='dismissal' AND r.result_json=c.result_json AND r.outcome=json_extract(c.result_json,'$.outcome')`, 3)
	assertSingleInt(t, db, `SELECT count(*) FROM service_control_results`, 3)
	assertSingleInt(t, db, `SELECT count(*) FROM sqlite_master WHERE name LIKE 'control_result_conflicts%'`, 0)
	expectConstraint(t, db, `UPDATE control_outbox SET result_json='{}' WHERE control_id='`+ctl("a")+`'`)
	assertSingleInt(t, db, "SELECT count(*) FROM pragma_foreign_key_check", 0)
	assertSingleText(t, db, "PRAGMA integrity_check", "ok")
	fresh := openTestStoreWithMigrations(t, privateDBPath(t), migrationPrefixFS(t, 37))
	if want, got := schemaText(t, fresh.DB()), schemaText(t, db); want != got {
		t.Fatalf("schema differs:\n%s\n%s", want, got)
	}
}

func TestCancelRecordObligationIsUnique(t *testing.T) {
	db := openTestStoreWithMigrations(t, privateDBPath(t), migrationPrefixFS(t, 37)).DB()
	insertFinalityService(t, db)
	first, second := insertFinalityCommand(t, db, 1, "succeeded"), insertFinalityCommand(t, db, 2, "succeeded")
	target := insertFinalityCommand(t, db, 3, "succeeded")
	record := func(cancel string) error {
		_, err := db.Exec(`INSERT INTO service_command_cancel_records(cancel_command_id,target_command_id,service_id,request_digest_sha256,decision,target_effect_epoch,
obligation_id,obligation_revision,hold_id,target_final,result_json,created_at_us) VALUES(?,?,?,zeroblob(32),'admitted',1,'ctl_same',1,'hold','succeeded','{}',1)`, cancel, target, finalityService)
		return err
	}
	if err := record(first); err != nil {
		t.Fatal(err)
	}
	if err := record(second); err == nil {
		t.Fatal("two cancel records share one obligation")
	}
}
