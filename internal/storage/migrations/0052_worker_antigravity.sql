-- teamup:rebuild
-- AT-345: worker reports admit antigravity-acp; every other column and check is unchanged, rows are copied.
CREATE TABLE worker_reports_new (
  member_id TEXT PRIMARY KEY REFERENCES members(member_id) ON DELETE RESTRICT,
  adapter TEXT NOT NULL CHECK (adapter IN ('antigravity-acp','claude-stream-json','codex-app-server','copilot-acp','opencode-service')),
  host_id TEXT NOT NULL CHECK (length(host_id)=30 AND substr(host_id,1,4)='svc_' AND substr(host_id,5) NOT GLOB '*[^0123456789abcdefghjkmnpqrstvwxyz]*'),
  state TEXT NOT NULL CHECK (state IN ('starting','running','recovering','limited','stopped','needs_you')),
  sub_state TEXT CHECK (sub_state IS NULL OR sub_state IN ('idle','busy')),
  reason TEXT,
  detail_json TEXT NOT NULL CHECK (json_valid(detail_json) AND json_type(detail_json)='object'),
  reported_at_us INTEGER NOT NULL CHECK (reported_at_us >= 0),
  CHECK ((state = 'running') = (sub_state IS NOT NULL))
) STRICT;

INSERT INTO worker_reports_new SELECT * FROM worker_reports;
DROP TABLE worker_reports;
ALTER TABLE worker_reports_new RENAME TO worker_reports;
