ALTER TABLE mailbox_entries ADD COLUMN wake_covered_at_us INTEGER CHECK (wake_covered_at_us IS NULL OR wake_covered_at_us >= 0);
ALTER TABLE mailbox_entries DROP COLUMN low_woken;
ALTER TABLE mailbox_notices ADD COLUMN wake_covered_at_us INTEGER CHECK (wake_covered_at_us IS NULL OR wake_covered_at_us >= 0);
