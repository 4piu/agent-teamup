-- teamup:rebuild
-- P2 mailbox delivery (dev-notes implementation/2026-10-10-p2-mailbox-plan).
-- Teamup is a central exchange: one mailbox entry per message recipient,
-- acknowledged by the recipient. Harness delivery rows, inputs and the inbox
-- watermark are gone. Read tracking starts empty: existing messages get no
-- entries and read as "not tracked" (owner decision, P-2).

DROP TABLE dismissal_affected_deliveries;
DROP TABLE delivery_input_start_keys;
DROP TABLE delivery_input_deliveries;
DROP TABLE delivery_inputs;
DROP TABLE delivery_creation_sequences;

-- Redelivery is gone, so are its idempotency rows and result column.
CREATE TABLE idempotency_records_new (
    idempotency_record_id INTEGER PRIMARY KEY,
    project_id            TEXT    NOT NULL
                                  REFERENCES project_metadata(project_id)
                                  ON DELETE RESTRICT,
    actor_kind            TEXT    NOT NULL CHECK (actor_kind IN ('operator', 'member')),
    actor_member_id       TEXT    REFERENCES members(member_id) ON DELETE RESTRICT,
    actor_scope           TEXT    NOT NULL CHECK (length(actor_scope) > 0),
    operation             TEXT    NOT NULL
                                  CHECK (operation IN ('channel.create', 'message.create')),
    idempotency_key       TEXT    NOT NULL
                                  CHECK (
                                      length(idempotency_key) BETWEEN 1 AND 128
                                      AND idempotency_key NOT GLOB '*[^A-Za-z0-9._~-]*'
                                  ),
    request_digest_sha256 BLOB    NOT NULL CHECK (length(request_digest_sha256) = 32),
    result_message_id     TEXT    REFERENCES messages(message_id) ON DELETE RESTRICT,
    result_channel_id     TEXT    REFERENCES channels(channel_id) ON DELETE RESTRICT,
    created_at_us         INTEGER NOT NULL CHECK (created_at_us >= 0),
    CHECK (
        (actor_kind = 'operator' AND actor_member_id IS NULL
                                 AND actor_scope = 'operator')
        OR
        (actor_kind = 'member' AND actor_member_id IS NOT NULL
                               AND actor_scope = 'member:' || actor_member_id)
    ),
    CHECK (
        (operation = 'message.create'
            AND actor_kind = 'member'
            AND result_message_id IS NOT NULL
            AND result_channel_id IS NULL)
        OR
        (operation = 'channel.create'
            AND result_message_id IS NULL
            AND result_channel_id IS NOT NULL)
    )
) STRICT;

INSERT INTO idempotency_records_new(
    idempotency_record_id, project_id, actor_kind, actor_member_id, actor_scope,
    operation, idempotency_key, request_digest_sha256, result_message_id,
    result_channel_id, created_at_us)
SELECT idempotency_record_id, project_id, actor_kind, actor_member_id, actor_scope,
       operation, idempotency_key, request_digest_sha256, result_message_id,
       result_channel_id, created_at_us
FROM idempotency_records WHERE operation <> 'delivery.redeliver';

DROP TABLE idempotency_records;
ALTER TABLE idempotency_records_new RENAME TO idempotency_records;

CREATE UNIQUE INDEX idempotency_records_scope
    ON idempotency_records (project_id, actor_scope, operation, idempotency_key);
CREATE INDEX idempotency_records_by_message
    ON idempotency_records (result_message_id)
    WHERE result_message_id IS NOT NULL;
CREATE INDEX idempotency_records_by_channel
    ON idempotency_records (result_channel_id)
    WHERE result_channel_id IS NOT NULL;

DROP TABLE deliveries;
DROP TABLE inbox_cursors;

