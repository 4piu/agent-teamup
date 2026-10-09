-- S1 server activation: durable manager work holds.
--
-- A service records one row per ownership episode before any native effect,
-- and releases it only on that episode's proven settlement. An open row keeps
-- an otherwise idle server up. Released rows are tombstones: a released or
-- tombstoned hold_id can never be opened again. There is no foreign key to the
-- plugin tables, because a hold outlives a disabled or uninstalled plugin.
CREATE TABLE service_work_holds (
    service_id     TEXT    NOT NULL CHECK (length(service_id) BETWEEN 1 AND 256),
    hold_id        TEXT    NOT NULL CHECK (length(hold_id) BETWEEN 1 AND 210),
    created_at_us  INTEGER NOT NULL CHECK (created_at_us >= 0),
    released_at_us INTEGER CHECK (released_at_us IS NULL OR released_at_us >= created_at_us),
    PRIMARY KEY (service_id, hold_id)
) STRICT;

CREATE INDEX service_work_holds_open ON service_work_holds (service_id)
    WHERE released_at_us IS NULL;
