-- REPLYFROM: reply obligation is immutable admission data, separate from Seen
-- and Replied. Existing deadlines retain their original recipient obligations.
ALTER TABLE message_receipts ADD COLUMN owes_reply INTEGER NOT NULL DEFAULT 0 CHECK (owes_reply IN (0, 1));
UPDATE message_receipts SET owes_reply=1
WHERE EXISTS (SELECT 1 FROM messages m WHERE m.message_id=message_receipts.message_id
              AND m.reply_by_us IS NOT NULL AND m.sender_member_id<>message_receipts.member_id);
