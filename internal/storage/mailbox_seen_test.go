package storage

import "testing"

func TestSeenMigrationKeepsHistoricalTimesUnknownAndFirstObservationFinal(t *testing.T) {
	path := openPreMailboxFixture(t)
	old, err := OpenWithOptions(testProjectA, path, Options{Migrations: migrationPrefixFS(t, 14)})
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, old.DB(), `INSERT INTO mailbox_entries(message_id, recipient_member_id, channel_id, sequence, priority, state)
VALUES(?, ?, ?, 1, 'normal', 'unread')`, testMessageA, testMemberA, testChannelA)
	mustExec(t, old.DB(), `INSERT INTO mailbox_entries(message_id, recipient_member_id, channel_id, sequence, priority, state, acknowledged_at_us)
VALUES(?, ?, ?, 1, 'normal', 'acknowledged', 7)`, testMessageA, mailboxFixtureDismissed, testChannelA)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	store := openMigrationTestStore(t, testProjectA, path)
	db := store.DB()
	assertSingleInt(t, db, "SELECT count(*) FROM mailbox_entries WHERE seen_at_us IS NULL", 2)
	assertSingleInt(t, db, "SELECT count(*) FROM pragma_foreign_key_check", 0)
	expectConstraint(t, db, `UPDATE mailbox_entries SET seen_at_us = -1 WHERE state = 'unread'`)
	expectConstraint(t, db, `UPDATE mailbox_entries SET seen_at_us = 8 WHERE state = 'acknowledged'`)
	mustExec(t, db, `UPDATE mailbox_entries SET seen_at_us = 10 WHERE state = 'unread'`)
	expectConstraint(t, db, `UPDATE mailbox_entries SET seen_at_us = 11 WHERE state = 'unread'`)
	expectConstraint(t, db, `UPDATE mailbox_entries SET seen_at_us = NULL WHERE state = 'unread'`)
	mustExec(t, db, `UPDATE mailbox_entries SET state = 'closed', closed_reason = 'channel_deleted', closed_at_us = 20 WHERE state = 'unread'`)
	assertSingleInt(t, db, "SELECT seen_at_us FROM mailbox_entries WHERE state = 'closed'", 10)
	expectConstraint(t, db, `UPDATE mailbox_entries SET seen_at_us = 21 WHERE state = 'closed'`)
	assertSingleInt(t, db, "SELECT acknowledged_at_us FROM mailbox_entries WHERE state = 'acknowledged'", 7)
}
