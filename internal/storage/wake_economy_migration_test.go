package storage

import "testing"

func TestWakeEconomyMigrationRenamesPriorityAndAddsLowMarker(t *testing.T) {
	path := privateDBPath(t)
	old, err := OpenWithOptions(testProjectA, path, Options{Migrations: migrationPrefixFS(t, 22)})
	if err != nil {
		t.Fatal(err)
	}
	db := old.DB()
	insertAgentMember(t, db, testMemberA, "wake-recipient")
	mustExec(t, db, `INSERT INTO channels(channel_id,name,is_global,status,created_at_us,updated_at_us) VALUES(?,'global',1,'active',1,1)`, testChannelA)
	mustExec(t, db, `INSERT INTO durable_events(event_id,event_type,schema_version,committed_at_us,actor_role,affected_entity_type,affected_entity_id,payload_json) VALUES('evt_00000000000000000000000000','message.accepted',1,1,'system','message',?,'{}')`, testMessageA)
	mustExec(t, db, `INSERT INTO messages(message_id,accepted_sequence,sender_member_id,channel_id,content_format,content_text,priority,created_at_us) VALUES(?,1,?,?,'text/plain','hello','priority',1)`, testMessageA, testMemberA, testChannelA)
	mustExec(t, db, `INSERT INTO message_recipients(message_id,recipient_member_id) VALUES(?,?)`, testMessageA, testMemberA)
	mustExec(t, db, `INSERT INTO mailbox_entries(message_id,recipient_member_id,channel_id,sequence,priority,state) VALUES(?,?,?,1,'priority','unread')`, testMessageA, testMemberA, testChannelA)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	current := openMigrationTestStore(t, testProjectA, path)
	var messagePriority, entryPriority string
	var woken int
	if err := current.DB().QueryRow(`SELECT m.priority,e.priority,e.low_woken FROM messages m JOIN mailbox_entries e ON e.message_id=m.message_id WHERE m.message_id=?`, testMessageA).Scan(&messagePriority, &entryPriority, &woken); err != nil {
		t.Fatal(err)
	}
	if messagePriority != "urgent" || entryPriority != "urgent" || woken != 0 {
		t.Fatalf("migrated row = %q %q %d", messagePriority, entryPriority, woken)
	}
	assertSingleInt(t, current.DB(), "SELECT count(*) FROM schema_migrations", 23)
}