-- Dismissals now close mailbox entries and create notices. P1 rows keep their
-- recorded values.
CREATE TABLE member_dismissals_new (
    dismissal_id          TEXT    PRIMARY KEY
                                  CHECK (
                                      length(dismissal_id) = 30
                                      AND substr(dismissal_id, 1, 4) = 'dsm_'
                                      AND substr(dismissal_id, 5) NOT GLOB
                                          '*[^0123456789abcdefghjkmnpqrstvwxyz]*'
                                  ),
    member_id             TEXT    NOT NULL UNIQUE REFERENCES agent_members(member_id) ON DELETE RESTRICT,
    kind                  TEXT    NOT NULL CHECK (kind IN ('dismiss', 'leave', 'legacy')),
    actor_scope           TEXT,
    revision_confirmed    INTEGER CHECK (revision_confirmed IS NULL OR revision_confirmed >= 1),
    delete_native_session INTEGER CHECK (delete_native_session IN (0, 1)),
    epoch_before          INTEGER CHECK (epoch_before IS NULL OR epoch_before >= 1),
    epoch_after           INTEGER CHECK (epoch_after IS NULL OR epoch_after >= 2),
    created_at_us         INTEGER NOT NULL CHECK (created_at_us >= 0),
    delivery_disposition  TEXT    NOT NULL
                                  CHECK (delivery_disposition IN ('p1_cancel_or_unknown', 'entries_closed', 'not_recorded')),
    notice_disposition    TEXT    NOT NULL CHECK (notice_disposition IN ('pending', 'created', 'not_recorded')),
    CHECK (
        (kind = 'legacy' AND actor_scope IS NULL AND delete_native_session IS NULL
                         AND epoch_before IS NULL AND epoch_after IS NULL
                         AND delivery_disposition = 'not_recorded' AND notice_disposition = 'not_recorded')
        OR
        (kind <> 'legacy' AND actor_scope IS NOT NULL AND delete_native_session IS NOT NULL
                          AND epoch_before IS NOT NULL AND epoch_after = epoch_before + 1
                          AND delivery_disposition <> 'not_recorded' AND notice_disposition <> 'not_recorded')
    ),
    CHECK ((kind = 'dismiss') = (revision_confirmed IS NOT NULL))
) STRICT;

INSERT INTO member_dismissals_new SELECT * FROM member_dismissals;
DROP TABLE member_dismissals;
ALTER TABLE member_dismissals_new RENAME TO member_dismissals;

-- One entry per (message, recipient). Identity never changes; state moves
-- only from unread. channel_id, sequence and priority copy the message so the
-- inbox, its summary and the reminder read one index.
CREATE TABLE mailbox_entries (
    message_id          TEXT    NOT NULL,
    recipient_member_id TEXT    NOT NULL,
    channel_id          TEXT    NOT NULL REFERENCES channels(channel_id) ON DELETE RESTRICT,
    sequence            INTEGER NOT NULL CHECK (sequence >= 1),
    priority            TEXT    NOT NULL CHECK (priority IN ('normal', 'priority')),
    state               TEXT    NOT NULL CHECK (state IN ('unread', 'acknowledged', 'closed')),
    acknowledged_at_us  INTEGER CHECK (acknowledged_at_us IS NULL OR acknowledged_at_us >= 0),
    closed_reason       TEXT    CHECK (closed_reason IS NULL
                                       OR closed_reason IN ('recipient_dismissed', 'channel_deleted')),
    closed_at_us        INTEGER CHECK (closed_at_us IS NULL OR closed_at_us >= 0),
    PRIMARY KEY (message_id, recipient_member_id),
    FOREIGN KEY (message_id, recipient_member_id)
        REFERENCES message_recipients(message_id, recipient_member_id)
        ON DELETE RESTRICT,
    CHECK (
        (state = 'unread' AND acknowledged_at_us IS NULL AND closed_reason IS NULL AND closed_at_us IS NULL)
        OR (state = 'acknowledged' AND acknowledged_at_us IS NOT NULL AND closed_reason IS NULL AND closed_at_us IS NULL)
        OR (state = 'closed' AND acknowledged_at_us IS NULL AND closed_reason IS NOT NULL AND closed_at_us IS NOT NULL)
    )
) STRICT, WITHOUT ROWID;

CREATE INDEX mailbox_entries_by_recipient
    ON mailbox_entries (recipient_member_id, state, sequence);

