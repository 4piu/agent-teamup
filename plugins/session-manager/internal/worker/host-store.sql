-- Teamup host store, schema version 4. Normative (system/host.md). Edited in place.
-- File: <project>/.teamup/data/host/<host_id>.sqlite3, mode 0600, one per host service.
-- At open: if the meta row is absent and no other table exists, create this schema in one transaction.
-- Any other shape (old tables, another schema_version, another room_id or host_id) is refused and the host
-- doesn't start: `The worker store is from an older Teamup. Run the release upgrade first. (<path>)`
-- (P6 R-39). No migration code: the owner's stores are converted by hand at the install (AT-345).
-- Times are microseconds since the Unix epoch, UTC. JSON columns hold compact UTF-8 JSON.

PRAGMA foreign_keys = ON;

CREATE TABLE meta (
  id              INTEGER PRIMARY KEY CHECK (id = 1),
  schema_version  INTEGER NOT NULL CHECK (schema_version = 4),
  room_id         TEXT    NOT NULL,            -- prj_… of the room this store belongs to
  host_id         TEXT    NOT NULL,            -- svc_… of this host service
  created_at_us   INTEGER NOT NULL
);

-- One row per managed worker this host runs. Written only by that worker's actor.
CREATE TABLE workers (
  member_id           TEXT    PRIMARY KEY,                      -- mem_…
  adapter             TEXT    NOT NULL CHECK (adapter IN ('antigravity-acp','claude-stream-json','codex-app-server','copilot-acp','opencode-service')),
  subject_namespace   TEXT,                                     -- NULL until Create/Adopt returns
  subject_value       TEXT,
  folder              TEXT    NOT NULL,
  template_id         TEXT    NOT NULL,
  template_json       TEXT    NOT NULL,                         -- the templates.json entry as applied at create
  model               TEXT,                                     -- as the app last reported (NULL until read)
  effort              TEXT,
  autocompact         INTEGER CHECK (autocompact IS NULL OR autocompact > 0),
  launch_autocompact  INTEGER CHECK (launch_autocompact IS NULL OR launch_autocompact > 0),
  run_switch          TEXT    NOT NULL CHECK (run_switch IN ('run','stopped')),
  state               TEXT    NOT NULL CHECK (state IN ('starting','running','recovering','limited','stopped','needs_you','removed')),
  sub_state           TEXT    CHECK (sub_state IN ('idle','busy')),
  reason              TEXT,
  recovering_since_us INTEGER,
  resumes_at_us       INTEGER,
  launch_nonce        TEXT,                                     -- 64 hex chars; NULL when no app is running (R-38)
  created_at_us       INTEGER NOT NULL,
  updated_at_us       INTEGER NOT NULL,
  app_version         TEXT    CHECK (app_version IS NULL OR length(CAST(app_version AS BLOB)) <= 128),
  CHECK ((subject_namespace IS NULL) = (subject_value IS NULL)),
  CHECK ((state = 'running') = (sub_state IS NOT NULL)),
  CHECK ((state = 'recovering') = (recovering_since_us IS NOT NULL)),
  CHECK ((state = 'limited') = (resumes_at_us IS NOT NULL))
);
CREATE UNIQUE INDEX workers_subject ON workers (subject_namespace, subject_value) WHERE subject_value IS NOT NULL;

-- At most one operation in progress per worker (P6 R-26, D-R26). Deleted when the operation ends
-- and its outcome row is written, in the same transaction.
CREATE TABLE operation (
  member_id      TEXT    PRIMARY KEY REFERENCES workers (member_id) ON DELETE CASCADE,
  command_id     TEXT    NOT NULL UNIQUE,                 -- cmd_…
  kind           TEXT    NOT NULL CHECK (kind IN ('create','add_existing','start','stop','clear','compact','change_model','stop_task','remove')),
  args_json      TEXT    NOT NULL,                        -- the HostCommand.args as received
  phase          TEXT    NOT NULL CHECK (phase IN ('forward','undo')),
  failure_text   TEXT,                                    -- the command's failure text, written when phase becomes 'undo' (host.md §5)
  steps_json     TEXT    NOT NULL,                        -- array of Step objects, host.md §5
  snapshot_json  TEXT    NOT NULL,                        -- what undo restores: host.md §3, per kind
  commit_state   TEXT    NOT NULL CHECK (commit_state IN ('none','in_flight','committed')),
  started_at_us  INTEGER NOT NULL,
  CHECK ((phase = 'undo') = (failure_text IS NOT NULL)),
  CHECK (phase = 'forward' OR commit_state <> 'committed')     -- a committed operation never undoes (D-R26)
);

-- Finished outcomes. A row is deleted only when a pending-command list fetched after its acked_at_us
-- no longer contains its command (host.md §6), so the table holds only commands in flight or just acked.
CREATE TABLE outcomes (
  command_id     TEXT    PRIMARY KEY,
  member_id      TEXT    NOT NULL,
  outcome        TEXT    NOT NULL CHECK (outcome IN ('done','refused','failed')),
  text           TEXT    NOT NULL,
  result_json    TEXT,                                          -- RemoveResult or UndoResult (interfaces/p6-1.yaml)
  recorded_at_us INTEGER NOT NULL,
  acked_at_us    INTEGER                                        -- set when the room answers the :result with 204 (host.md §6)
);
