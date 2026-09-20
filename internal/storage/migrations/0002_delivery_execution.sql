-- Stable public creation cursors and execution-oriented delivery indexes.
--
-- Delivery state changes do not change creation order. AUTOINCREMENT prevents
-- a cursor from being reused if durable deletion is introduced later.
CREATE TABLE delivery_creation_sequences (
    sequence    INTEGER PRIMARY KEY AUTOINCREMENT,
    delivery_id TEXT    NOT NULL UNIQUE
                        REFERENCES deliveries(delivery_id) ON DELETE RESTRICT
) STRICT;

-- Migration-1 databases may already contain initial delivery rows. Give them
-- one deterministic order before new writes begin. The random ID is only a
-- migration-time tie breaker for equal microsecond timestamps; it is never a
-- public pagination token.
INSERT INTO delivery_creation_sequences(delivery_id)
SELECT delivery_id
FROM deliveries
ORDER BY created_at_us, delivery_id;

CREATE INDEX deliveries_by_state_created
    ON deliveries (state, created_at_us, delivery_id);

CREATE INDEX deliveries_by_recipient_state_created
    ON deliveries (recipient_member_id, state, created_at_us, delivery_id);

CREATE INDEX deliveries_executing_by_session
    ON deliveries (executing_session_id, delivery_id)
    WHERE state = 'executing';

-- Transactional-code invariant: every delivery created after this migration
-- inserts exactly one delivery_creation_sequences row before commit.
