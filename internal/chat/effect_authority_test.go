package chat

import (
	"errors"
	"testing"
)

func seedEffectCommand(t *testing.T, room *roomFixture, actor ManagedServiceActor, operation string) EffectAuthority {
	t.Helper()
	id := mustGenerateID(t, "cmd")
	now := room.clock.Now().UnixMicro()
	_, err := room.store.DB().Exec(`INSERT INTO plugin_service_commands(
command_id,service_id,service_session_id,operation_id,operation_version,operation_destructive,
arguments_json,result_schema_json,requester_role,requester_scope,idempotency_key,request_digest_sha256,
state,revision,created_at_us,updated_at_us,dispatched_at_us)
VALUES(?,?,?,?,1,1,'{}','{}','operator','operator',?,?,'dispatched',2,?,?,?)`,
		id, actor.ServiceID, actor.SessionID, operation, id, make([]byte, 32), now, now, now)
	if err != nil {
		t.Fatal(err)
	}
	return EffectAuthority{CommandID: id, Epoch: 1}
}

func TestEffectAuthorityIsCheckedBeforeBindingReplay(t *testing.T) {
	room := newRoomFixture(t)
	actor := installManagedServiceFixture(t, room)
	authority := seedEffectCommand(t, room, actor, "worker.spawn")
	req := BindingRegistrationRequest{Mode: BindingRegisterNew, BindingID: "binding-authority", Origin: "spawn", CommandID: authority.CommandID, EffectAuthority: authority}
	if _, err := room.repo.RegisterWorkerBinding(room.ctx, actor, req); err != nil {
		t.Fatal(err)
	}
	if _, err := room.store.DB().Exec(`UPDATE plugin_service_commands SET state='cancelling',effect_epoch=2,effect_cutoff_reason='cancel',revision=revision+1,updated_at_us=updated_at_us+1 WHERE command_id=?`, authority.CommandID); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.RegisterWorkerBinding(room.ctx, actor, req); !errors.Is(err, ErrConflict) {
		t.Fatalf("cut off replay = %v", err)
	}
}

func TestEveryNewBindingRequiresEffectAuthority(t *testing.T) {
	room := newRoomFixture(t)
	actor := installManagedServiceFixture(t, room)
	authority := seedEffectCommand(t, room, actor, "worker.spawn")
	_, err := room.repo.RegisterWorkerBinding(room.ctx, actor, BindingRegistrationRequest{Mode: BindingRegisterNew, BindingID: "binding-missing-authority", Origin: "spawn", CommandID: authority.CommandID})
	if !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("new registration without authority = %v", err)
	}
}

