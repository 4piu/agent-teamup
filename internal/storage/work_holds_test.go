package storage

import (
	"context"
	"testing"

	"github.com/4piu/agent-teamup/internal/activity"
)

func TestReadWorkHoldsCountsEveryKindInOneRead(t *testing.T) {
	store := openTestStore(t, testProjectA, privateDBPath(t))
	ctx := context.Background()
	counts, err := ReadWorkHolds(ctx, store)
	if err != nil || counts.Total() != 0 {
		t.Fatalf("empty counts=%+v err=%v", counts, err)
	}
	// One open row of each kind, plus one settled row of each that must not
	// count. Foreign keys are off on this one connection only, so the rows
	// need no parents; every CHECK still applies.
	conn, err := store.DB().Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, statement := range []string{
		`PRAGMA foreign_keys = OFF`,
		`INSERT INTO plugin_service_commands(command_id, service_id, service_session_id, operation_id, operation_version, operation_destructive,
arguments_json, result_schema_json, requester_role, requester_scope, idempotency_key, request_digest_sha256, state, created_at_us, updated_at_us, dispatched_at_us)
VALUES('cmd_0000000000000000000000000a', 'svc', 'ses_s', 'echo', 1, 0, '{}', '{}', 'operator', 'operator', 'k1', zeroblob(32), 'dispatched', 1, 1, 1),
      ('cmd_0000000000000000000000000b', 'svc', 'ses_s', 'echo', 1, 0, '{}', '{}', 'operator', 'operator', 'k2', zeroblob(32), 'accepted', 1, 1, NULL)`,
		`INSERT INTO control_outbox(control_id, target_kind, binding_id, member_id, member_epoch_captured, kind, options_json, dismissal_id, created_at_us, consumed_at_us)
VALUES('ctl_00000000000000000000000000', 'binding', 'b1', 'mem_x', 1, 'remove', '{}', 'dis_1', 1, NULL),
      ('ctl_00000000000000000000000001', 'binding', 'b2', 'mem_x', 1, 'remove', '{}', 'dis_1', 1, 2)`,
		`INSERT INTO service_work_holds(service_id, hold_id, created_at_us, released_at_us)
VALUES('svc', 'acq:0000000000000000000000000000000000000000000000000000000000000000', 1, NULL),
      ('svc', 'res:cmd_released', 1, 2)`,
		`PRAGMA foreign_keys = ON`,
	} {
		if _, err := conn.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	counts, err = ReadWorkHolds(ctx, store)
	want := activity.HoldCounts{CommandDispatch: 1, ControlOutbox: 1, ManagerWork: 1}
	if err != nil || counts != want {
		t.Fatalf("counts=%+v err=%v, want %+v", counts, err, want)
	}
	if _, err := conn.ExecContext(ctx, `UPDATE plugin_service_commands SET state='cancelling',
effect_epoch=2,effect_cutoff_reason='cancel' WHERE state='dispatched'`); err != nil {
		t.Fatal(err)
	}
	counts, err = ReadWorkHolds(ctx, store)
	if err != nil || counts != want {
		t.Fatalf("cancelling lost its live-work hold: %+v err=%v", counts, err)
	}
	if _, err := conn.ExecContext(ctx, `UPDATE plugin_service_commands SET state='forced',
effect_epoch=3,effect_cutoff_reason='abandon',updated_at_us=2,terminal_at_us=2,
terminal_code='forced',terminal_summary='request abandoned' WHERE state='cancelling'`); err != nil {
		t.Fatal(err)
	}
	counts, err = ReadWorkHolds(ctx, store)
	want.CommandDispatch = 0
	if err != nil || counts != want {
		t.Fatalf("forced request changed independent cleanup holds: %+v err=%v, want %+v", counts, err, want)
	}
}

func TestServiceWorkHoldsSchemaRejectsBadRows(t *testing.T) {
	store := openTestStore(t, testProjectA, privateDBPath(t))
	for _, statement := range []string{
		`INSERT INTO service_work_holds(service_id, hold_id, created_at_us) VALUES('', 'res:cmd_x', 1)`,
		`INSERT INTO service_work_holds(service_id, hold_id, created_at_us, released_at_us) VALUES('svc', 'res:cmd_x', 5, 4)`,
		`INSERT INTO service_work_holds(service_id, hold_id, created_at_us) VALUES('svc', '', 1)`,
	} {
		if _, err := store.DB().Exec(statement); err == nil {
			t.Fatalf("accepted %s", statement)
		}
	}
	mustExec(t, store.DB(), `INSERT INTO service_work_holds(service_id, hold_id, created_at_us) VALUES('svc', 'res:cmd_x', 1)`)
	if _, err := store.DB().Exec(`INSERT INTO service_work_holds(service_id, hold_id, created_at_us) VALUES('svc', 'res:cmd_x', 2)`); err == nil {
		t.Fatal("duplicate hold id accepted")
	}
}
