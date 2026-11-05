package storage

import (
	"fmt"
	"testing"
)

func TestReplyFromMigrationBackfillsEveryPriorDeadlineRecipient(t *testing.T) {
	path := privateDBPath(t)
	old := openTestStoreWithMigrations(t, path, migrationPrefixFS(t, 45))
	db := old.DB()
	insertAgentMember(t, db, testMemberA, "sender")
	insertAgentMember(t, db, testMemberB, "recipient")
	mustExec(t, db, `INSERT INTO members(member_id,kind,display_name,status,created_at_us,updated_at_us) VALUES(?,'human','Owner','active',1,1)`, roomscaleOwner)
	mustExec(t, db, `INSERT INTO channels(channel_id,name,is_global,status,created_at_us,updated_at_us) VALUES(?,'global',1,'active',1,1)`, testChannelA)
	for i, id := range []string{testMessageA, roomscaleMessageB, roomscaleMessageC} {
		mustExec(t, db, `INSERT INTO durable_events(event_id,event_type,schema_version,committed_at_us,actor_role,affected_entity_type,affected_entity_id,payload_json) VALUES(?,'message.accepted',1,1,'system','message',?,'{}')`, fmt.Sprintf("evt_%026d", i), id)
		var deadline any
		if i < 2 {
			deadline = int64(1000)
		}
		mustExec(t, db, `INSERT INTO messages(message_id,accepted_sequence,sender_member_id,channel_id,content_format,content_text,priority,reply_by_us,created_at_us) SELECT ?,sequence,?,?,'text/plain','request','normal',?,1 FROM durable_events WHERE affected_entity_id=?`, id, testMemberA, testChannelA, deadline, id)
		for _, member := range []string{testMemberA, testMemberB, roomscaleOwner} {
			mustExec(t, db, `INSERT INTO message_recipients(message_id,recipient_member_id,accepted_sequence) SELECT ?,?,accepted_sequence FROM messages WHERE message_id=?`, id, member, id)
			var state, open any
			if i == 1 {
				state = "replied"
			} else if i == 0 && member == testMemberB {
				open = deadline
			}
			mustExec(t, db, `INSERT INTO message_receipts(message_id,member_id,accepted_sequence,reply_state,open_reply_by_us,channel_id) SELECT ?,?,accepted_sequence,?,?,channel_id FROM messages WHERE message_id=?`, id, member, state, open, id)
		}
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	current := openMigrationTestStore(t, testProjectA, path)
	db = current.DB()
	assertSingleInt(t, db, `SELECT count(*) FROM schema_migrations`, 47)
	assertSingleInt(t, db, `SELECT count(*) FROM message_receipts`, 9)
	assertSingleInt(t, db, `SELECT count(*) FROM message_receipts WHERE owes_reply=1`, 4)
	assertSingleInt(t, db, `SELECT count(*) FROM message_receipts e JOIN messages m USING(message_id) WHERE e.owes_reply<>(m.reply_by_us IS NOT NULL AND e.member_id<>m.sender_member_id)`, 0)
	assertSingleInt(t, db, `SELECT count(*) FROM message_receipts WHERE open_reply_by_us=1000`, 1)
	assertSingleInt(t, db, `SELECT count(*) FROM message_receipts WHERE reply_state='replied'`, 3)
	assertSingleInt(t, db, `SELECT count(*) FROM pragma_foreign_key_check`, 0)
	if _, err := db.Exec(`UPDATE message_receipts SET owes_reply=2`); err == nil {
		t.Fatal("invalid obligation accepted")
	}
}
