-- A human's own status: available, busy or away, which they set, plus whether
-- an away was set automatically by inactivity. It informs the room only and
-- is independent of presence. Agents keep available and never change it.
ALTER TABLE members ADD COLUMN human_status TEXT NOT NULL DEFAULT 'available'
    CHECK (human_status IN ('available', 'busy', 'away'));
ALTER TABLE members ADD COLUMN human_status_automatic INTEGER NOT NULL DEFAULT 0
    CHECK (human_status_automatic IN (0, 1)
           AND (human_status_automatic = 0 OR human_status = 'away'));
ALTER TABLE members ADD COLUMN human_status_updated_at_us INTEGER
    CHECK (human_status_updated_at_us IS NULL OR human_status_updated_at_us >= 0);
