-- teamup:rebuild
-- P6-1 room records (R-1, R-10, R-14, R-15, R-17, R-33, R-40).
-- P4a-2 supplies mail_paused in 0036. Auto-compact belongs to P6-2.
ALTER TABLE agent_members ADD COLUMN control_mode TEXT NOT NULL DEFAULT 'byoc' CHECK (control_mode IN ('byoc','managed'));

CREATE TABLE worker_reports (
  member_id TEXT PRIMARY KEY REFERENCES members(member_id) ON DELETE RESTRICT,
  adapter TEXT NOT NULL CHECK (adapter IN ('claude-stream-json','codex-app-server','copilot-acp','opencode-service')),
  host_id TEXT NOT NULL CHECK (length(host_id)=30 AND substr(host_id,1,4)='svc_' AND substr(host_id,5) NOT GLOB '*[^0123456789abcdefghjkmnpqrstvwxyz]*'),
  state TEXT NOT NULL CHECK (state IN ('starting','running','recovering','stopped','needs_you')),
  sub_state TEXT CHECK (sub_state IS NULL OR sub_state IN ('idle','busy')),
  reason TEXT,
  detail_json TEXT NOT NULL CHECK (json_valid(detail_json) AND json_type(detail_json)='object'),
  reported_at_us INTEGER NOT NULL CHECK (reported_at_us >= 0),
  CHECK ((state = 'running') = (sub_state IS NOT NULL))
) STRICT;

CREATE TABLE worker_commands (
  command_id TEXT PRIMARY KEY CHECK (length(command_id)=30 AND substr(command_id,1,4)='cmd_' AND substr(command_id,5) NOT GLOB '*[^0123456789abcdefghjkmnpqrstvwxyz]*'),
  member_id TEXT NOT NULL REFERENCES members(member_id) ON DELETE RESTRICT,
  kind TEXT NOT NULL CHECK (kind IN ('create','add_existing','pause','resume','start','stop','clear','compact','change_model','stop_task','remove')),
  args_json TEXT NOT NULL CHECK (json_valid(args_json) AND json_type(args_json)='object'),
  rebind_from_namespace TEXT,
  rebind_from_value TEXT,
  sender_kind TEXT NOT NULL CHECK (sender_kind IN ('member','operator')),
  sender_member_id TEXT REFERENCES members(member_id) ON DELETE RESTRICT,
  idempotency_key TEXT NOT NULL CHECK (length(idempotency_key) BETWEEN 1 AND 128 AND idempotency_key NOT GLOB '*[^A-Za-z0-9._~-]*'),
  state TEXT NOT NULL CHECK (state IN ('pending','done','refused','failed','unknown')),
  result_text TEXT CHECK (result_text IS NULL OR length(result_text) <= 4096),
  result_json TEXT CHECK (result_json IS NULL OR json_valid(result_json)),
  target_host_id TEXT CHECK (target_host_id IS NULL OR (length(target_host_id)=30 AND substr(target_host_id,1,4)='svc_' AND substr(target_host_id,5) NOT GLOB '*[^0123456789abcdefghjkmnpqrstvwxyz]*')),
  admitted_session_id TEXT,
  dispatched_session_id TEXT,
  created_at_us INTEGER NOT NULL CHECK (created_at_us >= 0),
  updated_at_us INTEGER NOT NULL CHECK (updated_at_us >= created_at_us),
  CHECK ((rebind_from_namespace IS NULL) = (rebind_from_value IS NULL)),
  CHECK (kind IN ('create','clear') OR rebind_from_value IS NULL),
  CHECK ((sender_kind = 'member') = (sender_member_id IS NOT NULL)),
  CHECK ((state = 'pending') = (result_text IS NULL)),
  UNIQUE (sender_kind, sender_member_id, idempotency_key)
) STRICT;
CREATE UNIQUE INDEX worker_commands_operator_key ON worker_commands (sender_kind, idempotency_key) WHERE sender_member_id IS NULL;
CREATE INDEX worker_commands_open ON worker_commands (created_at_us DESC, command_id DESC) WHERE state = 'pending' OR (kind = 'remove' AND state = 'failed');
CREATE INDEX worker_commands_history ON worker_commands (member_id, created_at_us DESC);
CREATE INDEX worker_commands_pending ON worker_commands (target_host_id, created_at_us) WHERE state = 'pending';

