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
	if _, err := fixture.store.DB().Exec(`UPDATE plugin_service_commands SET operation_id='worker.spawn' WHERE command_id=?`, command.ID); err != nil {
		t.Fatal(err)
	}
	command.OperationID = "worker.spawn"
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
	var targetEpoch int64
	var bindingID, memberID, acquisitionID *string
	if err := fixture.store.DB().QueryRow(`SELECT binding_id,member_id,owner_acquisition_id,target_effect_epoch FROM service_command_abandon_controls WHERE command_id=?`, command.ID).Scan(&bindingID, &memberID, &acquisitionID, &targetEpoch); err != nil || bindingID != nil || memberID != nil || acquisitionID != nil || targetEpoch != command.EffectEpoch {
		t.Fatalf("not-yet-linked target binding=%v member=%v acquisition=%v epoch=%d err=%v", bindingID, memberID, acquisitionID, targetEpoch, err)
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
			var targetEpoch int64
			if err := fixture.store.DB().QueryRow(`SELECT target_effect_epoch FROM service_command_abandon_controls WHERE command_id=?`, command.ID).Scan(&targetEpoch); err != nil || targetEpoch != current.EffectEpoch {
				t.Fatalf("target epoch=%d want=%d err=%v", targetEpoch, current.EffectEpoch, err)
			}
		})
	}
}

func seedAbandonBinding(t *testing.T, fixture *projectRepositoryFixture, command ServiceCommand, origin, bindingID string, memberID any, memberEpoch any) {
	t.Helper()
	var subjectNamespace, subjectValue any
	if origin == "enroll" {
		subjectNamespace, subjectValue = "fixture", bindingID
	}
	if _, err := fixture.store.DB().Exec(`INSERT INTO worker_bindings(binding_id,service_id,plugin_id,enablement_revision_registered,origin,command_id,subject_namespace,subject_value,registered_at_us,member_id,member_epoch,linked_at_us,linked_at_registration,authority_kind,authority_command_id,authority_epoch) VALUES(?,?,?,1,?,?,?,?,?,?,?,?,?,'core_command',?,?)`, bindingID, command.ServiceID, projectRepositoryPluginID, origin, command.ID, subjectNamespace, subjectValue, fixture.now.UnixMicro(), memberID, memberEpoch, func() any {
		if memberID != nil {
			return fixture.now.UnixMicro()
		}
		return nil
	}(), func() int {
		if memberID != nil {
			return 1
		}
		return 0
	}(), command.ID, command.EffectEpoch); err != nil {
		t.Fatal(err)
	}
}

