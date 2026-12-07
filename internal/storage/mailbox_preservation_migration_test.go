package storage

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func snapshotMailboxQueryRows(t *testing.T, db *sql.DB, query string) string {
	t.Helper()
	rows, err := db.Query(query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var result [][]any
	for rows.Next() {
		values := make([]any, len(columns))
		dest := make([]any, len(columns))
		for i := range values {
			dest[i] = &values[i]
		}
		if err := rows.Scan(dest...); err != nil {
			t.Fatal(err)
		}
		result = append(result, values)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// This fixture applies only migration 0039, with actual mailbox rows, and compares all retained
// data and schema objects rather than accepting an empty fresh database.
func TestMigrationPreservesMailbox(t *testing.T) {
	path := privateDBPath(t)
	old := openTestStoreWithMigrations(t, path, migrationPrefixFS(t, 38))
	db := old.DB()
	insertAgentMember(t, db, testMemberA, "recipient")
	mustExec(t, db, `INSERT INTO channels(channel_id,name,is_global,status,created_at_us,updated_at_us) VALUES(?,'global',1,'active',1,1)`, testChannelA)
	mustExec(t, db, `INSERT INTO durable_events(event_id,event_type,schema_version,committed_at_us,actor_role,affected_entity_type,affected_entity_id,payload_json) VALUES('evt_00000000000000000000000000','message.accepted',1,1,'system','message',?,'{}')`, testMessageA)
	mustExec(t, db, `INSERT INTO messages(message_id,accepted_sequence,sender_member_id,channel_id,content_format,content_text,priority,created_at_us) VALUES(?,1,?,?,'text/plain','retained','normal',1)`, testMessageA, testMemberA, testChannelA)
	mustExec(t, db, `INSERT INTO message_recipients(message_id,recipient_member_id) VALUES(?,?)`, testMessageA, testMemberA)
	mustExec(t, db, `INSERT INTO mailbox_entries(message_id,recipient_member_id,channel_id,sequence,priority,state,wake_covered_at_us) VALUES(?,?,?,1,'normal','unread',7)`, testMessageA, testMemberA, testChannelA)
	mustExec(t, db, `INSERT INTO mailbox_notices(notice_id,owner_member_id,sequence,kind,identity_key,body_json,state,created_at_us,wake_covered_at_us) VALUES('ntc_00000000000000000000000000',?,1,'reply_requested','retained','{}','unread',2,8)`, testMemberA)
	assertSingleInt(t, db, `SELECT count(*) FROM mailbox_notices WHERE kind='wake_health'`, 0)
	// Every index from PRAGMA index_list is checked, including implicit indexes.
	indexList := snapshotMailboxQueryRows(t, db, `PRAGMA index_list(mailbox_entries)`)
	var indexes []string
	rows, err := db.Query(`SELECT name FROM pragma_index_list('mailbox_entries')`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		indexes = append(indexes, name)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	for _, name := range indexes {
		if got := snapshotMailboxQueryRows(t, db, fmt.Sprintf(`PRAGMA index_info(%q)`, name)); strings.Contains(got, "wake_covered_at_us") {
			t.Fatalf("indexed removed column: %s", got)
		}
	}
	objects := snapshotMailboxQueryRows(t, db, `SELECT type,name,sql FROM sqlite_schema WHERE tbl_name IN ('mailbox_entries','mailbox_notices') AND type IN ('index','trigger') ORDER BY type,name`)
	var noticeSQL string
	if err := db.QueryRow(`SELECT sql FROM sqlite_schema WHERE name='mailbox_notices'`).Scan(&noticeSQL); err != nil {
		t.Fatal(err)
	}
	noticeSQL = strings.ReplaceAll(noticeSQL, ",'wake_health'", "")
	noticeSQL = strings.ReplaceAll(noticeSQL, " wake_covered_at_us INTEGER CHECK(wake_covered_at_us IS NULL OR wake_covered_at_us>=0),", "")
	tables := []string{"mailbox_entries", "mailbox_notices"}
	before := map[string]string{}
	columns := map[string][]string{}
	columnSchema := map[string]string{}
	for _, table := range tables {
		columnSchema[table] = snapshotMailboxQueryRows(t, db, `SELECT cid-(cid>(SELECT cid FROM pragma_table_info('`+table+`') WHERE name='wake_covered_at_us')),name,type,"notnull",dflt_value,pk FROM pragma_table_info('`+table+`') WHERE name<>'wake_covered_at_us'`)
		rs, err := db.Query(`SELECT name FROM pragma_table_info('` + table + `') WHERE name<>'wake_covered_at_us' ORDER BY cid`)
		if err != nil {
			t.Fatal(err)
		}
		for rs.Next() {
			var name string
			if err := rs.Scan(&name); err != nil {
				t.Fatal(err)
			}
			columns[table] = append(columns[table], name)
		}
		rs.Close()
		before[table] = snapshotMailboxQueryRows(t, db, "SELECT "+strings.Join(columns[table], ",")+" FROM "+table)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	next := openTestStoreWithMigrations(t, path, migrationPrefixFS(t, 39))
	db = next.DB()
	assertSingleInt(t, db, `SELECT count(*) FROM schema_migrations`, 39)
	for _, table := range tables {
		assertSingleInt(t, db, `SELECT count(*) FROM pragma_table_info('`+table+`') WHERE name='wake_covered_at_us'`, 0)
		if got := snapshotMailboxQueryRows(t, db, "SELECT "+strings.Join(columns[table], ",")+" FROM "+table); got != before[table] {
			t.Errorf("%s data: %s != %s", table, got, before[table])
		}
		if got := snapshotMailboxQueryRows(t, db, `SELECT cid,name,type,"notnull",dflt_value,pk FROM pragma_table_info('`+table+`')`); got != columnSchema[table] {
			t.Errorf("%s column schema: %s != %s", table, got, columnSchema[table])
		}
	}
	if got := snapshotMailboxQueryRows(t, db, `PRAGMA index_list(mailbox_entries)`); got != indexList {
		t.Errorf("entry indexes: %s != %s", got, indexList)
	}
	if got := snapshotMailboxQueryRows(t, db, `SELECT type,name,sql FROM sqlite_schema WHERE tbl_name IN ('mailbox_entries','mailbox_notices') AND type IN ('index','trigger') ORDER BY type,name`); got != objects {
		t.Errorf("schema objects changed: %s != %s", got, objects)
	}
	noticeSQL = strings.Replace(noticeSQL, "CREATE TABLE mailbox_notices (", `CREATE TABLE "mailbox_notices" (`, 1)
	var gotSQL string
	if err := db.QueryRow(`SELECT sql FROM sqlite_schema WHERE name='mailbox_notices'`).Scan(&gotSQL); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(strings.Fields(gotSQL), strings.Fields(noticeSQL)) {
		t.Errorf("notice table schema: %s != %s", gotSQL, noticeSQL)
	}
	assertSingleInt(t, db, `SELECT count(*) FROM pragma_foreign_key_check`, 0)
	assertSingleText(t, db, `PRAGMA integrity_check`, "ok")
}
