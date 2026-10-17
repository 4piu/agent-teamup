package storage

import "testing"

func TestWakeEconomyMigrationRenamesPriority(t *testing.T) {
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
	if err := current.DB().QueryRow(`SELECT m.priority,e.priority FROM messages m JOIN mailbox_entries e ON e.message_id=m.message_id WHERE m.message_id=?`, testMessageA).Scan(&messagePriority, &entryPriority); err != nil {
		t.Fatal(err)
	}
	if messagePriority != "urgent" || entryPriority != "urgent" {
		t.Fatalf("migrated row = %q %q", messagePriority, entryPriority)
	}
	assertSingleInt(t, current.DB(), "SELECT count(*) FROM schema_migrations",  26)
}

func TestNotificationBatchMigrationAddsCoverageAndDropsTheLowMarker(t *testing.T) {
	path := privateDBPath(t)
	old, err := OpenWithOptions(testProjectA, path, Options{Migrations: migrationPrefixFS(t, 23)})
	if err != nil {
		t.Fatal(err)
	}
	db := old.DB()
	insertAgentMember(t, db, testMemberA, "batch-recipient")
	mustExec(t, db, `INSERT INTO channels(channel_id,name,is_global,status,created_at_us,updated_at_us) VALUES(?,'global',1,'active',1,1)`, testChannelA)
	mustExec(t, db, `INSERT INTO durable_events(event_id,event_type,schema_version,committed_at_us,actor_role,affected_entity_type,affected_entity_id,payload_json) VALUES('evt_00000000000000000000000000','message.accepted',1,1,'system','message',?,'{}')`, testMessageA)
	mustExec(t, db, `INSERT INTO messages(message_id,accepted_sequence,sender_member_id,channel_id,content_format,content_text,priority,created_at_us) VALUES(?,1,?,?,'text/plain','hello','low',1)`, testMessageA, testMemberA, testChannelA)
	mustExec(t, db, `INSERT INTO message_recipients(message_id,recipient_member_id) VALUES(?,?)`, testMessageA, testMemberA)
	// A low entry the old rules had already woken still starts uncovered.
	mustExec(t, db, `INSERT INTO mailbox_entries(message_id,recipient_member_id,channel_id,sequence,priority,state,low_woken) VALUES(?,?,?,1,'low','unread',1)`, testMessageA, testMemberA, testChannelA)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	current := openMigrationTestStore(t, testProjectA, path)
	assertSingleInt(t, current.DB(), "SELECT count(*) FROM mailbox_entries WHERE wake_covered_at_us IS NULL AND state='unread'", 1)
	assertSingleInt(t, current.DB(), "SELECT count(*) FROM pragma_table_info('mailbox_entries') WHERE name='low_woken'", 0)
	assertSingleInt(t, current.DB(), "SELECT count(*) FROM pragma_table_info('mailbox_notices') WHERE name='wake_covered_at_us'", 1)
	// The identity and state triggers still hold, and coverage can be written.
	mustExec(t, current.DB(), `UPDATE mailbox_entries SET wake_covered_at_us=5`)
	assertSingleInt(t, current.DB(), "SELECT count(*) FROM mailbox_entries WHERE wake_covered_at_us=5", 1)
	if _, err := current.DB().Exec(`UPDATE mailbox_entries SET priority='normal'`); err == nil {
		t.Fatal("mailbox entry identity triggers were lost")
	}
	assertSingleInt(t, current.DB(), "SELECT count(*) FROM schema_migrations",  26)
}
