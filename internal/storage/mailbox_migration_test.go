package storage

import (
	"testing"
)

const (
	mailboxFixtureDismissed = "mem_00000000000000000000000009"
	mailboxFixtureDismissal = "dsm_00000000000000000000000000"
	mailboxFixtureDelivery2 = "del_00000000000000000000000004"
)

// openPreMailboxFixture builds a 0011 store holding every delivery-era shape
// that migration 0012 drops or rebuilds, and returns its path.
func openPreMailboxFixture(t *testing.T) string {
	t.Helper()
	path := privateDBPath(t)
	old, err := OpenWithOptions(testProjectA, path, Options{Migrations: migrationPrefixFS(t, 11)})
	if err != nil {
		t.Fatal(err)
	}
	db := old.DB()
	insertAgentMember(t, db, testMemberA, "mailbox-recipient")
	insertAgentMember(t, db, mailboxFixtureDismissed, "mailbox-dismissed")
	mustExec(t, db, `INSERT INTO channels(channel_id, name, is_global, status, created_at_us, updated_at_us)
VALUES(?, 'global', 1, 'active', 1, 1)`, testChannelA)
	mustExec(t, db, `INSERT INTO durable_events(event_id, event_type, schema_version, committed_at_us, actor_role,
affected_entity_type, affected_entity_id, payload_json)
VALUES('evt_00000000000000000000000000', 'message.accepted', 1, 1, 'system', 'message', ?, '{}')`, testMessageA)
	mustExec(t, db, `INSERT INTO messages(message_id, accepted_sequence, sender_member_id, channel_id, content_format,
content_text, priority, created_at_us) VALUES(?, 1, ?, ?, 'text/plain', 'hello', 'normal', 1)`,
		testMessageA, testMemberA, testChannelA)
	mustExec(t, db, `INSERT INTO message_recipients(message_id, recipient_member_id) VALUES(?, ?), (?, ?)`,
		testMessageA, testMemberA, testMessageA, mailboxFixtureDismissed)
	mustExec(t, db, `INSERT INTO deliveries(delivery_id, message_id, recipient_member_id, priority, state,
created_at_us, updated_at_us) VALUES(?, ?, ?, 'normal', 'pending', 2, 2)`, testDeliveryA, testMessageA, testMemberA)
	mustExec(t, db, `INSERT INTO deliveries(delivery_id, message_id, recipient_member_id, priority, state,
created_at_us, updated_at_us) VALUES(?, ?, ?, 'normal', 'pending', 2, 2)`, mailboxFixtureDelivery2, testMessageA, mailboxFixtureDismissed)
	mustExec(t, db, `INSERT INTO delivery_creation_sequences(delivery_id) VALUES(?), (?)`, testDeliveryA, mailboxFixtureDelivery2)
	digest := make([]byte, 32)
	mustExec(t, db, `INSERT INTO idempotency_records(project_id, actor_kind, actor_member_id, actor_scope, operation,
idempotency_key, request_digest_sha256, result_message_id, created_at_us)
VALUES(?, 'member', ?, ?, 'message.create', 'send-1', ?, ?, 1)`,
		testProjectA, testMemberA, "member:"+testMemberA, digest, testMessageA)
	mustExec(t, db, `INSERT INTO idempotency_records(project_id, actor_kind, actor_scope, operation,
idempotency_key, request_digest_sha256, result_delivery_id, created_at_us)
VALUES(?, 'operator', 'operator', 'delivery.redeliver', 'redeliver-1', ?, ?, 1)`, testProjectA, digest, testDeliveryA)
	mustExec(t, db, `INSERT INTO inbox_cursors(member_id, through_sequence, updated_at_us) VALUES(?, 1, 3)`, testMemberA)
	mustExec(t, db, `INSERT INTO member_dismissals(dismissal_id, member_id, kind, actor_scope, revision_confirmed,
delete_native_session, epoch_before, epoch_after, created_at_us, delivery_disposition, notice_disposition)
VALUES(?, ?, 'dismiss', 'operator', 1, 0, 1, 2, 4, 'p1_cancel_or_unknown', 'pending')`,
		mailboxFixtureDismissal, mailboxFixtureDismissed)
	mustExec(t, db, `INSERT INTO dismissal_affected_deliveries(dismissal_id, delivery_id, p1_outcome) VALUES(?, ?, 'cancelled')`,
		mailboxFixtureDismissal, mailboxFixtureDelivery2)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestMailboxMigrationDropsDeliveryStateAndKeepsHistory(t *testing.T) {
	store := openMigrationTestStore(t, testProjectA, openPreMailboxFixture(t))
	db := store.DB()

	assertSingleInt(t, db, "SELECT count(*) FROM schema_migrations",  26)
	assertSingleInt(t, db, "SELECT count(*) FROM pragma_foreign_key_check", 0)
	for _, table := range []string{"deliveries", "delivery_inputs", "delivery_input_deliveries",
		"delivery_input_start_keys", "delivery_creation_sequences", "inbox_cursors", "dismissal_affected_deliveries"} {
		assertSingleInt(t, db, "SELECT count(*) FROM sqlite_schema WHERE name = '"+table+"'", 0)
	}

	// History stays; read tracking starts empty (P-2).
	assertSingleInt(t, db, "SELECT count(*) FROM messages", 1)
	assertSingleInt(t, db, "SELECT count(*) FROM message_recipients", 2)
	assertSingleInt(t, db, "SELECT count(*) FROM mailbox_entries", 0)
	assertSingleInt(t, db, "SELECT count(*) FROM mailbox_notices", 0)

	// Redelivery idempotency is gone; message idempotency survives.
	assertSingleInt(t, db, "SELECT count(*) FROM idempotency_records", 1)
	assertSingleText(t, db, "SELECT idempotency_key FROM idempotency_records", "send-1")

	// The P1 dismissal keeps its recorded dispositions.
	assertSingleText(t, db, "SELECT delivery_disposition || '/' || notice_disposition FROM member_dismissals WHERE dismissal_id = '"+
		mailboxFixtureDismissal+"'", "p1_cancel_or_unknown/pending")
}

func TestMailboxMigrationMatchesFreshSchema(t *testing.T) {
	fresh := openTestStore(t, testProjectA, privateDBPath(t))
	upgraded := openMigrationTestStore(t, testProjectA, openPreMailboxFixture(t))
	want, got := schemaText(t, fresh.DB()), schemaText(t, upgraded.DB())
	if want != got {
		t.Fatalf("upgraded schema differs from fresh schema:\nfresh:\n%s\nupgraded:\n%s", want, got)
	}
}

func TestMailboxNoticeSchemaIsIdempotentAndPermanent(t *testing.T) {
	store := openTestStore(t, testProjectA, privateDBPath(t))
	db := store.DB()
	insertAgentMember(t, db, testMemberA, "notice-owner")
	mustExec(t, db, `INSERT INTO durable_events(event_id, event_type, schema_version, committed_at_us, actor_role,
affected_entity_type, affected_entity_id, payload_json)
VALUES('evt_00000000000000000000000000', 'notice.created', 1, 1, 'system', 'notice', 'ntc_00000000000000000000000000', '{}'),
      ('evt_00000000000000000000000004', 'notice.created', 1, 1, 'system', 'notice', 'ntc_00000000000000000000000004', '{}')`)
	insert := `INSERT INTO mailbox_notices(notice_id, owner_member_id, sequence, kind, identity_key, body_json, state, created_at_us)
VALUES(?, ?, ?, 'delivery_closed', ?, '{}', 'unread', 1)`
	mustExec(t, db, insert, "ntc_00000000000000000000000000", testMemberA, 1, "delivery_closed:msg_a:mem_b")
	// The identity key admits one notice, also through INSERT OR REPLACE.
	expectConstraint(t, db, insert, "ntc_00000000000000000000000004", testMemberA, 2, "delivery_closed:msg_a:mem_b")
	expectConstraint(t, db, `INSERT OR REPLACE INTO mailbox_notices(notice_id, owner_member_id, sequence, kind, identity_key,
body_json, state, created_at_us) VALUES('ntc_00000000000000000000000004', ?, 2, 'delivery_closed', 'delivery_closed:msg_a:mem_b', '{}', 'unread', 1)`, testMemberA)
	expectConstraint(t, db, `UPDATE mailbox_notices SET body_json = '{"x":1}'`)
	expectConstraint(t, db, `UPDATE mailbox_notices SET state = 'acknowledged'`)
	mustExec(t, db, `UPDATE mailbox_notices SET state = 'acknowledged', acknowledged_at_us = 2`)
	expectConstraint(t, db, `UPDATE mailbox_notices SET state = 'unread', acknowledged_at_us = NULL`)
	expectConstraint(t, db, `DELETE FROM mailbox_notices`)
}
