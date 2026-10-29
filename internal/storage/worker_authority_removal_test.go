package storage

import "testing"

// R-2 removes the old worker authority stores rather than leaving an unused
// alternate authority available after the new worker command path is installed.
func TestWorkerAuthorityStoresRemoved(t *testing.T) {
	s := openTestStore(t, testProjectA, privateDBPath(t))
	for _, table := range []string{
		"worker_bindings", "worker_binding_tombstones", "agent_control_owners",
		"managed_delivery_fences", "managed_recovery_authorities", "recovery_authority_report_ledger",
		"control_outbox", "service_control_report_conflicts", "service_control_report_ledger",
		"service_control_results", "service_command_report_ledger", "service_command_cancel_records",
		"service_control_handovers", "service_command_abandon_admissions", "service_command_abandon_controls",
		"wake_correlations", "wake_health", "wake_report_replays", "service_work_holds",
	} {
		var count int
		if err := s.DB().QueryRow(`SELECT count(*) FROM sqlite_schema WHERE type='table' AND name=?`, table).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Errorf("removed authority store %s is still present", table)
		}
	}
	var kept int
	if err := s.DB().QueryRow(`SELECT count(*) FROM sqlite_schema WHERE type='table' AND name='member_control_requests'`).Scan(&kept); err != nil || kept != 1 {
		t.Fatalf("dismiss/leave replay store: %d, %v", kept, err)
	}
}
