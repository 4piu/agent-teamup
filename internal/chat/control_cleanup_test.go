package chat

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
)

// seedServiceCommand inserts a dispatched command and moves it to the state
// the test needs through the transitions the table's constraints allow.
func seedServiceCommand(t *testing.T, room *roomFixture, actor ManagedServiceActor, operation, arguments, state, result string) string {
	t.Helper()
	id := mustGenerateID(t, "cmd")
	now := room.clock.Now().UnixMicro()
	if _, err := room.store.DB().Exec(`INSERT INTO plugin_service_commands(
command_id,service_id,service_session_id,operation_id,operation_version,operation_destructive,
arguments_json,result_schema_json,requester_role,requester_scope,idempotency_key,request_digest_sha256,
state,revision,created_at_us,updated_at_us,dispatched_at_us)
VALUES(?,?,?,?,1,1,?,'{}','operator','operator',?,?,'dispatched',2,?,?,?)`,
		id, actor.ServiceID, actor.SessionID, operation, arguments, id, make([]byte, 32), now, now, now); err != nil {
		t.Fatal(err)
	}
	var statement string
	var values []any
	switch state {
	case "dispatched":
		return id
	case "cancelling":
		statement = `UPDATE plugin_service_commands SET state='cancelling',effect_epoch=2,effect_cutoff_reason='cancel' WHERE command_id=?`
	case "forced":
		statement = `UPDATE plugin_service_commands SET state='forced',effect_epoch=2,effect_cutoff_reason='abandon',terminal_at_us=updated_at_us,terminal_code='forced',terminal_summary='abandoned' WHERE command_id=?`
	case "succeeded":
		statement = `UPDATE plugin_service_commands SET state='succeeded',terminal_at_us=updated_at_us,terminal_code='succeeded',terminal_summary='ok',result_json=?,reporting_session_id=? WHERE command_id=?`
		values = append(values, result, actor.SessionID)
	default:
		t.Fatalf("unsupported seed state %q", state)
	}
	if _, err := room.store.DB().Exec(statement, append(values, id)...); err != nil {
		t.Fatal(err)
	}
	return id
}

func cleanedReport(kind string, links ...CleanupLink) ControlCleanupReport {
	if links == nil {
		links = []CleanupLink{}
	}
	return ControlCleanupReport{ReportKey: "rk-" + kind, Revision: 1, Kind: kind, Outcome: "cleaned", Links: links}
}

var creatorSettled = CleanupLink{Resource: "creator", ResourceID: "res_creator", Action: "settle", Disposition: "satisfied"}

// An abandon needs no binding: its control exists from the commit that forced
// the command, and it is reported once consumed.
func TestAbandonControlReportNeedsNoBindingButIsOwnedAndConsumed(t *testing.T) {
	room := newRoomFixture(t)
	manager := installManagedServiceFixture(t, room)
	target := seedServiceCommand(t, room, manager, "worker.spawn", `{}`, "forced", "")
	controlID := mustGenerateID(t, "ctl")
	now := room.clock.Now().UnixMicro()
	if _, err := room.store.DB().Exec(`INSERT INTO service_command_abandon_controls(control_id,command_id,service_id,target_effect_epoch,hold_id,created_at_us) VALUES(?,?,?,?,?,?)`,
		controlID, target, manager.ServiceID, 1, "ctl:"+controlID, now); err != nil {
		t.Fatal(err)
	}
	report := cleanedReport("abandon", creatorSettled)
	if _, err := room.repo.ReportControlCleanup(room.ctx, manager, controlID, report); !errors.Is(err, ErrControlNotConsumed) {
		t.Fatalf("before consume: %v", err)
	}
	openControlHold(t, room, manager.ServiceID, controlID)
	if _, err := room.repo.ConsumeServiceControl(room.ctx, manager, controlID); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.ReportControlCleanup(room.ctx, manager, controlID, ControlCleanupReport{ReportKey: "rk-rev", Revision: 2, Kind: "abandon", Outcome: "cleaned", Links: []CleanupLink{creatorSettled}}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("an unrecorded revision: %v", err)
	}
	if _, err := room.repo.ReportControlCleanup(room.ctx, manager, controlID, cleanedReport("dismissal", creatorSettled)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a dismissal report for an abandon: %v", err)
	}
	reported, err := room.repo.ReportControlCleanup(room.ctx, manager, controlID, report)
	if err != nil || reported.Report.Application != "applied" {
		t.Fatalf("abandon report: %+v %v", reported, err)
	}
	if _, err := room.store.DB().Exec(`UPDATE service_command_abandon_controls SET service_id='another' WHERE control_id=?`, controlID); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.ReportControlCleanup(room.ctx, manager, controlID, report); !errors.Is(err, ErrForbidden) {
		t.Fatalf("another service's abandon: %v", err)
	}
}

