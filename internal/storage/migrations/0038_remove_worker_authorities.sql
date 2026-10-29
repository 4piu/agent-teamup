-- P6 R-2: remove the predecessor worker authority and cleanup stores.
-- member_control_requests remains the dismiss/leave replay store.
DROP TABLE service_control_report_conflicts;
DROP TABLE service_control_report_ledger;
DROP TABLE service_control_results;
DROP TABLE service_command_report_ledger;
DROP TABLE service_command_cancel_records;
DROP TABLE service_control_handovers;
DROP TABLE service_command_abandon_admissions;
DROP TABLE service_command_abandon_controls;
DROP TABLE recovery_authority_report_ledger;
DROP TABLE managed_recovery_authorities;
DROP TABLE control_outbox;
DROP TABLE worker_bindings;
DROP TABLE worker_binding_tombstones;
DROP TABLE agent_control_owners;
DROP TABLE managed_delivery_fences;
DROP TABLE wake_correlations;
DROP TABLE wake_health;
DROP TABLE wake_report_replays;

DROP TABLE service_work_holds;
