package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

func newAbandonCommand(t *testing.T, claim bool) (*projectRepositoryFixture, *Host, ServiceBootstrap, ServiceCommand) {
	t.Helper()
	fixture, host, bootstrap := newServiceCommandFixture(t)
	result, err := host.SubmitServiceCommand(context.Background(), fixture.actor, bootstrap.ServiceID, SubmitServiceCommandRequest{OperationID: "echo", OperationVersion: 1, Arguments: json.RawMessage(`{"value":"abandon"}`), IdempotencyKey: "invoke-abandon"})
	if err != nil {
		t.Fatal(err)
	}
	command := result.Command
	if claim {
		p, err := fixture.repository.ClaimServiceCommand(context.Background(), bootstrap.Issued.Handle)
		if err != nil {
			t.Fatal(err)
		}
		command = *p
	}
	return fixture, host, bootstrap, command
}

func TestAbandonForcesAndReplaysAtomicControl(t *testing.T) {
	fixture, _, _, command := newAbandonCommand(t, true)
	req := AbandonServiceCommandRequest{ExpectedRevision: command.Revision, Confirm: true, IdempotencyKey: "abandon-one"}
	first, err := fixture.repository.AbandonServiceCommand(context.Background(), fixture.actor, command.ID, req)
	if err != nil {
		t.Fatal(err)
	}
	if first.Replayed || first.Command.State != ServiceCommandForced || first.Command.EffectEpoch != 2 || first.Abandon.Outcome != "forced" || first.Abandon.Cleanup != "pending" || first.Abandon.ControlID == "" {
		t.Fatalf("first=%+v", first)
	}
	if got := queryPluginCount(t, fixture.store, "SELECT count(*) FROM service_command_abandon_controls"); got != 1 {
		t.Fatalf("controls=%d", got)
	}
	// Later observations cannot redraw the stored response.
	fixture.repository.draining = true
	replay, err := fixture.repository.AbandonServiceCommand(context.Background(), fixture.actor, command.ID, req)
	if err != nil || !replay.Replayed || replay.Abandon != first.Abandon || replay.Command.Revision != first.Command.Revision {
		t.Fatalf("replay=%+v err=%v", replay, err)
	}
	fixture.repository.draining = false
	changed := req
	changed.ExpectedRevision++
	if _, err := fixture.repository.AbandonServiceCommand(context.Background(), fixture.actor, command.ID, changed); !errors.Is(err, ErrServiceCommandIdempotencyConflict) {
		t.Fatalf("changed body=%v", err)
	}
	second := req
	second.IdempotencyKey = "abandon-two"
	second.ExpectedRevision = first.Command.Revision
	again, err := fixture.repository.AbandonServiceCommand(context.Background(), fixture.actor, command.ID, second)
	if err != nil || again.Abandon.Outcome != "already_forced" || again.Abandon.ControlID != first.Abandon.ControlID {
		t.Fatalf("already forced=%+v err=%v", again, err)
	}
}

func TestAbandonAcceptedAndFinalDecisions(t *testing.T) {
	fixture, host, bootstrap, accepted := newAbandonCommand(t, false)
	forced, err := fixture.repository.AbandonServiceCommand(context.Background(), fixture.actor, accepted.ID, AbandonServiceCommandRequest{ExpectedRevision: 1, Confirm: true, IdempotencyKey: "accepted"})
	if err != nil || forced.Command.DispatchedAt != nil || forced.Abandon.Outcome != "forced" {
		t.Fatalf("accepted=%+v err=%v", forced, err)
	}
	// A separate command proves final not_applicable creates no outbox.
	result, err := host.SubmitServiceCommand(context.Background(), fixture.actor, bootstrap.ServiceID, SubmitServiceCommandRequest{OperationID: "echo", OperationVersion: 1, Arguments: json.RawMessage(`{"value":"done"}`), IdempotencyKey: "invoke-final"})
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := fixture.repository.ClaimServiceCommand(context.Background(), bootstrap.Issued.Handle)
	if err != nil {
		t.Fatal(err)
	}
	done, err := fixture.repository.ReportServiceCommandResult(context.Background(), bootstrap.Issued.Handle, claimed.ID, ReportServiceCommandRequest{Outcome: ServiceCommandSucceeded, Result: json.RawMessage(`{"echoed":"done"}`)})
	if err != nil {
		t.Fatal(err)
	}
	final, err := fixture.repository.AbandonServiceCommand(context.Background(), fixture.actor, result.Command.ID, AbandonServiceCommandRequest{ExpectedRevision: done.Revision, Confirm: true, IdempotencyKey: "final"})
	if err != nil || final.Abandon.Outcome != "not_applicable" {
		t.Fatalf("final=%+v err=%v", final, err)
	}
	if got := queryPluginCount(t, fixture.store, "SELECT count(*) FROM service_command_abandon_controls"); got != 1 {
		t.Fatalf("controls=%d", got)
	}
}

