package storage

import "testing"

// ATTACHSEARCH U-1: migration 0049 records each message's file names in send
// order and indexes them with the text.
func TestAttachmentSearchMigrationRecordsAndIndexesFileNames(t *testing.T) {
	path := privateDBPath(t)
	old := openTestStoreWithMigrations(t, path, migrationPrefixFS(t, 48))
	db := old.DB()
	insertAgentMember(t, db, testMemberA, "sender")
	mustExec(t, db, `INSERT INTO channels(channel_id,name,is_global,status,created_at_us,updated_at_us) VALUES(?,'global',1,'active',1,1)`, testChannelA)
	ids := []string{testMessageA, scaleMessageB, scaleMessageC}
	for i, id := range ids {
		mustExec(t, db, `INSERT INTO durable_events(event_id,event_type,schema_version,committed_at_us,actor_role,affected_entity_type,affected_entity_id,payload_json) VALUES(?,'message.accepted',1,1,'system','message',?,'{}')`, "evt_0000000000000000000000001"+string(rune('0'+i)), id)
		mustExec(t, db, `INSERT INTO messages(message_id,accepted_sequence,sender_member_id,channel_id,content_format,content_text,priority,created_at_us) SELECT ?,sequence,?,?,'text/plain','hello',  'normal',1 FROM durable_events WHERE affected_entity_id=?`, id, testMemberA, testChannelA, id)
	}
	add := func(attachment, message string, position int, name string) {
		mustExec(t, db, `INSERT INTO message_attachments(attachment_id,message_id,position,file_name,media_type,size_bytes,sha256) VALUES(?,?,?,?,'text/plain',3,zeroblob(32))`, attachment, message, position, name)
	}
	// Inserted out of position order, one removed.
	add("att_00000000000000000000000001", scaleMessageB, 1, "notes.v2.tar.gz")
	add("att_00000000000000000000000002", scaleMessageB, 0, "Q3 report.pdf")
	add("att_00000000000000000000000003", scaleMessageB, 2, "Résumé.docx")
	mustExec(t, db, `UPDATE message_attachments SET removed_at_us=5, removed_by_member_id=? WHERE attachment_id='att_00000000000000000000000003'`, testMemberA)
	add("att_00000000000000000000000004", scaleMessageC, 0, "same.txt")
	add("att_00000000000000000000000005", scaleMessageC, 1, "same.txt")
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	current := openTestStoreWithMigrations(t, path, migrationPrefixFS(t, 49))
	db = current.DB()
	assertSingleInt(t, db, `SELECT count(*) FROM schema_migrations`, 49)
	assertSingleInt(t, db, `SELECT count(*) FROM messages WHERE message_id='`+testMessageA+`' AND file_names=''`, 1)
	assertSingleInt(t, db, `SELECT count(*) FROM messages WHERE message_id='`+scaleMessageB+`' AND file_names='Q3 report.pdf`+"\n"+`notes.v2.tar.gz`+"\n"+`Résumé.docx'`, 1)
	assertSingleInt(t, db, `SELECT count(*) FROM messages WHERE message_id='`+scaleMessageC+`' AND file_names='same.txt`+"\n"+`same.txt'`, 1)
	for match, want := range map[string]int{"report": 1, "pdf": 1, "resume": 1, "gz": 1, "same": 1, "hello": 3, "nothing": 0} {
		assertSingleInt(t, db, `SELECT count(*) FROM messages_fts WHERE messages_fts MATCH '"`+match+`"'`, want)
	}
	mustExec(t, db, `INSERT INTO messages_fts(messages_fts, rank) VALUES('integrity-check', 1)`)
}
