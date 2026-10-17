package chat

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/session"
)

func removalControl(t *testing.T, room *roomFixture, actor ManagedServiceActor, suffix string) (ServiceControl, ManagedControlResult) {
	t.Helper()
	claim, err := claimRegistered(t, room, actor, ManagedControlClaimRequest{
		Subject: AgentSubject{Namespace: "codex", Value: "native-" + suffix}, DisplayName: "Worker",
		BindingID: "binding-" + suffix, AcquisitionID: "acq-" + suffix,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dismissMember(room, room.actor, claim.MemberID); err != nil {
		t.Fatal(err)
	}
	page, err := room.repo.ListServiceControls(room.ctx, actor, 100, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, control := range page.Controls {
		if control.BindingID == "binding-"+suffix {
			return control, claim
		}
	}
	t.Fatal("dismissal control missing")
	return ServiceControl{}, ManagedControlResult{}
}

func openControlHold(t *testing.T, room *roomFixture, serviceID, controlID string) {
	t.Helper()
	if _, err := room.store.DB().Exec(`INSERT INTO service_work_holds(service_id, hold_id, created_at_us) VALUES(?, ?, ?)`, serviceID, "ctl:"+controlID, room.clock.Now().UnixMicro()); err != nil {
		t.Fatal(err)
	}
}

func strRef(value string) *string { return &value }

// controlReport is a dismissal's cleaned report: the exact conversation kept
// and the creator settled.
func controlReport(key, subject string) ControlCleanupReport {
	return ControlCleanupReport{ReportKey: key, Revision: 1, Kind: "dismissal", Outcome: "cleaned", Links: []CleanupLink{
		{Resource: "native_session", ResourceID: "res_native", Action: "retain", Disposition: "satisfied", ItemState: strRef("retained"), Subject: &CleanupSubject{Namespace: "codex", Value: subject}},
		{Resource: "creator", ResourceID: "res_creator", Action: "settle", Disposition: "satisfied"},
	}}
}

func TestServiceControlHandoverFinalReplayAndConflict(t *testing.T) {
	room := newRoomFixture(t)
	manager := installManagedServiceFixture(t, room)
	control, _ := removalControl(t, room, manager, "report")
	report := controlReport("rk-first", "native-report")
	for name, mutate := range map[string]func(*ControlCleanupReport){
		"unknown kind":             func(r *ControlCleanupReport) { r.Kind = "operator" },
		"outcome vs links":         func(r *ControlCleanupReport) { r.Outcome = "partial" },
		"not_applicable":           func(r *ControlCleanupReport) { r.Outcome = "not_applicable" },
		"nil links":                func(r *ControlCleanupReport) { r.Links = nil },
		"bad key":                  func(r *ControlCleanupReport) { r.ReportKey = "has space" },
		"revision zero":            func(r *ControlCleanupReport) { r.Revision = 0 },
		"pending disposition":      func(r *ControlCleanupReport) { r.Links[1].Disposition = "pending" },
		"duplicate link":           func(r *ControlCleanupReport) { r.Links = append(r.Links, r.Links[1]) },
		"item state on a creator":  func(r *ControlCleanupReport) { r.Links[1].ItemState = strRef("retained") },
		"reason on a retained":     func(r *ControlCleanupReport) { r.Links[0].Reason = strRef("why") },
		"retained without subject": func(r *ControlCleanupReport) { r.Links[0].Subject = nil },
		"subject on a deleted": func(r *ControlCleanupReport) {
			r.Links[0].Action, r.Links[0].ItemState = "delete", strRef("deleted")
		},
		"refused without reason": func(r *ControlCleanupReport) { r.Links[0].ItemState, r.Links[0].Subject = strRef("refused"), nil },
		"retained over delete":   func(r *ControlCleanupReport) { r.Links[0].Action = "delete" },
		"inspection as unknown":  func(r *ControlCleanupReport) { r.Links[1].Resource = "invented" },
	} {
		invalid := controlReport("rk-invalid", "native-report")
		invalid.Links = append([]CleanupLink(nil), invalid.Links...)
		mutate(&invalid)
		if _, err := room.repo.ReportControlCleanup(room.ctx, manager, control.ControlID, invalid); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("%s accepted: %v", name, err)
		}
	}
	if _, err := room.repo.ReportControlCleanup(room.ctx, manager, control.ControlID, report); !errors.Is(err, ErrControlNotConsumed) {
		t.Fatalf("report before consume: %v", err)
	}
	if _, err := room.repo.ConsumeServiceControl(room.ctx, manager, control.ControlID); !errors.Is(err, ErrCleanupHoldRequired) {
		t.Fatalf("consume without hold: %v", err)
	}
	// A similarly named hold or another service's exact ID is not a successor.
	openControlHold(t, room, "another-service", control.ControlID)
	if _, err := room.repo.ConsumeServiceControl(room.ctx, manager, control.ControlID); !errors.Is(err, ErrCleanupHoldRequired) {
		t.Fatalf("foreign hold: %v", err)
	}
	openControlHold(t, room, manager.ServiceID, control.ControlID)
	consumed, err := room.repo.ConsumeServiceControl(room.ctx, manager, control.ControlID)
	if err != nil || consumed.Replayed {
		t.Fatalf("consume: %+v %v", consumed, err)
	}
	if _, err := room.repo.ReportControlCleanup(room.ctx, manager, control.ControlID, report); !errors.Is(err, ErrBindingNotRetired) {
		t.Fatalf("report before retire: %v", err)
	}
	if _, err := room.repo.RetireServiceBinding(room.ctx, manager, control.BindingID); err != nil {
		t.Fatal(err)
	}
	wrongRevision := report
	wrongRevision.Revision = 2
	if _, err := room.repo.ReportControlCleanup(room.ctx, manager, control.ControlID, wrongRevision); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("a revision the core never recorded: %v", err)
	}
	wrongKind := report
	wrongKind.Kind = "abandon"
	if _, err := room.repo.ReportControlCleanup(room.ctx, manager, control.ControlID, wrongKind); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an abandon report for a dismissal control: %v", err)
	}

	// Row 1: first key, first body.
	reported, err := room.repo.ReportControlCleanup(room.ctx, manager, control.ControlID, report)
	if err != nil || reported.Report.Application != "applied" || reported.Report.Replayed || reported.Revision != 1 {
		t.Fatalf("report: %+v %v", reported, err)
	}
	if _, err := room.store.DB().Exec("UPDATE service_work_holds SET released_at_us=created_at_us WHERE service_id=? AND hold_id=?", manager.ServiceID, "ctl:"+control.ControlID); err != nil {
		t.Fatal(err)
	}
	room.clock.Advance(time.Second)
	if replay, err := room.repo.ConsumeServiceControl(room.ctx, manager, control.ControlID); err != nil || !replay.Replayed || !replay.ConsumedAt.Equal(consumed.ConsumedAt) {
		t.Fatalf("consume replay after release: %+v %v", replay, err)
	}
	// Row 2: same key, same body replays the stored application.
	if replay, err := room.repo.ReportControlCleanup(room.ctx, manager, control.ControlID, report); err != nil || replay.Report.Application != "applied" || !replay.Report.Replayed {
		t.Fatalf("report replay after release: %+v %v", replay, err)
	}
	// Row 3: same key, different body is an idempotency conflict with no row.
	changed := report
	changed.Links = append([]CleanupLink(nil), report.Links...)
	changed.Links[1].ResourceID = "res_another"
	if _, err := room.repo.ReportControlCleanup(room.ctx, manager, control.ControlID, changed); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("same key, different body: %v", err)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM service_control_report_conflicts", 0)
	assertCount(t, room.store.DB(), "SELECT count(*) FROM service_control_report_ledger", 1)
	// Row 4: a new key with the stored result is a duplicate, persisted so its
	// own replay is a duplicate too.
	second := report
	second.ReportKey = "rk-second"
	duplicate, err := room.repo.ReportControlCleanup(room.ctx, manager, control.ControlID, second)
	if err != nil || duplicate.Report.Application != "duplicate" || duplicate.Report.Replayed {
		t.Fatalf("duplicate: %+v %v", duplicate, err)
	}
	if again, err := room.repo.ReportControlCleanup(room.ctx, manager, control.ControlID, second); err != nil || again.Report.Application != "duplicate" || !again.Report.Replayed {
		t.Fatalf("duplicate replay: %+v %v", again, err)
	}
	// Row 5: a new key with a different result is retained as a conflict, one
	// row per (control, revision, key), and the stored result never changes.
	different := changed
	different.ReportKey = "rk-different"
	conflicted, err := room.repo.ReportControlCleanup(room.ctx, manager, control.ControlID, different)
	if !errors.Is(err, ErrControlReportConflict) || conflicted.Report.Application != "conflict_recorded" || conflicted.Report.ReportKey != "rk-different" {
		t.Fatalf("conflict: %+v %v", conflicted, err)
	}
	if again, err := room.repo.ReportControlCleanup(room.ctx, manager, control.ControlID, different); !errors.Is(err, ErrControlReportConflict) || again.Report.Application != "conflict_recorded" || !again.Report.Replayed {
		t.Fatalf("conflict replay: %+v %v", again, err)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM service_control_report_conflicts", 1)
	var body, reporter string
	if err := room.store.DB().QueryRow("SELECT result_json, service_session_id FROM service_control_report_conflicts WHERE report_key='rk-different'").Scan(&body, &reporter); err != nil {
		t.Fatal(err)
	}
	_, wantBody, _ := different.canonical()
	_ = wantBody
	wantResult, _, _ := different.canonical()
	if body != string(wantResult) || reporter != manager.SessionID {
		t.Fatalf("conflict not retained: %s %s", body, reporter)
	}
	storedResult, _, _ := report.canonical()
	var original, immutable string
	if err := room.store.DB().QueryRow("SELECT result_json FROM control_outbox WHERE control_id=?", control.ControlID).Scan(&original); err != nil {
		t.Fatal(err)
	}
	if err := room.store.DB().QueryRow("SELECT result_json FROM service_control_results WHERE control_id=? AND revision=1", control.ControlID).Scan(&immutable); err != nil {
		t.Fatal(err)
	}
	if original != string(storedResult) || immutable != string(storedResult) {
		t.Fatalf("the stored result changed: outbox=%s results=%s", original, immutable)
	}
	for _, statement := range []string{
		"UPDATE control_outbox SET result_json=NULL",
		"UPDATE control_outbox SET consumed_at_us=NULL",
		"DELETE FROM service_control_results",
		"UPDATE service_control_results SET result_json='{}'",
		"DELETE FROM service_control_report_ledger",
		"UPDATE service_control_report_ledger SET application='applied'",
		"DELETE FROM service_control_report_conflicts",
		"UPDATE service_control_report_conflicts SET result_json='{}'",
		"DELETE FROM control_outbox",
	} {
		if _, err := room.store.DB().Exec(statement); err == nil {
			t.Fatalf("durable fact was erased: %s", statement)
		}
	}
}

func TestServiceControlCurrentCleanupViewDoesNotRewriteMutationReplay(t *testing.T) {
	for _, deletion := range []bool{false, true} {
		t.Run(fmt.Sprint(deletion), func(t *testing.T) {
			room := newRoomFixture(t)
			manager := installManagedServiceFixture(t, room)
			claim, err := claimRegistered(t, room, manager, ManagedControlClaimRequest{Subject: AgentSubject{Namespace: "codex", Value: "native"}, DisplayName: "Worker", BindingID: "binding", AcquisitionID: "acq"})
			if err != nil {
				t.Fatal(err)
			}
			member, err := room.repo.GetMember(room.ctx, claim.MemberID)
			if err != nil {
				t.Fatal(err)
			}
			request := DismissRequest{MemberID: member.ID, ExpectedRevision: member.Revision, Confirm: true, IdempotencyKey: "dismiss"}
			first, err := room.repo.DismissMember(room.ctx, room.actor, request)
			if err != nil || first.Cleanup != CleanupPending {
				t.Fatalf("dismiss: %+v %v", first, err)
			}
			page, err := room.repo.ListServiceControls(room.ctx, manager, 100, "")
			if err != nil || len(page.Controls) != 1 {
				t.Fatalf("list: %+v %v", page, err)
			}
			control := page.Controls[0]
			if deletion {
				// Model an already-durable pre-cutoff true control, not a new request.
				if _, err := room.store.DB().Exec(`UPDATE control_outbox SET options_json='{"delete_native_session":true}' WHERE control_id=?`, control.ControlID); err != nil {
					t.Fatal(err)
				}
			}
			openControlHold(t, room, manager.ServiceID, control.ControlID)
			if _, err := room.repo.ConsumeServiceControl(room.ctx, manager, control.ControlID); err != nil {
				t.Fatal(err)
			}
			if _, err := room.repo.RetireServiceBinding(room.ctx, manager, control.BindingID); err != nil {
				t.Fatal(err)
			}
			report := controlReport("rk-view", "native")
			want := CleanupProved
			if deletion {
				// A requested delete the route could not perform keeps the
				// conversation: partial.
				report.Outcome, want = "partial", CleanupPartial
				report.Links[0].Action, report.Links[0].Disposition = "delete", "not_performed"
				report.Links[0].ItemState, report.Links[0].Reason, report.Links[0].Subject = strRef("unsupported"), strRef("native_delete_unsupported"), nil
			}
			if _, err := room.repo.ReportControlCleanup(room.ctx, manager, control.ControlID, report); err != nil {
				t.Fatal(err)
			}
			current, err := room.repo.GetDismissal(room.ctx, member.ID)
			if err != nil || current.Cleanup != want {
				t.Fatalf("current: %+v %v", current, err)
			}
			replay, err := room.repo.DismissMember(room.ctx, room.actor, request)
			if err != nil || !replay.Replayed || replay.Cleanup != CleanupPending || string(replay.Response) != string(first.Response) {
				t.Fatalf("frozen replay: %+v %v", replay, err)
			}
		})
	}
}

func TestServiceControlsScopePagesAndServiceReplacement(t *testing.T) {
	room := newRoomFixture(t)
	manager := installManagedServiceFixture(t, room)
	for i := 0; i < 3; i++ {
		removalControl(t, room, manager, fmt.Sprint(i))
	}
	page, err := room.repo.ListServiceControls(room.ctx, manager, 1, "")
	if err != nil || len(page.Controls) != 1 || page.NextAfter == nil {
		t.Fatalf("first page: %+v %v", page, err)
	}
	second, err := room.repo.ListServiceControls(room.ctx, manager, 1, *page.NextAfter)
	if err != nil || second.Controls[0].ControlID <= page.Controls[0].ControlID || second.NextAfter == nil {
		t.Fatalf("second page: %+v %v", second, err)
	}
	last, err := room.repo.ListServiceControls(room.ctx, manager, 1, *second.NextAfter)
	if err != nil || len(last.Controls) != 1 || last.NextAfter != nil {
		t.Fatalf("last page: %+v %v", last, err)
	}
	foreignID := last.Controls[0].ControlID
	if _, err := room.store.DB().Exec("UPDATE worker_bindings SET service_id='foreign' WHERE binding_id=?", last.Controls[0].BindingID); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.ConsumeServiceControl(room.ctx, manager, foreignID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("foreign consume: %v", err)
	}
	if _, err := room.repo.ReportControlCleanup(room.ctx, manager, foreignID, controlReport("rk-foreign", "native")); !errors.Is(err, ErrForbidden) {
		t.Fatalf("foreign report: %v", err)
	}
	newManager := replaceServiceSession(t, room, manager)
	if _, err := room.repo.ListServiceControls(room.ctx, manager, 100, ""); !errors.Is(err, ErrBridgeServiceFence) {
		t.Fatalf("old service: %v", err)
	}
	page, err = room.repo.ListServiceControls(room.ctx, newManager, 100, "")
	if err != nil || len(page.Controls) != 2 {
		t.Fatalf("replacement service: %+v %v", page, err)
	}
	operator := newManager
	operator.Actor.Role = session.RoleOperator
	if _, err := room.repo.ListServiceControls(room.ctx, operator, 100, ""); !errors.Is(err, ErrForbidden) {
		t.Fatalf("operator: %v", err)
	}
}

func TestBindingRetirementFencesClaimRegisterAttachButAllowsExactHandback(t *testing.T) {
	room := newRoomFixture(t)
	manager := installManagedServiceFixture(t, room)
	request := ManagedControlClaimRequest{Subject: AgentSubject{Namespace: "codex", Value: "native"}, DisplayName: "Worker", BindingID: "binding", AcquisitionID: "acq"}
	claim, err := claimRegistered(t, room, manager, request)
	if err != nil {
		t.Fatal(err)
	}
	retired, err := room.repo.RetireServiceBinding(room.ctx, manager, request.BindingID)
	if err != nil || retired.Replayed || retired.Binding.MemberID == nil || *retired.Binding.MemberID != claim.MemberID || *retired.ControlOwner != *claim.Owner {
		t.Fatalf("retire: %+v %v", retired, err)
	}
	if _, err := room.repo.ClaimManagedControl(room.ctx, manager, request); !errors.Is(err, ErrBindingRetired) {
		t.Fatalf("claim replay: %v", err)
	}
	if _, err := registerNew(room, manager, "binding", "spawn", "cmd-binding", nil); !errors.Is(err, ErrBindingRetired) {
		t.Fatalf("register replay: %v", err)
	}
	if _, err := confirmBinding(room, manager, "binding", claim.MemberID); !errors.Is(err, ErrBindingRetired) {
		t.Fatalf("confirm: %v", err)
	}
	owner := manager
	owner.BindingID, owner.AcquisitionID, owner.OwnershipRevision = "binding", "acq", claim.Owner.Revision
	owner.EffectAuthority = claim.Owner.EffectAuthority
	if _, err := room.repo.IssueAgentSession(room.ctx, AgentSessionRequest{ManagedOwner: &owner, Subject: request.Subject, DisplayName: "Worker", AdapterID: "fixture", AdapterVersion: "1"}); !errors.Is(err, ErrBindingRetired) {
		t.Fatalf("attach: %v", err)
	}
	if _, err := room.repo.ReleaseManagedControl(room.ctx, manager, ManagedControlReleaseRequest{MemberID: claim.MemberID, Owner: *claim.Owner}); err != nil {
		t.Fatal(err)
	}
	room.clock.Advance(time.Second)
	replay, err := room.repo.RetireServiceBinding(room.ctx, manager, "binding")
	if err != nil || !replay.Replayed || !replay.Binding.RetiredAt.Equal(retired.Binding.RetiredAt) || replay.ControlOwner.ControlMode != "byoc" {
		t.Fatalf("fresh owner on replay: %+v %v", replay, err)
	}
	request.BindingID, request.AcquisitionID, request.ExpectedRevision = "new-binding", "new-acq", claim.Owner.Revision
	newClaim, err := claimRegistered(t, room, manager, request)
	if err != nil || newClaim.MemberID != claim.MemberID {
		t.Fatalf("new binding: %+v %v", newClaim, err)
	}
}

func TestUnknownBindingRetirementAndRegistrationRace(t *testing.T) {
	room := newRoomFixture(t)
	manager := installManagedServiceFixture(t, room)
	retired, err := room.repo.RetireServiceBinding(room.ctx, manager, "never-registered")
	if err != nil || retired.Replayed || retired.Binding.MemberID != nil || retired.ControlOwner != nil {
		t.Fatalf("unknown retirement: %+v %v", retired, err)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM worker_bindings", 0)
	if _, err := confirmBinding(room, manager, "never-registered", ""); !errors.Is(err, ErrBindingRetired) {
		t.Fatalf("late adoption: %v", err)
	}
	if _, err := registerNew(room, manager, "never-registered", "spawn", "cmd", nil); !errors.Is(err, ErrBindingRetired) {
		t.Fatalf("late registration: %v", err)
	}
	restarted := replaceServiceSession(t, room, manager)
	if replay, err := room.repo.RetireServiceBinding(room.ctx, restarted, "never-registered"); err != nil || !replay.Replayed || !replay.Binding.RetiredAt.Equal(retired.Binding.RetiredAt) {
		t.Fatalf("replacement replay: %+v %v", replay, err)
	}
	for i := 0; i < 12; i++ {
		id := fmt.Sprintf("race-%d", i)
		var wg sync.WaitGroup
		var registrationErr, retirementErr error
		wg.Add(2)
		go func() { defer wg.Done(); _, registrationErr = registerNew(room, restarted, id, "spawn", "cmd", nil) }()
		go func() { defer wg.Done(); _, retirementErr = room.repo.RetireServiceBinding(room.ctx, restarted, id) }()
		wg.Wait()
		if retirementErr != nil || (registrationErr != nil && !errors.Is(registrationErr, ErrBindingRetired)) {
			t.Fatalf("race: %v / %v", registrationErr, retirementErr)
		}
		if _, err := confirmBinding(room, restarted, id, ""); !errors.Is(err, ErrBindingRetired) {
			t.Fatalf("race unfenced: %v", err)
		}
	}
	if _, err := room.store.DB().Exec("INSERT INTO worker_binding_tombstones VALUES('foreign', 'other-service', 1, 'remove')"); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.RetireServiceBinding(room.ctx, restarted, "foreign"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("foreign retirement: %v", err)
	}
	if _, err := registerNew(room, restarted, "foreign", "spawn", "cmd", nil); !errors.Is(err, ErrForbidden) {
		t.Fatalf("foreign registration: %v", err)
	}
}

func TestServiceControlRepositoryFinalizersDuringDrain(t *testing.T) {
	room := newRoomFixture(t)
	manager := installManagedServiceFixture(t, room)
	control, claim := removalControl(t, room, manager, "drain")
	openControlHold(t, room, manager.ServiceID, control.ControlID)
	room.repo.BeginDrain()
	if _, err := room.repo.ListServiceControls(room.ctx, manager, 100, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.ConsumeServiceControl(room.ctx, manager, control.ControlID); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.RetireServiceBinding(room.ctx, manager, control.BindingID); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.ReportControlCleanup(room.ctx, manager, control.ControlID, controlReport("rk-drain", "native-drain")); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.ReleaseManagedControl(room.ctx, manager, ManagedControlReleaseRequest{MemberID: claim.MemberID, Owner: *claim.Owner}); err != nil {
		t.Fatal(err)
	}
	if _, err := registerNew(room, manager, "ordinary", "spawn", "cmd", nil); !errors.Is(err, ErrServerStopping) {
		t.Fatalf("new work during drain: %v", err)
	}
}

func TestServiceControlTraversalRestartsToFindNewIDsBeforeCursor(t *testing.T) {
	room := newRoomFixture(t)
	manager := installManagedServiceFixture(t, room)
	for i := 0; i < 3; i++ {
		removalControl(t, room, manager, fmt.Sprint(i))
	}
	first, err := room.repo.ListServiceControls(room.ctx, manager, 1, "")
	if err != nil || first.NextAfter == nil {
		t.Fatalf("first: %+v %v", first, err)
	}
	const before = "ctl_00000000000000000000000000"
	if before >= *first.NextAfter {
		t.Fatal("fixture cursor must sort after the inserted ID")
	}
	// Model another control admitted behind the active traversal's cursor.
	if _, err := room.store.DB().Exec("UPDATE control_outbox SET control_id=? WHERE control_id=(SELECT max(control_id) FROM control_outbox)", before); err != nil {
		t.Fatal(err)
	}
	tail, err := room.repo.ListServiceControls(room.ctx, manager, 100, *first.NextAfter)
	if err != nil || len(tail.Controls) != 1 || tail.NextAfter != nil {
		t.Fatalf("tail: %+v %v", tail, err)
	}
	restart, err := room.repo.ListServiceControls(room.ctx, manager, 100, "")
	if err != nil || len(restart.Controls) != 3 || restart.Controls[0].ControlID != before {
		t.Fatalf("rescan lost control: %+v %v", restart, err)
	}
}

func TestOperationControlListsAndConsumesExactHandover(t *testing.T) {
	room := newRoomFixture(t)
	actor := installManagedServiceFixture(t, room)
	authority := seedEffectCommand(t, room, actor, "worker.spawn")
	controlID := mustGenerateID(t, "ctl")
	if _, err := room.store.DB().Exec(`INSERT INTO service_command_abandon_controls(control_id,command_id,service_id,target_effect_epoch,hold_id,created_at_us) VALUES(?,?,?,?,?,1)`, controlID, authority.CommandID, actor.ServiceID, authority.Epoch, "ctl:"+controlID); err != nil {
		t.Fatal(err)
	}
	page, err := room.repo.ListServiceControls(room.ctx, actor, 100, "")
	if err != nil || len(page.Controls) != 1 || page.Controls[0].TargetKind != "operation" || page.Controls[0].TargetCommandID != authority.CommandID || page.Controls[0].EffectEpochCaptured != authority.Epoch || page.Controls[0].EffectEpochAfter != authority.Epoch+1 {
		t.Fatalf("page=%+v err=%v", page, err)
	}
	handover := ServiceControlHandover{ObligationID: "obligation-operation", ObligationRevision: 3, HoldID: "operation-successor"}
	if _, err := room.store.DB().Exec(`INSERT INTO service_work_holds(service_id,hold_id,created_at_us) VALUES(?,?,1)`, actor.ServiceID, handover.HoldID); err != nil {
		t.Fatal(err)
	}
	first, err := room.repo.ConsumeServiceControl(room.ctx, actor, controlID, handover)
	if err != nil || first.Replayed {
		t.Fatalf("first=%+v err=%v", first, err)
	}
	if _, err := room.store.DB().Exec(`UPDATE service_work_holds SET released_at_us=2 WHERE service_id=? AND hold_id=?`, actor.ServiceID, handover.HoldID); err != nil {
		t.Fatal(err)
	}
	replay, err := room.repo.ConsumeServiceControl(room.ctx, actor, controlID, handover)
	if err != nil || !replay.Replayed || !replay.ConsumedAt.Equal(first.ConsumedAt) {
		t.Fatalf("replay=%+v err=%v", replay, err)
	}
	handover.ObligationRevision++
	if _, err := room.repo.ConsumeServiceControl(room.ctx, actor, controlID, handover); !errors.Is(err, ErrControlResultConflict) {
		t.Fatalf("changed handover=%v", err)
	}
}
