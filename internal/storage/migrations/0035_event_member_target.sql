-- A durable event may be addressed to one member (a per-member delivery
-- override changed that member's effective settings). Like target_service_id,
-- NULL means the event is not addressed to a member.
ALTER TABLE durable_events ADD COLUMN target_member_id TEXT;
