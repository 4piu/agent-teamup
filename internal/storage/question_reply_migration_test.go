package storage

import (
	"fmt"
	"strings"
	"testing"
)

// TIDYUP U-4: all supported states survive; unsupported data is never converted.
func TestQuestionReplyMigration(t *testing.T) {
	for _, unsupported := range []bool{false, true} {
		t.Run(fmt.Sprint(unsupported), func(t *testing.T) {
			path := privateDBPath(t)
			old := openTestStoreWithMigrations(t, path, migrationPrefixFS(t, 49))
			db := old.DB()
			insertAgentMember(t, db, testMemberA, "asker")
			insertAgentMember(t, db, testMemberB, "answerer")
			mustExec(t, db, `INSERT INTO channels(channel_id,name,is_global,status,created_at_us,updated_at_us) VALUES(?,'global',1,'active',1,1)`, testChannelA)
			ids := []string{testMessageA, roomscaleMessageB, roomscaleMessageC}
			for i, id := range ids {
				mustExec(t, db, `INSERT INTO messages(message_id,accepted_sequence,sender_member_id,channel_id,content_format,content_text,priority,created_at_us) VALUES(?,?,?,?,'text/plain','question','normal',1)`, id, i+1, testMemberA, testChannelA)
			}
			mustExec(t, db, `INSERT INTO question_batches(message_id,answerer_member_id,state,questions_json,created_sequence) VALUES(?,?,'open','[]',1)`, ids[0], testMemberB)
			mustExec(t, db, `INSERT INTO question_batches(message_id,answerer_member_id,state,questions_json,created_sequence,closed_sequence,closed_by_member_id,closed_at_us) VALUES(?,?,'withdrawn','[]',2,4,?,1)`, ids[1], testMemberB, testMemberA)
			status := "sent"
			var reply any = ids[1]
			if unsupported {
				status, reply = "asker_unavailable", nil
			}
			mustExec(t, db, `INSERT INTO question_batches(message_id,answerer_member_id,state,questions_json,answers_json,created_sequence,closed_sequence,closed_by_member_id,closed_at_us,reply_status,reply_message_id) VALUES(?,?,'answered','[]','[]',3,5,?,1,?,?)`, ids[2], testMemberB, testMemberB, status, reply)
			before := schemaText(t, db)
			const rowsJSON = `SELECT json_group_array(json_array(message_id,answerer_member_id,state,questions_json,answers_json,created_sequence,closed_sequence,closed_by_member_id,closed_at_us,reply_status,reply_message_id)) FROM (SELECT * FROM question_batches ORDER BY message_id)`
			var beforeRows string
			if err := db.QueryRow(rowsJSON).Scan(&beforeRows); err != nil {
				t.Fatal(err)
			}
			if err := old.Close(); err != nil {
				t.Fatal(err)
			}
			current, err := OpenWithOptions(testProjectA, path, Options{})
			if unsupported {
				if err == nil {
					current.Close()
					t.Fatal("unsupported row was migrated")
				}
				// Reopening at 49 proves ledger and schema rollback, without another upgrade attempt.
				unchanged := openTestStoreWithMigrations(t, path, migrationPrefixFS(t, 49))
				db = unchanged.DB()
				assertSingleInt(t, db, `SELECT count(*) FROM schema_migrations`, 49)
				if got := schemaText(t, db); got != before {
					t.Fatal("failed migration changed the schema")
				}
				assertSingleText(t, db, `SELECT reply_status FROM question_batches WHERE state='answered'`, status)
				assertSingleText(t, db, rowsJSON, beforeRows)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer current.Close()
			db = current.DB()
			assertSingleText(t, db, rowsJSON, beforeRows)
			assertSingleInt(t, db, `SELECT count(*) FROM schema_migrations`, 53)
			for _, state := range []string{"open", "withdrawn", "answered"} {
				assertSingleInt(t, db, `SELECT count(*) FROM question_batches WHERE state='`+state+`'`, 1)
			}
			assertSingleText(t, db, `SELECT reply_status FROM question_batches WHERE state='answered'`, "sent")
			assertSingleText(t, db, `SELECT reply_message_id FROM question_batches WHERE state='answered'`, ids[1])
			assertSingleInt(t, db, `SELECT count(*) FROM pragma_foreign_key_check`, 0)
			for name, columns := range map[string]string{"question_batches_by_answerer": "answerer_member_id,state,created_sequence", "question_batches_by_reply_message": "reply_message_id"} {
				assertSingleInt(t, db, `SELECT count(*) FROM pragma_index_list('question_batches') WHERE name='`+name+`'`, 1)
				assertSingleText(t, db, `SELECT group_concat(name,',') FROM pragma_index_info('`+name+`')`, columns)
			}
			assertSingleInt(t, db, `SELECT partial FROM pragma_index_list('question_batches') WHERE name='question_batches_by_reply_message'`, 1)
			var indexSQL string
			if err := db.QueryRow(`SELECT sql FROM sqlite_schema WHERE name='question_batches_by_reply_message'`).Scan(&indexSQL); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(indexSQL, "WHERE reply_message_id IS NOT NULL") {
				t.Fatalf("index = %s", indexSQL)
			}

			const newID = "msg_0000000000000000000000000c"
			mustExec(t, db, `INSERT INTO messages(message_id,accepted_sequence,sender_member_id,channel_id,content_format,content_text,priority,created_at_us) VALUES(?,6,?,?,'text/plain','question','normal',1)`, newID, testMemberA, testChannelA)
			for _, fields := range []struct{ status, reply any }{{"other", ids[1]}, {nil, ids[1]}, {"sent", nil}} {
				_, err := db.Exec(`INSERT INTO question_batches(message_id,answerer_member_id,state,questions_json,answers_json,created_sequence,closed_sequence,closed_by_member_id,closed_at_us,reply_status,reply_message_id) VALUES(?,?,'answered','[]','[]',6,7,?,1,?,?)`, newID, testMemberB, testMemberB, fields.status, fields.reply)
				if err == nil {
					t.Errorf("accepted answered status=%v reply=%v", fields.status, fields.reply)
				}
			}
		})
	}
}
