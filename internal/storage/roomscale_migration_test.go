package storage

import (
	"fmt"
	"strings"
	"testing"
)

const (
	roomscaleMessageB = "msg_00000000000000000000000004"
	roomscaleMessageC = "msg_00000000000000000000000008"
	roomscaleOwner    = "mem_0000000000000000000000000c"
)

// ROOMSCALE B-1: migration 0045 backfills the receipt's channel, the mention's
// sequence and a reply's original sender, then replaces the lookup indexes.
func TestRoomscaleMigrationBackfillsAndIndexes(t *testing.T) {
	path := privateDBPath(t)
	old := openTestStoreWithMigrations(t, path, migrationPrefixFS(t, 44))
	db := old.DB()
	insertAgentMember(t, db, testMemberA, "sender")
	insertAgentMember(t, db, testMemberB, "recipient")
	mustExec(t, db, `INSERT INTO members(member_id,kind,display_name,status,created_at_us,updated_at_us) VALUES(?,'human','Owner','active',1,1)`, roomscaleOwner)
	mustExec(t, db, `INSERT INTO channels(channel_id,name,is_global,status,created_at_us,updated_at_us) VALUES(?,'global',1,'active',1,1)`, testChannelA)
	for i, id := range []string{testMessageA, roomscaleMessageB, roomscaleMessageC} {
		mustExec(t, db, `INSERT INTO durable_events(event_id,event_type,schema_version,committed_at_us,actor_role,affected_entity_type,affected_entity_id,payload_json) VALUES(?,'message.accepted',1,1,'system','message',?,'{}')`, fmt.Sprintf("evt_%026d", i), id)
		// The second message replies to the first (sent by member A).
		var replyTo any
		if i == 1 {
			replyTo = testMessageA
		}
		mustExec(t, db, `INSERT INTO messages(message_id,accepted_sequence,sender_member_id,channel_id,content_format,content_text,priority,reply_to_message_id,created_at_us) SELECT ?,sequence,?,?,'text/plain',?,'normal',?,1 FROM durable_events WHERE affected_entity_id=?`, id, testMemberA, testChannelA, "text "+id, replyTo, id)
		mustExec(t, db, `INSERT INTO message_recipients(message_id,recipient_member_id,accepted_sequence) SELECT ?,?,accepted_sequence FROM messages WHERE message_id=?`, id, testMemberB, id)
		mustExec(t, db, `INSERT INTO message_receipts(message_id,member_id,accepted_sequence) SELECT ?,?,accepted_sequence FROM messages WHERE message_id=?`, id, testMemberB, id)
	}
	mustExec(t, db, `INSERT INTO message_mentions(message_id,position,start,length,kind,target_id,source,created_at_us) VALUES(?,0,0,2,'member',?,'author',1)`, roomscaleMessageB, testMemberB)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	current := openTestStoreWithMigrations(t, path, migrationPrefixFS(t, 45))
	db = current.DB()
	assertSingleInt(t, db, "SELECT count(*) FROM schema_migrations", 45)
	assertSingleInt(t, db, `SELECT count(*) FROM message_receipts`, 3)
	assertSingleInt(t, db, `SELECT count(*) FROM message_receipts WHERE channel_id='`+testChannelA+`'`, 3)
	assertSingleInt(t, db, `SELECT count(*) FROM message_mentions m JOIN messages x USING(message_id) WHERE m.accepted_sequence=x.accepted_sequence`, 1)
	assertSingleInt(t, db, `SELECT count(*) FROM messages WHERE reply_to_message_id IS NOT NULL AND reply_to_sender_member_id='`+testMemberA+`'`, 1)
	assertSingleInt(t, db, `SELECT count(*) FROM messages WHERE reply_to_message_id IS NULL AND reply_to_sender_member_id IS NOT NULL`, 0)
	for _, name := range []string{"message_receipts_unseen_channel", "message_mentions_by_target_sequence", "messages_by_reply_sender"} {
		assertSingleInt(t, db, `SELECT count(*) FROM sqlite_schema WHERE type='index' AND name='`+name+`'`, 1)
	}
	assertSingleInt(t, db, `SELECT count(*) FROM sqlite_schema WHERE name='message_mentions_by_target'`, 0)
	// Mentions stay immutable after the backfill.
	assertSingleInt(t, db, `SELECT count(*) FROM sqlite_schema WHERE type='trigger' AND name='message_mentions_immutable'`, 1)
	if _, err := db.Exec(`UPDATE message_mentions SET accepted_sequence=0`); err == nil {
		t.Fatal("mention update succeeded")
	}
	assertSingleInt(t, db, `SELECT count(*) FROM pragma_foreign_key_check`, 0)
	var plan strings.Builder
	rows, err := db.Query(`EXPLAIN QUERY PLAN SELECT message_id FROM message_receipts WHERE member_id=? AND seen_at_us IS NULL AND channel_id=? ORDER BY accepted_sequence`, testMemberB, testChannelA)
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
	if !strings.Contains(plan.String(), "message_receipts_unseen_channel") || strings.Contains(plan.String(), "TEMP B-TREE") {
		t.Fatalf("plan = %s", plan.String())
	}
}