func TestRecoveryAuthorityCannotCrossItsRegisteredTarget(t *testing.T) {
	room := newRoomFixture(t)
	actor := installManagedServiceFixture(t, room)
	first, err := claimRegistered(t, room, actor, ManagedControlClaimRequest{Subject: AgentSubject{Namespace: "codex", Value: "recovery-target"}, DisplayName: "Worker", BindingID: "binding-recovery-target", AcquisitionID: "old-acquisition"})
	if err != nil {
		t.Fatal(err)
	}
	released, err := room.repo.ReleaseManagedControl(room.ctx, actor, ManagedControlReleaseRequest{MemberID: first.MemberID, Owner: *first.Owner})
	if err != nil {
		t.Fatal(err)
	}
	command := "cmd_manager_recovery_target"
	if _, err := room.store.DB().Exec(`INSERT INTO managed_recovery_authorities(command_id,service_id,issuing_session_id,enablement_revision,intentional_stop_count,binding_id,binding_revision,member_id,member_epoch,source_service_id,source_enablement_revision,source_binding_id,source_acquisition_id,source_revision,hold_id,request_fingerprint,created_at_us) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, command, actor.ServiceID, actor.SessionID, actor.EnablementRevision, 0, "binding-recovery-target", 1, first.MemberID, *first.MemberEpoch, released.Owner.ServiceID, released.Owner.EnablementRevision, released.Owner.BindingID, released.Owner.AcquisitionID, released.Owner.Revision, "res:"+command, make([]byte, 32), room.clock.Now().UnixMicro()); err != nil {
		t.Fatal(err)
	}
	authority := EffectAuthority{CommandID: command, Epoch: 1}
	if _, err := room.repo.RegisterWorkerBinding(room.ctx, actor, BindingRegistrationRequest{Mode: BindingRegisterNew, BindingID: "binding-recovery-new", Origin: "spawn", CommandID: command, EffectAuthority: authority}); !errors.Is(err, ErrConflict) {
		t.Fatalf("recovery new binding = %v", err)
	}
	if _, err := room.repo.RegisterWorkerBinding(room.ctx, actor, BindingRegistrationRequest{Mode: BindingRegisterConfirm, BindingID: "binding-recovery-target", MemberID: "", EffectAuthority: authority}); !errors.Is(err, ErrConflict) {
		t.Fatalf("recovery wrong member confirm = %v", err)
	}
	claimed, err := room.repo.ClaimManagedControl(room.ctx, actor, ManagedControlClaimRequest{Subject: AgentSubject{Namespace: "codex", Value: "recovery-target"}, DisplayName: "Worker", BindingID: "binding-recovery-target", AcquisitionID: "recovery-acquisition", ExpectedRevision: released.Owner.Revision, EffectAuthority: authority})
	if err != nil {
		t.Fatal(err)
	}
	unknown := RecoveryAuthorityReportRequest{ReportKey: "recovery-report-1", EffectAuthority: authority, State: "outcome_unknown", Result: []byte("null"), Failure: []byte(`{"code":"lost"}`)}
	firstReport, err := room.repo.ReportRecoveryAuthorityResult(room.ctx, actor, command, unknown)
	if err != nil || firstReport.State != "outcome_unknown" || firstReport.Report.Application != "applied" {
		t.Fatalf("unknown report=%+v err=%v", firstReport, err)
	}
	refined := RecoveryAuthorityReportRequest{ReportKey: "recovery-report-2", EffectAuthority: authority, State: "succeeded", Result: []byte(`{}`), Failure: []byte("null")}
	finalReport, err := room.repo.ReportRecoveryAuthorityResult(room.ctx, actor, command, refined)
	if err != nil || finalReport.State != "succeeded" || finalReport.Report.Application != "applied" {
		t.Fatalf("refined report=%+v err=%v", finalReport, err)
	}
	replayed, err := room.repo.ReportRecoveryAuthorityResult(room.ctx, actor, command, refined)
	if err != nil || !replayed.Report.Replayed {
		t.Fatalf("report replay=%+v err=%v", replayed, err)
	}
	attachActor := actor
	attachActor.BindingID = "binding-recovery-target"
	attachActor.AcquisitionID = claimed.Owner.AcquisitionID
	attachActor.OwnershipRevision = claimed.Owner.Revision
	attachActor.EffectAuthority = authority
	attached, err := room.repo.IssueAgentSession(room.ctx, AgentSessionRequest{Subject: AgentSubject{Namespace: "codex", Value: "recovery-target"}, DisplayName: "Worker", AdapterID: "fixture", AdapterVersion: "1", ManagedOwner: &attachActor})
	if err != nil {
		t.Fatalf("exact owner continuation after recovery success: %v", err)
	}
	if _, err := room.repo.CloseSession(room.ctx, attached.Issued.Handle); err != nil {
		t.Fatal(err)
	}
	if _, err := room.store.DB().Exec(`INSERT INTO worker_bindings(binding_id,service_id,origin,registered_at_us) VALUES('binding-recovery-other',?,'legacy',?)`, actor.ServiceID, room.clock.Now().UnixMicro()); err != nil {
		t.Fatal(err)
	}
	attachActor = actor
	attachActor.BindingID = "binding-recovery-other"
	attachActor.AcquisitionID = claimed.Owner.AcquisitionID
	attachActor.OwnershipRevision = claimed.Owner.Revision
	attachActor.EffectAuthority = authority
	_, err = room.repo.IssueAgentSession(room.ctx, AgentSessionRequest{Subject: AgentSubject{Namespace: "codex", Value: "recovery-target"}, DisplayName: "Worker", AdapterID: "fixture", AdapterVersion: "1", ManagedOwner: &attachActor})
	if !errors.Is(err, ErrSessionFence) {
		t.Fatalf("cross-binding recovery attach = %v", err)
	}
}

func TestRecoveryAuthorityIgnoresRetainedServerShutdownHistory(t *testing.T) {
	for _, intentional := range []bool{false, true} {
		t.Run(map[bool]string{false: "server stops only", true: "mixed intentional history"}[intentional], func(t *testing.T) {
			room := newRoomFixture(t)
			actor := installManagedServiceFixture(t, room)
			first, err := claimRegistered(t, room, actor, ManagedControlClaimRequest{Subject: AgentSubject{Namespace: "codex", Value: "recovery-history"}, DisplayName: "Worker", BindingID: "binding-history", AcquisitionID: "old-acquisition"})
			if err != nil {
				t.Fatal(err)
			}
			released, err := room.repo.ReleaseManagedControl(room.ctx, actor, ManagedControlReleaseRequest{MemberID: first.MemberID, Owner: *first.Owner})
			if err != nil {
				t.Fatal(err)
			}
			codes := []string{"server_shutdown", "server_stop"}
			var stops int64
			if intentional {
				codes = append(codes, "plugin_disabled", "operator_stop")
				stops = 2
			}
			for _, code := range codes {
				now := room.clock.Now().UnixMicro()
				if _, err := room.store.DB().Exec(`INSERT INTO plugin_service_sessions(session_id,service_id,enablement_revision,server_instance_id,status,issued_at_us,last_renewed_at_us,expires_at_us,closed_at_us,close_code) VALUES(?,?,1,'old-instance','revoked',?,?,?,?,?)`, mustGenerateID(t, "ses"), actor.ServiceID, now, now, now, now, code); err != nil {
					t.Fatal(err)
				}
			}
			command := "cmd_manager_recovery_history"
			if _, err := room.store.DB().Exec(`INSERT INTO service_work_holds(service_id,hold_id,created_at_us) VALUES(?,?,?)`, actor.ServiceID, "res:"+command, room.clock.Now().UnixMicro()); err != nil {
				t.Fatal(err)
			}
			req := RecoveryAuthorityRequest{CommandID: command, BindingID: "binding-history", BindingRevision: 1, MemberID: first.MemberID, MemberEpoch: *first.MemberEpoch, SourceOwner: *released.Owner, ServiceContext: RecoveryServiceContext{ServiceID: actor.ServiceID, EnablementRevision: actor.EnablementRevision, IntentionalStopCount: stops}, HoldID: "res:" + command}
			// C4: retained server_shutdown and new server_stop rows do not count.
			if result, err := room.repo.RegisterRecoveryAuthority(room.ctx, actor, req); err != nil || result.State != "active" {
				t.Fatalf("register with C4 stop count %d: result=%+v err=%v", stops, result, err)
			}
			var retained int
			if err := room.store.DB().QueryRow(`SELECT count(*) FROM plugin_service_sessions WHERE service_id=? AND close_code='server_shutdown'`, actor.ServiceID).Scan(&retained); err != nil || retained != 1 {
				t.Fatalf("historical row changed: count=%d err=%v", retained, err)
			}
		})
	}
}

func TestControlOwnerPersistsAndComparesEffectAuthority(t *testing.T) {
	room := newRoomFixture(t)
	actor := installManagedServiceFixture(t, room)
	spawn := seedEffectCommand(t, room, actor, "worker.spawn")
	if _, err := room.repo.RegisterWorkerBinding(room.ctx, actor, BindingRegistrationRequest{Mode: BindingRegisterNew, BindingID: "binding-owner-authority", Origin: "spawn", CommandID: spawn.CommandID, EffectAuthority: spawn}); err != nil {
		t.Fatal(err)
	}
	acquire := seedEffectCommand(t, room, actor, "controller.acquire")
	req := ManagedControlClaimRequest{Subject: AgentSubject{Namespace: "codex", Value: "authority-owner"}, DisplayName: "Worker", BindingID: "binding-owner-authority", AcquisitionID: "acquire-authority", EffectAuthority: acquire}
	claimed, err := room.repo.ClaimManagedControl(room.ctx, actor, req)
	if err != nil {
		t.Fatal(err)
	}
	if claimed.Owner == nil || claimed.Owner.EffectAuthority != acquire {
		t.Fatalf("owner = %#v", claimed.Owner)
	}
	req.EffectAuthority = spawn
	if _, err := room.repo.ClaimManagedControl(room.ctx, actor, req); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("changed authority replay = %v", err)
	}
}
