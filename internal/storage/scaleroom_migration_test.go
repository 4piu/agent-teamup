package storage

import (
	"fmt"
	"strings"
	"testing"
)

const (
	scaleMessageB = "msg_00000000000000000000000004"
	scaleMessageC = "msg_00000000000000000000000008"
)

func TestScaleroomMigrationDropsEventKeysAndKeepsEveryRow(t *testing.T) {
	path := privateDBPath(t)
	old := openTestStoreWithMigrations(t, path, migrationPrefixFS(t, 43))
	db := old.DB()
	insertAgentMember(t, db, testMemberA, "sender")
	insertAgentMember(t, db, testMemberB, "recipient")
	mustExec(t, db, `INSERT INTO members(member_id,kind,display_name,status,created_at_us,updated_at_us) VALUES('mem_0000000000000000000000000c','human','Owner','active',1,1)`)
	mustExec(t, db, `INSERT INTO channels(channel_id,name,is_global,status,created_at_us,updated_at_us) VALUES(?,'global',1,'active',1,1)`, testChannelA)
	for i, id := range []string{testMessageA, scaleMessageB, scaleMessageC} {
		mustExec(t, db, `INSERT INTO durable_events(event_id,event_type,schema_version,committed_at_us,actor_role,affected_entity_type,affected_entity_id,payload_json) VALUES(?,'message.accepted',1,1,'system','message',?,'{"recipient_member_ids":["x"]}')`, fmt.Sprintf("evt_%026d", i), id)
		// A deadline on the first two; the third has none.
		var replyBy any
		if i < 2 {
			replyBy = 100
		}
		mustExec(t, db, `INSERT INTO messages(message_id,accepted_sequence,sender_member_id,channel_id,content_format,content_text,priority,created_at_us,reply_by_us) SELECT ?,sequence,?,?,'text/plain',?,'normal',1,? FROM durable_events WHERE affected_entity_id=?`, id, testMemberA, testChannelA, "text "+id, replyBy, id)
		for _, recipient := range []string{testMemberB, "mem_0000000000000000000000000c"} {
			mustExec(t, db, `INSERT INTO message_recipients(message_id,recipient_member_id,accepted_sequence) SELECT ?,?,accepted_sequence FROM messages WHERE message_id=?`, id, recipient, id)
			mustExec(t, db, `INSERT INTO message_receipts(message_id,member_id,accepted_sequence) SELECT ?,?,accepted_sequence FROM messages WHERE message_id=?`, id, recipient, id)
		}
	}
	// A fourth message with a deadline whose question set was withdrawn: its
	// receipt is not an open deadline either.
	withdrawn := "msg_0000000000000000000000000c"
	mustExec(t, db, `INSERT INTO durable_events(event_id,event_type,schema_version,committed_at_us,actor_role,affected_entity_type,affected_entity_id,payload_json) VALUES('evt_00000000000000000000000009','message.accepted',1,1,'system','message',?,'{}')`, withdrawn)
	mustExec(t, db, `INSERT INTO messages(message_id,accepted_sequence,sender_member_id,channel_id,content_format,content_text,priority,created_at_us,reply_by_us) SELECT ?,sequence,?,?,'text/plain','question',  'normal',1,100 FROM durable_events WHERE affected_entity_id=?`, withdrawn, testMemberA, testChannelA, withdrawn)
	mustExec(t, db, `INSERT INTO message_recipients(message_id,recipient_member_id,accepted_sequence) SELECT ?,?,accepted_sequence FROM messages WHERE message_id=?`, withdrawn, testMemberB, withdrawn)
	mustExec(t, db, `INSERT INTO message_receipts(message_id,member_id,accepted_sequence) SELECT ?,?,accepted_sequence FROM messages WHERE message_id=?`, withdrawn, testMemberB, withdrawn)
	mustExec(t, db, `INSERT INTO question_batches(message_id,answerer_member_id,state,questions_json,created_sequence,closed_sequence,closed_by_member_id,closed_at_us) SELECT ?,?,'withdrawn','[]',accepted_sequence,accepted_sequence,?,5 FROM messages WHERE message_id=?`, withdrawn, "mem_0000000000000000000000000c", testMemberA, withdrawn)
	// The second message's agent receipt is already replied: not an open deadline.
	mustExec(t, db, `UPDATE message_receipts SET reply_state='replied',replied_at_us=5 WHERE message_id=? AND member_id=?`, scaleMessageB, testMemberB)
	mustExec(t, db, `INSERT INTO message_attachments(attachment_id,message_id,position,file_name,media_type,size_bytes,sha256) VALUES('att_00000000000000000000000000',?,0,'a.txt','text/plain',3,zeroblob(32))`, scaleMessageC)
	mustExec(t, db, `INSERT INTO message_reactions(message_id,member_id,emoji,created_at_us,event_sequence) SELECT ?,?, 'ok',1,accepted_sequence FROM messages WHERE message_id=?`, testMessageA, testMemberB, testMessageA)
	mustExec(t, db, `INSERT INTO message_reaction_state(message_id,sequence) SELECT ?,accepted_sequence FROM messages WHERE message_id=?`, testMessageA, testMessageA)
	counts := map[string]string{}
	tables := []string{"messages", "message_recipients", "message_receipts", "message_attachments", "message_reactions", "message_reaction_state", "question_batches", "plugin_service_commands", "bridge_event_attribution", "durable_events"}
	for _, table := range tables {
		counts[table] = snapshotMailboxQueryRows(t, db, `SELECT count(*) FROM `+table)
	}
	messages := snapshotMailboxQueryRows(t, db, `SELECT message_id,accepted_sequence,sender_member_id,content_text,reply_by_us FROM messages ORDER BY message_id`)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	current := openTestStoreWithMigrations(t, path, migrationPrefixFS(t, 44))
	db = current.DB()
	assertSingleInt(t, db, "SELECT count(*) FROM schema_migrations", 44)
	for _, table := range tables {
		if got := snapshotMailboxQueryRows(t, db, `SELECT count(*) FROM `+table); got != counts[table] {
			t.Fatalf("%s rows %s -> %s", table, counts[table], got)
		}
	}
	if got := snapshotMailboxQueryRows(t, db, `SELECT message_id,accepted_sequence,sender_member_id,content_text,reply_by_us FROM messages ORDER BY message_id`); got != messages {
		t.Fatalf("messages changed:\n%s\n%s", messages, got)
	}
	assertSingleInt(t, db, `SELECT count(*) FROM sqlite_schema WHERE sql LIKE '%durable_events(sequence)%' AND name<>'durable_events'`, 0)
	assertSingleInt(t, db, `SELECT count(*) FROM pragma_foreign_key_check`, 0)
	assertSingleInt(t, db, `SELECT count(*) FROM durable_events WHERE payload_json<>'{}'`, 0)
	// The open deadlines are exactly what the old query found: the first message
	// to the agent, and the third has no deadline, the second was replied.
	assertSingleInt(t, db, `SELECT count(*) FROM message_receipts WHERE open_reply_by_us IS NOT NULL`, 1)
	assertSingleInt(t, db, `SELECT count(*) FROM message_receipts WHERE open_reply_by_us=100 AND message_id='`+testMessageA+`' AND member_id='`+testMemberB+`'`, 1)
	assertSingleInt(t, db, `SELECT count(*) FROM message_receipts WHERE message_id='`+withdrawn+`' AND open_reply_by_us IS NULL`, 1)
	assertSingleInt(t, db, `SELECT count(*) FROM message_attachments a JOIN messages m USING(message_id) WHERE a.accepted_sequence=m.accepted_sequence AND a.accepted_sequence>0`, 1)
	for _, name := range []string{"messages_fts_insert", "messages_fts_delete", "messages_fts_update", "message_attachments_immutable", "service_command_final_outcome_immutable"} {
		assertSingleInt(t, db, `SELECT count(*) FROM sqlite_schema WHERE type='trigger' AND name='`+name+`'`, 1)
	}
	for _, name := range []string{"message_receipts_open_deadline", "message_attachments_by_sequence", "durable_events_by_entity", "activity_records_by_target", "bridge_activity_records_by_target", "messages_by_regarding", "idempotency_records_by_age", "consumed_channel_create_keys_by_age", "bridge_message_idempotency_by_age", "reaction_requests_by_age", "question_batch_requests_by_age", "messages_by_channel_sequence", "messages_by_reply_author"} {
		assertSingleInt(t, db, `SELECT count(*) FROM sqlite_schema WHERE type='index' AND name='`+name+`'`, 1)
	}
	assertSingleInt(t, db, `SELECT count(*) FROM sqlite_schema WHERE name='messages_by_reply_due'`, 0)
	// A message can now outlive its event, and search still finds it.
	mustExec(t, db, `DELETE FROM durable_events`)
	assertSingleInt(t, db, `SELECT count(*) FROM messages_fts WHERE messages_fts MATCH 'text'`, 3)
	var plan strings.Builder
	rows, err := db.Query(`EXPLAIN QUERY PLAN SELECT message_id FROM messages WHERE regarding_message_id=?`, testMessageA)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var a, b, c int
		var d string
		_ = rows.Scan(&a, &b, &c, &d)
		plan.WriteString(d)
	}
	rows.Close()
	if !strings.Contains(plan.String(), "messages_by_regarding") {
		t.Fatalf("plan = %s", plan.String())
	}
}