func seedCancelRecord(t *testing.T, room *roomFixture, actor ManagedServiceActor, decision string) string {
	t.Helper()
	target := seedServiceCommand(t, room, actor, "worker.spawn", `{}`, "cancelling", "")
	cancel := seedServiceCommand(t, room, actor, "worker.cancel", `{}`, "succeeded", `{}`)
	controlID := "ctl_" + cancel[len("cmd_"):]
	if _, err := room.store.DB().Exec(`INSERT INTO service_command_cancel_records(cancel_command_id,target_command_id,service_id,request_digest_sha256,decision,target_effect_epoch,obligation_id,obligation_revision,hold_id,target_final,result_json,created_at_us)
VALUES(?,?,?,?,?,1,?,1,?,'cancelling','{}',?)`, cancel, target, actor.ServiceID, make([]byte, 32), decision, controlID, "ctl:"+controlID, room.clock.Now().UnixMicro()); err != nil {
		t.Fatal(err)
	}
	return controlID
}

// A cancel obligation exists from its record-cancel, for both decisions. An
// admitted one reports cleaned or partial; a not-applicable one reports
// not_applicable with no links, and each decision refuses the other's outcome.
func TestCancelControlReportFollowsItsRecordedDecision(t *testing.T) {
	room := newRoomFixture(t)
	manager := installManagedServiceFixture(t, room)
	admitted := seedCancelRecord(t, room, manager, "admitted")
	notApplicable := seedCancelRecord(t, room, manager, "not_applicable")
	cancelReport := func(outcome string, links ...CleanupLink) ControlCleanupReport {
		if links == nil {
			links = []CleanupLink{}
		}
		return ControlCleanupReport{ReportKey: "rk-cancel-" + outcome, Revision: 1, Kind: "cancel", Outcome: outcome, Links: links}
	}
	if _, err := room.repo.ReportControlCleanup(room.ctx, manager, notApplicable, cancelReport("cleaned")); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("cleaned for a not-applicable cancel: %v", err)
	}
	if _, err := room.repo.ReportControlCleanup(room.ctx, manager, admitted, cancelReport("not_applicable")); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("not_applicable for an admitted cancel: %v", err)
	}
	if _, err := room.repo.ReportControlCleanup(room.ctx, manager, mustGenerateID(t, "ctl"), cancelReport("cleaned")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an unrecorded cancel control: %v", err)
	}
	if reported, err := room.repo.ReportControlCleanup(room.ctx, manager, notApplicable, cancelReport("not_applicable")); err != nil || reported.Report.Application != "applied" {
		t.Fatalf("not applicable: %+v %v", reported, err)
	}
	unresolved := CleanupLink{Resource: "process", ResourceID: "res_process", Action: "stop", Disposition: "unresolved_by_operator"}
	if reported, err := room.repo.ReportControlCleanup(room.ctx, manager, admitted, cancelReport("partial", creatorSettled, unresolved)); err != nil || reported.Report.Application != "applied" {
		t.Fatalf("admitted partial: %+v %v", reported, err)
	}
}

