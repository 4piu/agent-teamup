package chat

import "context"

// WorkerHoldCount reads worker state and current host liveness in one SQLite
// snapshot. Reports from expired, replaced or earlier-server sessions do not
// hold the room. Errors must be kept distinct from a successful zero count.
func (r *Repository) WorkerHoldCount(ctx context.Context) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var count int64
	err := r.store.DB().QueryRowContext(ctx, `SELECT count(*)
FROM worker_reports w
JOIN agent_members a ON a.member_id = w.member_id
JOIN members m ON m.member_id = a.member_id
JOIN plugin_service_current_sessions c ON c.service_id = w.host_id
JOIN plugin_service_sessions s ON s.session_id = c.session_id AND s.service_id = c.service_id
JOIN plugin_enablements e ON e.service_id = s.service_id
WHERE a.control_mode = 'managed' AND a.retired_at_us IS NULL AND m.status = 'active'
 AND w.state IN ('starting','running','recovering','limited')
 AND s.server_instance_id = ? AND s.status = 'active' AND s.expires_at_us > ?
 AND e.enabled = 1 AND e.revision = s.enablement_revision`,
		r.sessions.ServerInstanceID(), r.now().UTC().UnixMicro()).Scan(&count)
	return count, err
}
