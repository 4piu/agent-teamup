-- ROOMSCALE: the room's per-person reads cost one page at any history size. Three
-- values are written at admission (the receipt's channel, the mention's sequence,
-- a reply's original sender) so unread counts, Mentions and replies read an index.
ALTER TABLE message_receipts ADD COLUMN channel_id TEXT;
UPDATE message_receipts SET channel_id=(SELECT m.channel_id FROM messages m WHERE m.message_id=message_receipts.message_id);

DROP TRIGGER message_mentions_immutable;
ALTER TABLE message_mentions ADD COLUMN accepted_sequence INTEGER;
UPDATE message_mentions SET accepted_sequence=(SELECT m.accepted_sequence FROM messages m WHERE m.message_id=message_mentions.message_id);
CREATE TRIGGER message_mentions_immutable
BEFORE UPDATE ON message_mentions
BEGIN
    SELECT RAISE(ABORT, 'message mentions are immutable');
END;

ALTER TABLE messages ADD COLUMN reply_to_sender_member_id TEXT;
UPDATE messages SET reply_to_sender_member_id=(SELECT o.sender_member_id FROM messages o WHERE o.message_id=messages.reply_to_message_id)
 WHERE reply_to_message_id IS NOT NULL;

CREATE INDEX message_receipts_unseen_channel ON message_receipts (member_id, channel_id, accepted_sequence) WHERE seen_at_us IS NULL;
CREATE INDEX message_mentions_by_target_sequence ON message_mentions (kind, target_id, accepted_sequence);
CREATE INDEX messages_by_reply_sender ON messages (reply_to_sender_member_id, accepted_sequence) WHERE reply_to_sender_member_id IS NOT NULL;
DROP INDEX message_mentions_by_target;