// A remove has no core control: its record is a succeeded worker.remove
// command of the same service whose result names the control and revision and
// whose request names the binding. An upgrade command (another command ID) is
// the same control at the next revision.
func TestRemoveReportIsCorrelatedToASucceededWorkerRemoveResult(t *testing.T) {
	room := newRoomFixture(t)
	manager := installManagedServiceFixture(t, room)
	_, claim := removalControl(t, room, manager, "remove")
	var bindingID string
	if err := room.store.DB().QueryRow(`SELECT binding_id FROM worker_bindings WHERE binding_id='binding-remove'`).Scan(&bindingID); err != nil {
		t.Fatal(err)
	}
	_ = claim
	controlID := mustGenerateID(t, "ctl")
	arguments := fmt.Sprintf(`{"binding_id":%q}`, bindingID)
	report := cleanedReport("remove", creatorSettled)
	if _, err := room.repo.ReportControlCleanup(room.ctx, manager, controlID, report); !errors.Is(err, ErrControlNotRecorded) {
		t.Fatalf("no worker.remove yet: %v", err)
	}
	pending := seedServiceCommand(t, room, manager, "worker.remove", arguments, "dispatched", "")
	if _, err := room.repo.ReportControlCleanup(room.ctx, manager, controlID, report); !errors.Is(err, ErrControlNotRecorded) {
		t.Fatalf("an unfinished worker.remove: %v", err)
	}
	if _, err := room.store.DB().Exec(`UPDATE plugin_service_commands SET state='succeeded',terminal_at_us=updated_at_us,terminal_code='succeeded',terminal_summary='ok',result_json=?,reporting_session_id=? WHERE command_id=?`,
		fmt.Sprintf(`{"control_id":%q,"decision":"admitted","revision":1}`, controlID), manager.SessionID, pending); err != nil {
		t.Fatal(err)
	}
	// The retired-binding rule still applies, so the refusal is retryable.
	if _, err := room.repo.ReportControlCleanup(room.ctx, manager, controlID, report); !errors.Is(err, ErrBindingNotRetired) {
		t.Fatalf("binding not retired: %v", err)
	}
	if _, err := room.repo.RetireServiceBinding(room.ctx, manager, bindingID); err != nil {
		t.Fatal(err)
	}
	if reported, err := room.repo.ReportControlCleanup(room.ctx, manager, controlID, report); err != nil || reported.Report.Application != "applied" {
		t.Fatalf("remove report: %+v %v", reported, err)
	}
	// An upgrade is another worker.remove command naming the same control at
	// revision 2.
	upgrade := report
	upgrade.ReportKey, upgrade.Revision = "rk-upgrade", 2
	if _, err := room.repo.ReportControlCleanup(room.ctx, manager, controlID, upgrade); !errors.Is(err, ErrControlNotRecorded) {
		t.Fatalf("an upgrade before its command: %v", err)
	}
	seedServiceCommand(t, room, manager, "worker.remove", arguments, "succeeded", fmt.Sprintf(`{"control_id":%q,"decision":"admitted","revision":2}`, controlID))
	if reported, err := room.repo.ReportControlCleanup(room.ctx, manager, controlID, upgrade); err != nil || reported.Report.Application != "applied" || reported.Revision != 2 {
		t.Fatalf("upgrade report: %+v %v", reported, err)
	}
	// Another service's result is no record.
	foreign := mustGenerateID(t, "ctl")
	stranger := installOtherService(t, room)
	seedServiceCommand(t, room, stranger, "worker.remove", arguments, "succeeded", fmt.Sprintf(`{"control_id":%q,"decision":"admitted","revision":1}`, foreign))
	if _, err := room.repo.ReportControlCleanup(room.ctx, manager, foreign, cleanedReport("remove", creatorSettled)); !errors.Is(err, ErrControlNotRecorded) {
		t.Fatalf("another service's worker.remove: %v", err)
	}
}

