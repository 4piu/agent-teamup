-- teamup:rebuild
-- P6-2a: admit auto-compact commands without changing existing records.
CREATE TABLE worker_commands_new (
  command_id TEXT PRIMARY KEY CHECK (length(command_id)=30 AND substr(command_id,1,4)='cmd_' AND substr(command_id,5) NOT GLOB '*[^0123456789abcdefghjkmnpqrstvwxyz]*'),
  member_id TEXT NOT NULL REFERENCES members(member_id) ON DELETE RESTRICT,
  kind TEXT NOT NULL CHECK (kind IN ('create','add_existing','pause','resume','start','stop','clear','compact','change_model','stop_task','remove','change_autocompact')),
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
INSERT INTO worker_commands_new (command_id,member_id,kind,args_json,rebind_from_namespace,rebind_from_value,sender_kind,sender_member_id,idempotency_key,state,result_text,result_json,target_host_id,admitted_session_id,dispatched_session_id,created_at_us,updated_at_us) SELECT command_id,member_id,kind,args_json,rebind_from_namespace,rebind_from_value,sender_kind,sender_member_id,idempotency_key,state,result_text,result_json,target_host_id,admitted_session_id,dispatched_session_id,created_at_us,updated_at_us FROM worker_commands;
DROP TABLE worker_commands;
ALTER TABLE worker_commands_new RENAME TO worker_commands;
CREATE UNIQUE INDEX worker_commands_operator_key ON worker_commands (sender_kind, idempotency_key) WHERE sender_member_id IS NULL;
CREATE INDEX worker_commands_open ON worker_commands (created_at_us DESC, command_id DESC) WHERE state = 'pending' OR (kind = 'remove' AND state = 'failed');
CREATE INDEX worker_commands_history ON worker_commands (member_id, created_at_us DESC);
CREATE INDEX worker_commands_pending ON worker_commands (target_host_id, created_at_us) WHERE state = 'pending';
