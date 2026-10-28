-- The connector owns the contents; the room stores exact bytes and a CAS revision.
CREATE TABLE client_records (
    member_id TEXT PRIMARY KEY REFERENCES members(member_id),
    revision INTEGER NOT NULL,
    body BLOB NOT NULL
) STRICT;

-- Immutable admission sequence on the recipient side keeps selection independent
-- of receipts and makes the member's waiting range one indexed scan.
ALTER TABLE message_recipients ADD COLUMN accepted_sequence INTEGER NOT NULL DEFAULT 0;
UPDATE message_recipients SET accepted_sequence = (
    SELECT accepted_sequence FROM messages WHERE messages.message_id = message_recipients.message_id
);
CREATE INDEX message_recipients_member_sequence
    ON message_recipients(recipient_member_id, accepted_sequence);
ALTER TABLE agent_members ADD COLUMN mail_paused INTEGER NOT NULL DEFAULT 0;
