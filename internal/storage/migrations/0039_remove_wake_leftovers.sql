-- P4f: remove obsolete wake coverage and the old health notice kind.
ALTER TABLE mailbox_entries DROP COLUMN wake_covered_at_us;
DROP TRIGGER mailbox_notices_never_replaced;
DROP TRIGGER mailbox_notices_identity_immutable;
DROP TRIGGER mailbox_notices_state_forward;
DROP TRIGGER mailbox_notices_never_deleted;
DROP INDEX mailbox_notices_by_owner;
CREATE TABLE mailbox_notices_new (
 notice_id TEXT PRIMARY KEY CHECK(length(notice_id)=30 AND substr(notice_id,1,4)='ntc_' AND substr(notice_id,5) NOT GLOB '*[^0123456789abcdefghjkmnpqrstvwxyz]*'),
 owner_member_id TEXT NOT NULL REFERENCES members(member_id) ON DELETE RESTRICT,
 sequence INTEGER NOT NULL UNIQUE REFERENCES durable_events(sequence) ON DELETE RESTRICT,
 kind TEXT NOT NULL CHECK(kind IN ('delivery_closed','reply_requested','reply_overdue')),
 identity_key TEXT NOT NULL UNIQUE CHECK(length(identity_key)>0),
 body_json TEXT NOT NULL CHECK(json_valid(body_json) AND json_type(body_json)='object'),
 state TEXT NOT NULL CHECK(state IN ('unread','acknowledged')),
 created_at_us INTEGER NOT NULL CHECK(created_at_us>=0), acknowledged_at_us INTEGER CHECK(acknowledged_at_us IS NULL OR acknowledged_at_us>=0),
 CHECK((state='unread')=(acknowledged_at_us IS NULL))
) STRICT;
INSERT INTO mailbox_notices_new (notice_id,owner_member_id,sequence,kind,identity_key,body_json,state,created_at_us,acknowledged_at_us) SELECT notice_id,owner_member_id,sequence,kind,identity_key,body_json,state,created_at_us,acknowledged_at_us FROM mailbox_notices WHERE kind<>'wake_health';
DROP TABLE mailbox_notices;
ALTER TABLE mailbox_notices_new RENAME TO mailbox_notices;
CREATE INDEX mailbox_notices_by_owner ON mailbox_notices(owner_member_id,state,sequence);
CREATE TRIGGER mailbox_notices_never_replaced BEFORE INSERT ON mailbox_notices WHEN EXISTS(SELECT 1 FROM mailbox_notices WHERE notice_id=NEW.notice_id OR identity_key=NEW.identity_key OR sequence=NEW.sequence) BEGIN SELECT RAISE(ABORT,'mailbox notice already exists'); END;
CREATE TRIGGER mailbox_notices_identity_immutable BEFORE UPDATE OF notice_id,owner_member_id,sequence,kind,identity_key,body_json,created_at_us ON mailbox_notices BEGIN SELECT RAISE(ABORT,'mailbox notice identity is immutable'); END;
CREATE TRIGGER mailbox_notices_state_forward BEFORE UPDATE OF state,acknowledged_at_us ON mailbox_notices WHEN OLD.state<>'unread' BEGIN SELECT RAISE(ABORT,'mailbox notice state is final'); END;
CREATE TRIGGER mailbox_notices_never_deleted BEFORE DELETE ON mailbox_notices BEGIN SELECT RAISE(ABORT,'mailbox notices are never deleted'); END;