func TestAbandonStaleRevisionRollsBack(t *testing.T) {
	fixture, _, _, command := newAbandonCommand(t, true)
	_, err := fixture.repository.AbandonServiceCommand(context.Background(), fixture.actor, command.ID, AbandonServiceCommandRequest{ExpectedRevision: command.Revision - 1, Confirm: true, IdempotencyKey: "stale"})
	if !errors.Is(err, ErrServiceCommandRevisionConflict) {
		t.Fatalf("stale=%v", err)
	}
	if got := queryPluginCount(t, fixture.store, "SELECT count(*) FROM service_command_abandon_admissions") + queryPluginCount(t, fixture.store, "SELECT count(*) FROM service_command_abandon_controls"); got != 0 {
		t.Fatalf("partial rows=%d", got)
	}
	current, err := fixture.repository.GetServiceCommand(context.Background(), fixture.actor, command.ID)
	if err != nil || current.State != ServiceCommandDispatched || current.EffectEpoch != 1 {
		t.Fatalf("current=%+v err=%v", current, err)
	}
}

func TestAbandonCancellingAndUnknownCommands(t *testing.T) {
	for _, state := range []ServiceCommandState{ServiceCommandCancelling, ServiceCommandOutcomeUnknown} {
		t.Run(string(state), func(t *testing.T) {
			fixture, _, _, command := newAbandonCommand(t, true)
			now := fixture.now.UnixMicro()
			if state == ServiceCommandCancelling {
				_, _ = fixture.store.DB().Exec(`UPDATE plugin_service_commands SET state='cancelling',revision=revision+1,effect_epoch=2,effect_cutoff_reason='cancel',updated_at_us=? WHERE command_id=?`, now, command.ID)
			} else {
				_, _ = fixture.store.DB().Exec(`UPDATE plugin_service_commands SET state='outcome_unknown',revision=revision+1,terminal_at_us=?,terminal_code='lost',terminal_summary='lost',updated_at_us=? WHERE command_id=?`, now, now, command.ID)
			}
			current, _, err := readServiceCommandByID(context.Background(), fixture.store.DB(), command.ID)
			if err != nil {
				t.Fatal(err)
			}
			result, err := fixture.repository.AbandonServiceCommand(context.Background(), fixture.actor, command.ID, AbandonServiceCommandRequest{ExpectedRevision: current.Revision, Confirm: true, IdempotencyKey: "abandon-" + string(state)})
			if err != nil || result.Command.State != ServiceCommandForced || result.Command.EffectEpoch != current.EffectEpoch+1 {
				t.Fatalf("result=%+v err=%v", result, err)
			}
		})
	}
}

func TestAbandonInsertFaultRollsBackCutoff(t *testing.T) {
	fixture, _, _, command := newAbandonCommand(t, true)
	controlID := "ctl_00000000000000000000000000"
	if _, err := fixture.store.DB().Exec(`INSERT INTO service_command_abandon_controls(control_id,command_id,service_id,hold_id,created_at_us) VALUES(?,?,?,'fault-hold',1)`, controlID, command.ID, command.ServiceID); err != nil {
		t.Fatal(err)
	}
	_, err := fixture.repository.AbandonServiceCommand(context.Background(), fixture.actor, command.ID, AbandonServiceCommandRequest{ExpectedRevision: command.Revision, Confirm: true, IdempotencyKey: "fault"})
	if err == nil {
		t.Fatal("fault unexpectedly committed")
	}
	current, _, readErr := readServiceCommandByID(context.Background(), fixture.store.DB(), command.ID)
	if readErr != nil || current.State != ServiceCommandDispatched || current.EffectEpoch != 1 {
		t.Fatalf("current=%+v err=%v", current, readErr)
	}
	if got := queryPluginCount(t, fixture.store, "SELECT count(*) FROM service_command_abandon_admissions"); got != 0 {
		t.Fatalf("admissions=%d", got)
	}
}

func TestAbandonRequiresOriginalRequesterOrOperator(t *testing.T) {
	fixture, host, bootstrap := newServiceCommandFixture(t)
	agentA := addServiceCommandAgent(t, fixture, 0x71)
	agentB := addServiceCommandAgent(t, fixture, 0x72)
	created, err := host.SubmitServiceCommand(context.Background(), agentA, bootstrap.ServiceID, SubmitServiceCommandRequest{OperationID: "echo", OperationVersion: 1, Arguments: json.RawMessage(`{"value":"private"}`), IdempotencyKey: "private-abandon"})
	if err != nil {
		t.Fatal(err)
	}
	req := AbandonServiceCommandRequest{ExpectedRevision: created.Command.Revision, Confirm: true, IdempotencyKey: "abandon-private"}
	if _, err := fixture.repository.AbandonServiceCommand(context.Background(), agentB, created.Command.ID, req); !errors.Is(err, ErrServiceCommandForbidden) {
		t.Fatalf("other requester=%v", err)
	}
	if _, err := fixture.repository.AbandonServiceCommand(context.Background(), fixture.actor, created.Command.ID, req); err != nil {
		t.Fatalf("operator=%v", err)
	}
}