func TestAbandonCapturesTargetsByAuthorityOrigin(t *testing.T) {
	for _, operation := range []string{"worker.spawn", "worker.enroll", "controller.acquire"} {
		t.Run(operation, func(t *testing.T) {
			fixture, _, _, command := newAbandonCommand(t, true)
			if _, err := fixture.store.DB().Exec(`UPDATE plugin_service_commands SET operation_id=? WHERE command_id=?`, operation, command.ID); err != nil {
				t.Fatal(err)
			}
			command.OperationID = operation
			agent := addServiceCommandAgent(t, fixture, 0x81)
			bindingID := "binding-" + operation
			seedAbandonBinding(t, fixture, command, map[bool]string{true: "enroll", false: "spawn"}[operation == "worker.enroll"], bindingID, agent.ActingMemberID, 7)
			wantAcquisition := ""
			if operation == "controller.acquire" || operation == "worker.spawn" {
				wantAcquisition = "acquisition-one"
				if _, err := fixture.store.DB().Exec(`INSERT INTO agent_control_owners(member_id,control_mode,owner_service_id,owner_enablement_revision,owner_binding_id,owner_acquisition_id,ownership_revision,authority_kind,authority_command_id,authority_epoch) VALUES(?,'managed',?,1,?,?,1,'core_command',?,?)`, agent.ActingMemberID, command.ServiceID, bindingID, wantAcquisition, command.ID, command.EffectEpoch); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := fixture.repository.AbandonServiceCommand(context.Background(), fixture.actor, command.ID, AbandonServiceCommandRequest{ExpectedRevision: command.Revision, Confirm: true, IdempotencyKey: "target-" + operation}); err != nil {
				t.Fatal(err)
			}
			var gotBinding, gotMember string
			var gotEpoch, gotTargetEpoch int64
			var gotAcquisition *string
			if err := fixture.store.DB().QueryRow(`SELECT binding_id,member_id,member_epoch,owner_acquisition_id,target_effect_epoch FROM service_command_abandon_controls WHERE command_id=?`, command.ID).Scan(&gotBinding, &gotMember, &gotEpoch, &gotAcquisition, &gotTargetEpoch); err != nil {
				t.Fatal(err)
			}
			if gotBinding != bindingID || gotMember != agent.ActingMemberID || gotEpoch != 7 || gotTargetEpoch != command.EffectEpoch || (wantAcquisition == "" && gotAcquisition != nil) || (wantAcquisition != "" && (gotAcquisition == nil || *gotAcquisition != wantAcquisition)) {
				t.Fatalf("captured binding=%q member=%q epoch=%d acquisition=%v target_epoch=%d", gotBinding, gotMember, gotEpoch, gotAcquisition, gotTargetEpoch)
			}
		})
	}
}

func TestAbandonRefusesDuplicateTargets(t *testing.T) {
	for _, operation := range []string{"worker.spawn", "controller.acquire"} {
		t.Run(operation, func(t *testing.T) {
			fixture, _, _, command := newAbandonCommand(t, true)
			if _, err := fixture.store.DB().Exec(`UPDATE plugin_service_commands SET operation_id=? WHERE command_id=?`, operation, command.ID); err != nil {
				t.Fatal(err)
			}
			command.OperationID = operation
			for i, bindingID := range []string{"duplicate-one", "duplicate-two"} {
				if operation == "worker.spawn" {
					seedAbandonBinding(t, fixture, command, "spawn", bindingID, nil, nil)
					continue
				}
				agent := addServiceCommandAgent(t, fixture, byte(0x91+i))
				seedAbandonBinding(t, fixture, command, "spawn", bindingID, agent.ActingMemberID, i+1)
				if _, err := fixture.store.DB().Exec(`INSERT INTO agent_control_owners(member_id,control_mode,owner_service_id,owner_enablement_revision,owner_binding_id,owner_acquisition_id,ownership_revision,authority_kind,authority_command_id,authority_epoch) VALUES(?,'managed',?,1,?,?,1,'core_command',?,?)`, agent.ActingMemberID, command.ServiceID, bindingID, "acquisition-"+bindingID, command.ID, command.EffectEpoch); err != nil {
					t.Fatal(err)
				}
			}
			_, err := fixture.repository.AbandonServiceCommand(context.Background(), fixture.actor, command.ID, AbandonServiceCommandRequest{ExpectedRevision: command.Revision, Confirm: true, IdempotencyKey: "duplicate"})
			if !errors.Is(err, ErrServiceCommandStateConflict) {
				t.Fatalf("duplicate target=%v", err)
			}
			current, _, readErr := readServiceCommandByID(context.Background(), fixture.store.DB(), command.ID)
			if readErr != nil || current.State != ServiceCommandDispatched || queryPluginCount(t, fixture.store, "SELECT count(*) FROM service_command_abandon_controls") != 0 {
				t.Fatalf("current=%+v err=%v", current, readErr)
			}
		})
	}
}

func TestAbandonInsertFaultRollsBackCutoff(t *testing.T) {
	fixture, _, _, command := newAbandonCommand(t, true)
	controlID := "ctl_00000000000000000000000000"
	if _, err := fixture.store.DB().Exec(`INSERT INTO service_command_abandon_controls(control_id,command_id,service_id,target_effect_epoch,hold_id,created_at_us) VALUES(?,?,?,?, 'fault-hold',1)`, controlID, command.ID, command.ServiceID, command.EffectEpoch); err != nil {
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