// installOtherService is a second enabled service, for ownership checks.
func installOtherService(t *testing.T, room *roomFixture) ManagedServiceActor {
	t.Helper()
	serviceID, sessionID := mustGenerateID(t, "svc"), mustGenerateID(t, "ses")
	now := room.clock.Now().UnixMicro()
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO plugin_enablements(plugin_id, component_kind, service_id, enabled,
approved_registration_path, approved_registration_revision, revision, created_at_us, updated_at_us)
VALUES('teamup.other-service', 'service', ?, 1, '/fixture/other.json', 1, 1, ?, ?)`, []any{serviceID, now, now}},
		{`INSERT INTO plugin_service_sessions(session_id, service_id, enablement_revision,
server_instance_id, status, issued_at_us, last_renewed_at_us, expires_at_us)
VALUES(?, ?, 1, 'instance-a', 'active', ?, ?, ?)`, []any{sessionID, serviceID, now, now, now + 60_000_000}},
		{`INSERT INTO plugin_service_current_sessions(service_id, session_id) VALUES(?, ?)`, []any{serviceID, sessionID}},
	} {
		if _, err := room.store.DB().Exec(statement.query, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	return ManagedServiceActor{SessionID: sessionID, ServerInstanceID: "instance-a", ServiceID: serviceID, PluginID: "teamup.other-service", EnablementRevision: 1}
}

func link(resource, action, disposition string, item, reason string, subject bool) CleanupLink {
	value := CleanupLink{Resource: resource, ResourceID: "res_" + resource + action, Action: action, Disposition: disposition}
	if item != "" {
		value.ItemState = &item
	}
	if reason != "" {
		value.Reason = &reason
	}
	if subject {
		value.Subject = &CleanupSubject{Namespace: "codex", Value: "thread"}
	}
	return value
}

// Every item state of a native conversation, with the outcome it implies. The
// inspection resource is its own kind and never a launch attempt.
func TestEveryNativeItemStateAndOutcomeIsAcceptedOrRefused(t *testing.T) {
	for _, test := range []struct {
		name    string
		outcome string
		links   []CleanupLink
		valid   bool
	}{
		{"retained", "cleaned", []CleanupLink{link("native_session", "retain", "satisfied", "retained", "", true)}, true},
		{"retained after transfer", "cleaned", []CleanupLink{link("native_session", "retain", "transferred", "retained", "", true)}, true},
		{"archived", "cleaned", []CleanupLink{link("native_session", "archive", "satisfied", "archived", "", true)}, true},
		{"deleted", "cleaned", []CleanupLink{link("native_session", "delete", "satisfied", "deleted", "", false)}, true},
		{"not performed delete", "partial", []CleanupLink{link("native_session", "delete", "not_performed", "not_performed", "the native disposition definitely did not happen", false)}, true},
		{"unsupported kept", "partial", []CleanupLink{link("native_session", "retain", "satisfied", "unsupported", "native_delete_unsupported", false)}, true},
		{"unscoped request", "partial", []CleanupLink{link("native_session", "delete", "not_performed", "refused", "store_scope_unknown", false)}, true},
		{"unresolved by operator", "partial", []CleanupLink{link("native_session", "delete", "unresolved_by_operator", "unresolved_by_operator", "", false)}, true},
		{"inspection and launch attempt", "cleaned", []CleanupLink{link("inspection", "stop", "satisfied", "", "", false), link("launch_attempt", "stop", "satisfied", "", "", false)}, true},
		{"cleaned with an unsupported item", "cleaned", []CleanupLink{link("native_session", "retain", "satisfied", "unsupported", "x", false)}, false},
		{"cleaned with an unresolved link", "cleaned", []CleanupLink{link("process", "stop", "unresolved_by_operator", "", "", false)}, false},
		{"partial with every link proved", "partial", []CleanupLink{link("process", "stop", "satisfied", "", "", false)}, false},
		{"archived item over a delete link", "cleaned", []CleanupLink{link("native_session", "delete", "satisfied", "archived", "", true)}, false},
		{"deleted item over a retain link", "cleaned", []CleanupLink{link("native_session", "retain", "satisfied", "deleted", "", false)}, false},
		{"retained over an unresolved link", "partial", []CleanupLink{link("native_session", "retain", "unresolved_by_operator", "retained", "", true)}, false},
		{"not_performed item over a satisfied link", "partial", []CleanupLink{link("native_session", "delete", "satisfied", "not_performed", "x", false)}, false},
		{"unresolved item over a satisfied link", "partial", []CleanupLink{link("native_session", "delete", "satisfied", "unresolved_by_operator", "", false)}, false},
	} {
		report := ControlCleanupReport{ReportKey: "rk", Revision: 1, Kind: "dismissal", Outcome: test.outcome, Links: test.links}
		err := report.validate()
		if test.valid && err != nil {
			t.Errorf("%s: %v", test.name, err)
		}
		if !test.valid && !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("%s: accepted (%v)", test.name, err)
		}
	}
	canonical, _, err := (ControlCleanupReport{ReportKey: "rk", Revision: 1, Kind: "abandon", Outcome: "cleaned", Links: []CleanupLink{link("inspection", "stop", "satisfied", "", "", false)}}).canonical()
	var decoded struct{ Links []map[string]any }
	if err != nil || json.Unmarshal(canonical, &decoded) != nil || decoded.Links[0]["resource"] != "inspection" {
		t.Fatalf("canonical = %s %v", canonical, err)
	}
}
