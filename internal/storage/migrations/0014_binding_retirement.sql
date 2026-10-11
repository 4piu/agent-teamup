-- Retirement fences a manager binding without discarding its history.
ALTER TABLE worker_bindings ADD COLUMN retired_at_us INTEGER
    CHECK (retired_at_us IS NULL OR retired_at_us >= 0);
ALTER TABLE worker_bindings ADD COLUMN retirement_reason TEXT
    CHECK ((retired_at_us IS NULL AND retirement_reason IS NULL)
        OR (retired_at_us IS NOT NULL AND retirement_reason IS 'remove'));

-- An operator can remove a local binding before registration commits. Keep
-- that fence separately rather than inventing registration provenance.
CREATE TABLE worker_binding_tombstones (
    binding_id TEXT PRIMARY KEY CHECK (length(binding_id) BETWEEN 1 AND 256
                                      AND instr(binding_id, char(0)) = 0),
    service_id TEXT NOT NULL CHECK (length(service_id) > 0),
    retired_at_us INTEGER NOT NULL CHECK (retired_at_us >= 0),
    retirement_reason TEXT NOT NULL CHECK (retirement_reason = 'remove')
) STRICT;

CREATE TRIGGER worker_binding_tombstones_no_update BEFORE UPDATE ON worker_binding_tombstones
BEGIN SELECT RAISE(ABORT, 'binding retirement is immutable'); END;
CREATE TRIGGER worker_binding_tombstones_no_delete BEFORE DELETE ON worker_binding_tombstones
BEGIN SELECT RAISE(ABORT, 'binding retirement is retained'); END;
CREATE TRIGGER worker_binding_tombstones_no_replace BEFORE INSERT ON worker_binding_tombstones
WHEN EXISTS (SELECT 1 FROM worker_binding_tombstones WHERE binding_id = NEW.binding_id)
BEGIN SELECT RAISE(ABORT, 'binding retirement already exists'); END;
CREATE TRIGGER worker_binding_tombstones_no_registered BEFORE INSERT ON worker_binding_tombstones
WHEN EXISTS (SELECT 1 FROM worker_bindings WHERE binding_id = NEW.binding_id)
BEGIN SELECT RAISE(ABORT, 'registered binding must retire in place'); END;

CREATE TRIGGER worker_bindings_no_retired_insert BEFORE INSERT ON worker_bindings
WHEN EXISTS (SELECT 1 FROM worker_binding_tombstones WHERE binding_id = NEW.binding_id)
  OR EXISTS (SELECT 1 FROM worker_bindings WHERE binding_id = NEW.binding_id AND retired_at_us IS NOT NULL)
BEGIN SELECT RAISE(ABORT, 'binding is retired'); END;
CREATE TRIGGER worker_bindings_retirement_immutable BEFORE UPDATE ON worker_bindings
WHEN OLD.retired_at_us IS NOT NULL AND (
    NEW.binding_id IS NOT OLD.binding_id OR NEW.service_id IS NOT OLD.service_id
    OR NEW.retired_at_us IS NOT OLD.retired_at_us OR NEW.retirement_reason IS NOT OLD.retirement_reason
    OR NEW.member_id IS NOT OLD.member_id OR NEW.member_epoch IS NOT OLD.member_epoch
    OR NEW.subject_namespace IS NOT OLD.subject_namespace OR NEW.subject_value IS NOT OLD.subject_value)
BEGIN SELECT RAISE(ABORT, 'retired binding identity is immutable'); END;
CREATE TRIGGER worker_bindings_retirement_retained BEFORE DELETE ON worker_bindings
WHEN OLD.retired_at_us IS NOT NULL
BEGIN SELECT RAISE(ABORT, 'retired binding is retained'); END;
CREATE TRIGGER worker_bindings_no_tombstone_update BEFORE UPDATE OF binding_id ON worker_bindings
WHEN EXISTS (SELECT 1 FROM worker_binding_tombstones WHERE binding_id = NEW.binding_id)
BEGIN SELECT RAISE(ABORT, 'binding is retired'); END;

CREATE TABLE control_result_conflicts (
    conflict_id INTEGER PRIMARY KEY,
    control_id TEXT NOT NULL REFERENCES control_outbox(control_id) ON DELETE RESTRICT,
    service_session_id TEXT NOT NULL,
    result_json TEXT NOT NULL CHECK (json_valid(result_json) AND json_type(result_json) = 'object'),
    created_at_us INTEGER NOT NULL CHECK (created_at_us >= 0)
) STRICT;
CREATE TRIGGER control_result_conflicts_no_update BEFORE UPDATE ON control_result_conflicts
BEGIN SELECT RAISE(ABORT, 'control result conflict is immutable'); END;
CREATE TRIGGER control_result_conflicts_no_delete BEFORE DELETE ON control_result_conflicts
BEGIN SELECT RAISE(ABORT, 'control result conflict is retained'); END;
CREATE TRIGGER control_result_conflicts_no_replace BEFORE INSERT ON control_result_conflicts
WHEN EXISTS (SELECT 1 FROM control_result_conflicts WHERE conflict_id = NEW.conflict_id)
BEGIN SELECT RAISE(ABORT, 'control result conflict already exists'); END;

CREATE TRIGGER control_outbox_consumption_immutable BEFORE UPDATE OF consumed_at_us ON control_outbox
WHEN OLD.consumed_at_us IS NOT NULL AND NEW.consumed_at_us IS NOT OLD.consumed_at_us
BEGIN SELECT RAISE(ABORT, 'control consumption is immutable'); END;
CREATE TRIGGER control_outbox_result_immutable BEFORE UPDATE OF result_json ON control_outbox
WHEN OLD.result_json IS NOT NULL AND NEW.result_json IS NOT OLD.result_json
BEGIN SELECT RAISE(ABORT, 'control result is immutable'); END;
CREATE TRIGGER control_outbox_final_retained BEFORE DELETE ON control_outbox
WHEN OLD.consumed_at_us IS NOT NULL OR OLD.result_json IS NOT NULL
BEGIN SELECT RAISE(ABORT, 'consumed control is retained'); END;
CREATE TRIGGER control_outbox_no_final_replace BEFORE INSERT ON control_outbox
WHEN EXISTS (SELECT 1 FROM control_outbox
             WHERE (control_id = NEW.control_id OR (binding_id = NEW.binding_id AND dismissal_id = NEW.dismissal_id))
               AND (consumed_at_us IS NOT NULL OR result_json IS NOT NULL))
BEGIN SELECT RAISE(ABORT, 'consumed control already exists'); END;
