package storage

import "testing"

func TestClientRecordsMigrationBackfillsRecipientSequences(t *testing.T) {
	path := privateDBPath(t)
	old, err := OpenWithOptions(testProjectA, path, Options{Migrations: migrationPrefixFS(t, 35)})
	if err != nil {
		t.Fatal(err)
	}
	db := old.DB()
	insertAgentMember(t, db, testMemberA, "recipient")
	mustExec(t, db, `INSERT INTO channels(channel_id,name,is_global,status,created_at_us,updated_at_us) VALUES(?,'global',1,'active',1,1)`, testChannelA)
	mustExec(t, db, `INSERT INTO durable_events(event_id,event_type,schema_version,committed_at_us,actor_role,affected_entity_type,affected_entity_id,payload_json) VALUES('evt_00000000000000000000000000','message.accepted',1,1,'system','message',?,'{}')`, testMessageA)
	mustExec(t, db, `INSERT INTO messages(message_id,accepted_sequence,sender_member_id,channel_id,content_format,content_text,priority,created_at_us) SELECT ?,sequence,?,?, 'text/plain','old message','normal',1 FROM durable_events WHERE affected_entity_id=?`, testMessageA, testMemberA, testChannelA, testMessageA)
	mustExec(t, db, `INSERT INTO message_recipients(message_id,recipient_member_id) VALUES(?,?)`, testMessageA, testMemberA)
	if err = old.Close(); err != nil {
		t.Fatal(err)
	}
	current := openMigrationTestStore(t, testProjectA, path)
	assertSingleInt(t, current.DB(), `SELECT count(*) FROM message_recipients WHERE accepted_sequence=0`, 0)
	assertSingleInt(t, current.DB(), `SELECT count(*) FROM message_recipients mr JOIN messages m USING(message_id) WHERE mr.accepted_sequence=m.accepted_sequence`, 1)
	assertSingleInt(t, current.DB(), `SELECT count(*) FROM sqlite_schema WHERE name='message_recipients_member_sequence'`, 1)
	assertSingleInt(t, current.DB(), `SELECT count(*) FROM client_records`, 0)
	assertSingleInt(t, current.DB(), `SELECT mail_paused FROM agent_members WHERE member_id='`+testMemberA+`'`, 0)
}
