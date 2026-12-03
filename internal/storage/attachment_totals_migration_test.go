package storage

import (
	"fmt"
	"testing"
)

func TestAttachmentTotalsMigrationBackfillsExistingChannels(t *testing.T) {
	path := privateDBPath(t)
	old := openTestStoreWithMigrations(t, path, migrationPrefixFS(t, 53))
	db := old.DB()
	insertAgentMember(t, db, testMemberA, "sender")

	for i, channel := range []struct {
		name, kind string
		owner      any
	}{
		{"public", "room", nil},
		{"private", "private_mail", testMemberA},
		{"deleting", "room", nil},
	} {
		channelID := fmt.Sprintf("chn_%026d", i)
		messageID := fmt.Sprintf("msg_%026d", i)
		mustExec(t, db, `INSERT INTO channels(channel_id,name,is_global,status,created_at_us,updated_at_us,kind,private_member_id)
VALUES(?,?,0,'active',1,1,?,?)`, channelID, channel.name, channel.kind, channel.owner)
		mustExec(t, db, `INSERT INTO messages(message_id,accepted_sequence,sender_member_id,channel_id,content_format,content_text,priority,created_at_us)
VALUES(?,?,?,?,'text/plain','file','normal',1)`, messageID, i+1, testMemberA, channelID)
		for position, size := range []int{0, i + 10, 1000} {
			attachmentID := fmt.Sprintf("att_%026d", i*3+position)
			mustExec(t, db, `INSERT INTO message_attachments(attachment_id,message_id,position,file_name,media_type,size_bytes,sha256,accepted_sequence)
VALUES(?,?,?,'file.txt','text/plain',?,zeroblob(32),?)`, attachmentID, messageID, position, size, i+1)
			if position == 2 {
				mustExec(t, db, `UPDATE message_attachments SET removed_at_us=2, removed_by_member_id=? WHERE attachment_id=?`, testMemberA, attachmentID)
			}
		}
		if channel.name == "deleting" {
			mustExec(t, db, `INSERT INTO channel_deletions(channel_id,started_at_us) VALUES (?,2)`, channelID)
		}
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	current, err := OpenWithOptions(testProjectA, path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer current.Close()
	db = current.DB()
	assertSingleInt(t, db, `SELECT count(*) FROM schema_migrations WHERE migration_number=54 AND migration_name='0054_attachment_totals.sql'`, 1)
	assertSingleInt(t, db, `SELECT count(*) FROM channel_attachment_totals`, 3)
	assertSingleInt(t, db, `SELECT count(*) FROM (
    SELECT m.channel_id, count(*), sum(a.size_bytes)
    FROM messages m JOIN message_attachments a USING (message_id)
    WHERE a.removed_at_us IS NULL GROUP BY m.channel_id
    EXCEPT SELECT channel_id, current_count, current_bytes FROM channel_attachment_totals
)`, 0)
}
