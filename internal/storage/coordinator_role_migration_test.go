package storage

import "testing"

// AT-71 K1: the rebuild that admits the coordinator requester role keeps every
// command, its effect epoch and cutoff, the sequence high-water mark and the
// rows that reference commands; the room-action session columns start null.
func TestCoordinatorRoleMigrationPreservesCommandsAndAddsSessionColumns(t *testing.T) {
	path := privateDBPath(t)
	old, err := OpenWithOptions(testProjectA, path, Options{Migrations: migrationPrefixFS(t, 28)})
	if err != nil {
		t.Fatal(err)
	}
	db := old.DB()
	insertFinalityService(t, db)
	for index, state := range []string{"accepted", "dispatched", "succeeded", "forced", "cancelling"} {
		insertFinalityCommand(t, db, index+1, state)
	}
	// A row that references a command by foreign key survives the rebuild.
	mustExec(t, db, `INSERT INTO service_command_abandon_controls(control_id,command_id,service_id,target_effect_epoch,hold_id,created_at_us)
VALUES('ctl_00000000000000000000000001','cmd_00000000000000000000000004',?,1,'ctl:ctl_00000000000000000000000001',4)`, finalityService)
	mustExec(t, db, `UPDATE sqlite_sequence SET seq=99 WHERE name='plugin_service_commands'`)
	const history = `SELECT json_group_array(json_object('id',command_id,'role',requester_role,'scope',requester_scope,
'state',state,'epoch',effect_epoch,'cutoff',effect_cutoff_reason,'outcome',request_outcome,'revision',revision,
'result',result_json,'reporter',reporting_session_id)) FROM (SELECT * FROM plugin_service_commands ORDER BY creation_sequence)`
	var before string
	if err := db.QueryRow(history).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	upgraded := openTestStoreWithMigrations(t, path, migrationPrefixFS(t, 37))
	db = upgraded.DB()
	assertSingleText(t, db, history, before)
	assertSingleInt(t, db, "SELECT count(*) FROM pragma_foreign_key_check", 0)
	assertSingleText(t, db, "PRAGMA integrity_check", "ok")
	assertSingleInt(t, db, `SELECT count(*) FROM service_command_abandon_controls WHERE command_id='cmd_00000000000000000000000004'`, 1)
	assertSingleInt(t, db, `SELECT count(*) FROM pragma_table_info('messages') WHERE name='sender_session_id' AND "notnull"=0`, 1)
	assertSingleInt(t, db, `SELECT count(*) FROM pragma_table_info('mailbox_entries') WHERE name='acknowledged_by_session_id' AND "notnull"=0`, 1)

	// A coordinator command is recorded with its member scope, like an agent's;
	// a coordinator without a member, or with another scope, is refused.
	member := "mem_00000000000000000000000010"
	mustExec(t, db, `INSERT INTO members(member_id, kind, display_name, status, created_at_us, updated_at_us) VALUES(?, 'agent', 'coordinator', 'active', 1, 1)`, member)
	insert := `INSERT INTO plugin_service_commands(command_id,service_id,service_session_id,operation_id,operation_version,
operation_destructive,arguments_json,result_schema_json,requester_role,requester_member_id,requester_scope,idempotency_key,
request_digest_sha256,state,created_at_us,updated_at_us) VALUES(?,?,?,'echo',1,0,'{}','{}','coordinator',?,?,?,zeroblob(32),'accepted',5,5)`
	mustExec(t, db, insert, "cmd_00000000000000000000000020", finalityService, finalitySession, member, "member:"+member, "coordinator-key")
	assertSingleInt(t, db, `SELECT max(creation_sequence) FROM plugin_service_commands`, 100)
	expectConstraint(t, db, `INSERT INTO plugin_service_commands(command_id,service_id,service_session_id,operation_id,operation_version,
operation_destructive,arguments_json,result_schema_json,requester_role,requester_scope,idempotency_key,
request_digest_sha256,state,created_at_us,updated_at_us) VALUES('cmd_00000000000000000000000021','`+finalityService+`','`+finalitySession+`','echo',1,0,'{}','{}','coordinator','operator','bad-key',zeroblob(32),'accepted',5,5)`)
	expectConstraint(t, db, `INSERT INTO plugin_service_commands(command_id,service_id,service_session_id,operation_id,operation_version,
operation_destructive,arguments_json,result_schema_json,requester_role,requester_member_id,requester_scope,idempotency_key,
request_digest_sha256,state,created_at_us,updated_at_us) VALUES('cmd_00000000000000000000000022','`+finalityService+`','`+finalitySession+`','echo',1,0,'{}','{}','supervisor','`+member+`','member:`+member+`','bad-role',zeroblob(32),'accepted',5,5)`)
	// The final-outcome trigger came back with the rebuilt table.
	expectConstraint(t, db, `UPDATE plugin_service_commands SET terminal_summary='rewritten' WHERE command_id='cmd_00000000000000000000000003'`)

	fresh := openTestStoreWithMigrations(t, privateDBPath(t), migrationPrefixFS(t, 37))
	if want, got := schemaText(t, fresh.DB()), schemaText(t, db); want != got {
		t.Fatalf("schema differs:\n%s\n%s", want, got)
	}
}