CREATE TABLE host_reports (
  host_id TEXT PRIMARY KEY CHECK (length(host_id)=30 AND substr(host_id,1,4)='svc_' AND substr(host_id,5) NOT GLOB '*[^0123456789abcdefghjkmnpqrstvwxyz]*'),
  default_folder TEXT NOT NULL CHECK (length(default_folder) BETWEEN 1 AND 4096),
  adapters_json TEXT NOT NULL CHECK (json_valid(adapters_json) AND json_type(adapters_json)='array'),
  reported_at_us INTEGER NOT NULL CHECK (reported_at_us >= 0)
) STRICT;

CREATE TABLE member_dismissals_new (
    dismissal_id          TEXT    PRIMARY KEY
                                  CHECK (
                                      length(dismissal_id) = 30
                                      AND substr(dismissal_id, 1, 4) = 'dsm_'
                                      AND substr(dismissal_id, 5) NOT GLOB
                                          '*[^0123456789abcdefghjkmnpqrstvwxyz]*'
                                  ),
    member_id             TEXT    NOT NULL UNIQUE REFERENCES agent_members(member_id) ON DELETE RESTRICT,
    kind                  TEXT    NOT NULL CHECK (kind IN ('dismiss', 'leave', 'legacy', 'remove', 'system')),
    actor_scope           TEXT,
    revision_confirmed    INTEGER CHECK (revision_confirmed IS NULL OR revision_confirmed >= 1),
    delete_native_session INTEGER CHECK (delete_native_session IN (0, 1)),
    epoch_before          INTEGER CHECK (epoch_before IS NULL OR epoch_before >= 1),
    epoch_after           INTEGER CHECK (epoch_after IS NULL OR epoch_after >= 2),
    command_id            TEXT REFERENCES worker_commands(command_id) ON DELETE RESTRICT,
    created_at_us         INTEGER NOT NULL CHECK (created_at_us >= 0),
    delivery_disposition  TEXT    NOT NULL
                                  CHECK (delivery_disposition IN ('p1_cancel_or_unknown', 'entries_closed', 'not_recorded')),
    notice_disposition    TEXT    NOT NULL CHECK (notice_disposition IN ('pending', 'created', 'not_recorded')),
    CHECK (
        (kind = 'legacy' AND actor_scope IS NULL AND delete_native_session IS NULL
                         AND epoch_before IS NULL AND epoch_after IS NULL
                         AND delivery_disposition = 'not_recorded' AND notice_disposition = 'not_recorded')
        OR
        (kind <> 'legacy' AND actor_scope IS NOT NULL AND delete_native_session IS NOT NULL
                          AND epoch_before IS NOT NULL AND epoch_after = epoch_before + 1
                          AND delivery_disposition <> 'not_recorded' AND notice_disposition <> 'not_recorded')
    ),
    CHECK (kind <> 'system' OR (actor_scope = 'system' AND delete_native_session = 0)),
    CHECK ((kind = 'dismiss') = (revision_confirmed IS NOT NULL)),
    CHECK ((kind IN ('remove', 'system')) = (command_id IS NOT NULL))
) STRICT;

INSERT INTO member_dismissals_new(
 dismissal_id, member_id, kind, actor_scope, revision_confirmed, delete_native_session,
 epoch_before, epoch_after, created_at_us, delivery_disposition, notice_disposition)
SELECT dismissal_id, member_id, kind, actor_scope, revision_confirmed, delete_native_session,
 epoch_before, epoch_after, created_at_us, delivery_disposition, notice_disposition
FROM member_dismissals;
DROP TABLE member_dismissals;
ALTER TABLE member_dismissals_new RENAME TO member_dismissals;
