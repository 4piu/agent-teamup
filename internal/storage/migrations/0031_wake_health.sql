DROP TRIGGER mailbox_notices_never_replaced;
DROP TRIGGER mailbox_notices_identity_immutable;
DROP TRIGGER mailbox_notices_state_forward;
DROP TRIGGER mailbox_notices_never_deleted;
DROP INDEX mailbox_notices_by_owner;
ALTER TABLE mailbox_notices RENAME TO mailbox_notices_v30;

CREATE TABLE mailbox_notices (
    notice_id TEXT PRIMARY KEY CHECK(length(notice_id)=30 AND substr(notice_id,1,4)='ntc_' AND substr(notice_id,5) NOT GLOB '*[^0123456789abcdefghjkmnpqrstvwxyz]*'),
    owner_member_id TEXT NOT NULL REFERENCES members(member_id) ON DELETE RESTRICT,
    sequence INTEGER NOT NULL UNIQUE REFERENCES durable_events(sequence) ON DELETE RESTRICT,
    kind TEXT NOT NULL CHECK(kind IN ('delivery_closed','wake_health')),
    identity_key TEXT NOT NULL UNIQUE CHECK(length(identity_key)>0),
    body_json TEXT NOT NULL CHECK(json_valid(body_json) AND json_type(body_json)='object'),
    state TEXT NOT NULL CHECK(state IN ('unread','acknowledged')),
    created_at_us INTEGER NOT NULL CHECK(created_at_us>=0),
    acknowledged_at_us INTEGER CHECK(acknowledged_at_us IS NULL OR acknowledged_at_us>=0),
    wake_covered_at_us INTEGER CHECK(wake_covered_at_us IS NULL OR wake_covered_at_us>=0),
    CHECK((state='unread')=(acknowledged_at_us IS NULL))
) STRICT;
INSERT INTO mailbox_notices SELECT * FROM mailbox_notices_v30;
DROP TABLE mailbox_notices_v30;
CREATE INDEX mailbox_notices_by_owner ON mailbox_notices(owner_member_id,state,sequence);
CREATE TRIGGER mailbox_notices_never_replaced BEFORE INSERT ON mailbox_notices WHEN EXISTS(SELECT 1 FROM mailbox_notices WHERE notice_id=NEW.notice_id OR identity_key=NEW.identity_key OR sequence=NEW.sequence) BEGIN SELECT RAISE(ABORT,'mailbox notice already exists'); END;
CREATE TRIGGER mailbox_notices_identity_immutable BEFORE UPDATE OF notice_id,owner_member_id,sequence,kind,identity_key,body_json,created_at_us ON mailbox_notices BEGIN SELECT RAISE(ABORT,'mailbox notice identity is immutable'); END;
CREATE TRIGGER mailbox_notices_state_forward BEFORE UPDATE OF state,acknowledged_at_us ON mailbox_notices WHEN OLD.state<>'unread' BEGIN SELECT RAISE(ABORT,'mailbox notice state is final'); END;
CREATE TRIGGER mailbox_notices_never_deleted BEFORE DELETE ON mailbox_notices BEGIN SELECT RAISE(ABORT,'mailbox notices are never deleted'); END;

CREATE TABLE wake_correlations (
    member_id TEXT NOT NULL REFERENCES members(member_id) ON DELETE CASCADE,
    session_id TEXT NOT NULL REFERENCES logical_sessions(session_id) ON DELETE CASCADE,
    kind TEXT NOT NULL CHECK(kind IN ('normal','priority')),
    wake_id TEXT PRIMARY KEY,
    armed_at_us INTEGER CHECK(armed_at_us IS NULL OR armed_at_us >= 0),
    received_at_us INTEGER CHECK(received_at_us IS NULL OR received_at_us >= 0),
    terminal_stage TEXT CHECK(terminal_stage IS NULL OR terminal_stage IN ('succeeded','failed','uncertain')),
    terminal_reason TEXT
) STRICT;
CREATE UNIQUE INDEX wake_correlations_one_pending_kind ON wake_correlations(member_id,session_id,kind)
WHERE received_at_us IS NULL AND terminal_stage IS NULL;

CREATE TABLE wake_health (
    member_id TEXT PRIMARY KEY REFERENCES members(member_id) ON DELETE CASCADE,
    state TEXT NOT NULL CHECK(state IN ('failed','uncertain','stalled')),
    incident_id TEXT NOT NULL UNIQUE,
    reason TEXT NOT NULL,
    opened_at_us INTEGER NOT NULL CHECK(opened_at_us >= 0),
    updated_at_us INTEGER NOT NULL CHECK(updated_at_us >= opened_at_us),
    opened_by_session_id TEXT NOT NULL
) STRICT;

CREATE TABLE wake_report_replays (
    report_id TEXT PRIMARY KEY,
    member_id TEXT NOT NULL REFERENCES members(member_id) ON DELETE CASCADE,
    session_id TEXT NOT NULL,
    wake_id TEXT NOT NULL,
    stage TEXT NOT NULL CHECK(stage IN ('received','succeeded','failed','uncertain')),
    reason TEXT NOT NULL,
    created_at_us INTEGER NOT NULL CHECK(created_at_us >= 0)
) STRICT;