-- INSERT OR REPLACE would delete a row without firing delete triggers.
CREATE TRIGGER mailbox_entries_never_replaced
BEFORE INSERT ON mailbox_entries
WHEN EXISTS (SELECT 1 FROM mailbox_entries
             WHERE message_id = NEW.message_id AND recipient_member_id = NEW.recipient_member_id)
BEGIN
    SELECT RAISE(ABORT, 'mailbox entry already exists');
END;

CREATE TRIGGER mailbox_entries_identity_immutable
BEFORE UPDATE OF message_id, recipient_member_id, channel_id, sequence, priority ON mailbox_entries
BEGIN
    SELECT RAISE(ABORT, 'mailbox entry identity is immutable');
END;

CREATE TRIGGER mailbox_entries_state_forward
BEFORE UPDATE OF state, acknowledged_at_us, closed_reason, closed_at_us ON mailbox_entries
WHEN OLD.state <> 'unread'
BEGIN
    SELECT RAISE(ABORT, 'mailbox entry state is final');
END;

-- Only the channel purge deletes entries, and it closes them first.
CREATE TRIGGER mailbox_entries_delete_closed_only
BEFORE DELETE ON mailbox_entries
WHEN OLD.state = 'unread'
BEGIN
    SELECT RAISE(ABORT, 'an unread mailbox entry must be closed before it is deleted');
END;

-- Private notices: never chat, read and acknowledged through the inbox. The
-- identity key makes creation idempotent; the body is self-contained because
-- its message may be purged.
CREATE TABLE mailbox_notices (
    notice_id          TEXT    PRIMARY KEY
                               CHECK (
                                   length(notice_id) = 30
                                   AND substr(notice_id, 1, 4) = 'ntc_'
                                   AND substr(notice_id, 5) NOT GLOB
                                       '*[^0123456789abcdefghjkmnpqrstvwxyz]*'
                               ),
    owner_member_id    TEXT    NOT NULL REFERENCES members(member_id) ON DELETE RESTRICT,
    sequence           INTEGER NOT NULL UNIQUE
                               REFERENCES durable_events(sequence) ON DELETE RESTRICT,
    kind               TEXT    NOT NULL CHECK (kind IN ('delivery_closed')),
    identity_key       TEXT    NOT NULL UNIQUE CHECK (length(identity_key) > 0),
    body_json          TEXT    NOT NULL CHECK (json_valid(body_json) AND json_type(body_json) = 'object'),
    state              TEXT    NOT NULL CHECK (state IN ('unread', 'acknowledged')),
    created_at_us      INTEGER NOT NULL CHECK (created_at_us >= 0),
    acknowledged_at_us INTEGER CHECK (acknowledged_at_us IS NULL OR acknowledged_at_us >= 0),
    CHECK ((state = 'unread') = (acknowledged_at_us IS NULL))
) STRICT;

CREATE INDEX mailbox_notices_by_owner
    ON mailbox_notices (owner_member_id, state, sequence);

CREATE TRIGGER mailbox_notices_never_replaced
BEFORE INSERT ON mailbox_notices
WHEN EXISTS (SELECT 1 FROM mailbox_notices
             WHERE notice_id = NEW.notice_id OR identity_key = NEW.identity_key OR sequence = NEW.sequence)
BEGIN
    SELECT RAISE(ABORT, 'mailbox notice already exists');
END;

CREATE TRIGGER mailbox_notices_identity_immutable
BEFORE UPDATE OF notice_id, owner_member_id, sequence, kind, identity_key, body_json, created_at_us ON mailbox_notices
BEGIN
    SELECT RAISE(ABORT, 'mailbox notice identity is immutable');
END;

CREATE TRIGGER mailbox_notices_state_forward
BEFORE UPDATE OF state, acknowledged_at_us ON mailbox_notices
WHEN OLD.state <> 'unread'
BEGIN
    SELECT RAISE(ABORT, 'mailbox notice state is final');
END;

CREATE TRIGGER mailbox_notices_never_deleted
BEFORE DELETE ON mailbox_notices
BEGIN
    SELECT RAISE(ABORT, 'mailbox notices are never deleted');
END;
