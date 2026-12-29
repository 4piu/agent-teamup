package chat

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/session"
)

func installWorkerHost(t *testing.T, room *roomFixture) (HostRef, Actor) {
	t.Helper()
	hostID, sessionID := mustGenerateID(t, "svc"), mustGenerateID(t, "ses")
	now := room.clock.Now().UnixMicro()
	statements := []struct {
		query string
		args  []any
	}{
		{`INSERT INTO plugin_enablements(plugin_id,component_kind,service_id,enabled,approved_registration_path,approved_registration_revision,revision,created_at_us,updated_at_us) VALUES(?,'service',?,1,'/fixture/plugin.json',1,1,?,?)`, []any{hostID, hostID, now, now}},
		{`INSERT INTO plugin_service_sessions(session_id,service_id,enablement_revision,server_instance_id,status,issued_at_us,last_renewed_at_us,expires_at_us) VALUES(?,?,1,?,'active',?,?,?)`, []any{sessionID, hostID, room.sessions.ServerInstanceID(), now, now, room.clock.Now().Add(time.Hour).UnixMicro()}},
		{`INSERT INTO plugin_service_current_sessions(service_id,session_id) VALUES(?,?)`, []any{hostID, sessionID}},
	}
	for _, statement := range statements {
		if _, err := room.store.DB().Exec(statement.query, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	return HostRef{HostID: hostID, Adapters: map[string]string{"test-adapter": "test-subject"}}, Actor{Role: session.RoleService, SessionID: sessionID, ServiceID: hostID}
}

func TestHostReportReplacementEmitsOneHintForIdenticalReports(t *testing.T) {
	room := newRoomFixture(t)
	host, actor := installWorkerHost(t, room)
	for i := 0; i < 2; i++ {
		if err := room.repo.PutHostReport(room.ctx, actor, host, CapabilityReport{DefaultFolder: "/fixture", Adapters: []AdapterCapabilities{}}); err != nil {
			t.Fatal(err)
		}
	}
	reports, err := room.repo.HostReports(room.ctx, []HostRef{host})
	if err != nil || reports[host.HostID].Report == nil || reports[host.HostID].ReportedAt == nil {
		t.Fatalf("host reports = %#v, %v", reports, err)
	}
	events, err := room.repo.ListPublicEvents(room.ctx, EventViewer{}, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, event := range events.Events {
		if event.EventType == "host.updated" {
			count++
			if event.ResourceType != "host" || event.ResourceID != host.HostID || event.ActorServiceID != host.HostID {
				t.Fatalf("host event = %+v", event)
			}
		}
	}
	if count != 1 {
		t.Fatalf("accepted identical reports produced %d hints, want 1", count)
	}
	if _, err := room.store.DB().Exec(`UPDATE plugin_service_sessions SET status='revoked',closed_at_us=?,close_code='test' WHERE session_id=?`, room.clock.Now().UnixMicro(), actor.SessionID); err != nil {
		t.Fatal(err)
	}
	if err := room.repo.PutHostReport(room.ctx, actor, host, CapabilityReport{DefaultFolder: "/fixture", Adapters: []AdapterCapabilities{}}); err == nil {
		t.Fatal("ended service session wrote a host report")
	}
}

func validWorkerReport() WorkerReport {
	model, effort, idle := "model-a", "high", "idle"
	return WorkerReport{Adapter: "claude-stream-json", State: "running", SubState: &idle, Model: &model, Effort: &effort,
		Limits: []RuntimeLimitWindow{{BucketID: "account", Slot: "five_hour", Kind: "five_hour", WindowMinutes: 300, UsedPercent: 50, Source: "claude.stream", ObservedAt: testEpoch}}, Context: &WorkerContext{UsedTokens: 12}}
}

func TestWorkerReportLatestHostAndCanonicalLiveProjection(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "worker-report")
	member, err := room.repo.GetMember(room.ctx, agent.Member.ID)
	if err != nil || member.Worker != nil {
		t.Fatalf("member before report = %#v, %v", member, err)
	}
	observer, _, err := room.repo.RegisterLive(room.ctx, room.operator.Handle)
	if err != nil {
		t.Fatal(err)
	}
	defer room.repo.UnregisterLive(observer)
	_, _ = room.repo.DrainLive(observer)
	host, actor := installWorkerHost(t, room)
	report := validWorkerReport()
	reason, failure := "Codex's last turn failed.", "exact failure\nfrom the app"
	report.Reason, report.ReasonDetail = &reason, &failure
	if err := room.repo.PutWorkerReport(room.ctx, actor, host, agent.Member.ID, report); err != nil {
		t.Fatal(err)
	}
	live, err := room.repo.DrainLive(observer)
	if err != nil || len(live) != 1 || live[0].Member == nil || live[0].Member.Member.Worker == nil || live[0].Member.Member.Worker.HostID != host.HostID {
		t.Fatalf("report publication = %#v, %v", live, err)
	}
	if got := live[0].Member.Member.Worker.ReasonDetail; got == nil || *got != failure {
		t.Fatalf("live failure detail = %v", got)
	}
	member, err = room.repo.GetMember(room.ctx, agent.Member.ID)
	if err != nil || member.Worker == nil || member.Worker.ReasonDetail == nil || *member.Worker.ReasonDetail != failure {
		t.Fatalf("member lost failure detail: %+v, %v", member.Worker, err)
	}
	var stored string
	if err := room.store.DB().QueryRowContext(room.ctx, "SELECT detail_json FROM worker_reports WHERE member_id=?", agent.Member.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	var storedFields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(stored), &storedFields); err != nil {
		t.Fatal(err)
	}
	if _, persisted := storedFields["reason_detail"]; persisted {
		t.Fatal("room stored the live failure detail")
	}
	if err := room.repo.PutWorkerReport(room.ctx, actor, host, agent.Member.ID, report); err != nil {
		t.Fatal(err)
	}
	if events, err := room.repo.DrainLive(observer); err != nil || len(events) != 1 || events[0].Kind != "live.member" {
		t.Fatalf("identical report publication = %#v, %v", events, err)
	}
	room.repo.endWorkerViewHostSessionLocked(host.HostID, actor.SessionID)
	live, err = room.repo.DrainLive(observer)
	if err != nil || len(live) != 1 || live[0].Member == nil || live[0].Member.Member.Worker == nil ||
		live[0].Member.Member.Worker.ReasonDetail != nil || live[0].Member.Member.Worker.Reason == nil {
		t.Fatalf("host session end did not clear the detail: %#v, %v", live, err)
	}
	second, secondActor := installWorkerHost(t, room)
	report.State, report.SubState, report.Reason, report.ReasonDetail = "stopped", nil, nil, nil
	report.Limits = []RuntimeLimitWindow{}
	if err := room.repo.PutWorkerReport(room.ctx, secondActor, second, agent.Member.ID, report); err != nil {
		t.Fatal(err)
	}
	member, err = room.repo.GetMember(room.ctx, agent.Member.ID)
	if err != nil || member.Worker == nil || member.Worker.State != "stopped" || member.Worker.HostID != second.HostID || len(member.Worker.Limits) != 0 {
		t.Fatalf("latest-host projection = %#v, %v", member.Worker, err)
	}
	raw, err := json.Marshal(member)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]json.RawMessage
	_ = json.Unmarshal(raw, &wire)
	var worker map[string]json.RawMessage
	_ = json.Unmarshal(wire["worker"], &worker)
	if len(worker) != 14 || string(worker["reason_detail"]) != "null" || string(worker["activity"]) != "null" || string(worker["autocompact"]) != "null" || string(worker["limits"]) != "[]" || string(worker["context"]) != `{"used_tokens":12,"window_tokens":null}` {
		t.Fatalf("worker wire = %s", wire["worker"])
	}
}

func TestWorkerReportRebindDecisionAndAtomicity(t *testing.T) {
	for _, scenario := range []struct{ name, kind, from, current, code string }{
		{"create", "create", "old", "old", ""},
		{"clear", "clear", "old", "old", ""},
		{"replay", "clear", "old", "new", ""},
		{"moved", "clear", "old", "other", "subject_conflict"},
		{"wrong kind", "stop", "", "old", "rebind_invalid"},
		{"absent command", "", "", "old", "rebind_invalid"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			room := newRoomFixture(t)
			agent := mustAttachAgent(t, room, scenario.current)
			host, actor := installWorkerHost(t, room)
			command := mustGenerateID(t, "cmd")
			if _, err := room.store.DB().Exec(`UPDATE agent_members SET connector_namespace='test-subject',connector_subject_value=? WHERE member_id=?`, scenario.current, agent.Member.ID); err != nil {
				t.Fatal(err)
			}
			if scenario.kind != "" {
				var ns, from any
				if scenario.from != "" {
					ns, from = "test-subject", scenario.from
				}
				if _, err := room.store.DB().Exec(`INSERT INTO worker_commands(command_id,member_id,kind,args_json,rebind_from_namespace,rebind_from_value,sender_kind,idempotency_key,state,created_at_us,updated_at_us) VALUES(?,?,?,'{}',?,?,'operator','rebind','pending',?,?)`, command, agent.Member.ID, scenario.kind, ns, from, room.clock.Now().UnixMicro(), room.clock.Now().UnixMicro()); err != nil {
					t.Fatal(err)
				}
			}
			report := validWorkerReport()
			report.Rebind = &WorkerRebind{CommandID: command, Subject: WorkerSubject{Namespace: "test-subject", Value: "new"}}
			err := room.repo.PutWorkerReport(room.ctx, actor, host, agent.Member.ID, report)
			var workerErr *WorkerError
			if scenario.code != "" {
				if !errors.As(err, &workerErr) || workerErr.Code != scenario.code {
					t.Fatalf("rebind error = %v, want %s", err, scenario.code)
				}
				if scenario.name == "moved" && (workerErr.Status != 409 || workerErr.Message != "This agent moved to another conversation while the command ran.") {
					t.Fatalf("moved refusal = %d %q", workerErr.Status, workerErr.Message)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			var subject string
			var reports int
			_ = room.store.DB().QueryRow(`SELECT connector_subject_value FROM agent_members WHERE member_id=?`, agent.Member.ID).Scan(&subject)
			_ = room.store.DB().QueryRow(`SELECT count(*) FROM worker_reports WHERE member_id=?`, agent.Member.ID).Scan(&reports)
			if scenario.code == "" && (subject != "new" || reports != 1) || scenario.code != "" && (subject != scenario.current || reports != 0) {
				t.Fatalf("subject=%s reports=%d", subject, reports)
			}
		})
	}
}

func TestWorkerReportRefusalsLeaveNoReportOrEvent(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "worker-refusals")
	host, actor := installWorkerHost(t, room)
	assertCode := func(id string, report WorkerReport, code string) {
		t.Helper()
		err := room.repo.PutWorkerReport(room.ctx, actor, host, id, report)
		var workerErr *WorkerError
		if !errors.As(err, &workerErr) || workerErr.Code != code {
			t.Fatalf("error=%v want %s", err, code)
		}
		if code == "rebind_invalid" && workerErr.Status != 409 {
			t.Fatalf("status=%d want 409", workerErr.Status)
		}
	}
	assertCode(mustGenerateID(t, "mem"), validWorkerReport(), "not_found")
	report := validWorkerReport()
	report.Rebind = &WorkerRebind{CommandID: mustGenerateID(t, "cmd"), Subject: WorkerSubject{Namespace: "undeclared", Value: "new"}}
	assertCode(mustGenerateID(t, "mem"), report, "not_found")
	assertCode(agent.Member.ID, report, "rebind_invalid")
	if _, err := room.store.DB().Exec(`UPDATE members SET status='dismissed',dismissed_at_us=? WHERE member_id=?`, room.clock.Now().UnixMicro(), agent.Member.ID); err != nil {
		t.Fatal(err)
	}
	assertCode(agent.Member.ID, validWorkerReport(), "member_removed")
	// PM-A: membership is checked before every rebind-body refusal.
	report.Rebind.Subject.Namespace = "test-subject"
	assertCode(agent.Member.ID, report, "member_removed")
	var count int
	_ = room.store.DB().QueryRow(`SELECT count(*) FROM worker_reports`).Scan(&count)
	if count != 0 {
		t.Fatalf("refused report stored %d rows", count)
	}
	_ = room.store.DB().QueryRow(`SELECT count(*) FROM durable_events WHERE event_type='worker.state'`).Scan(&count)
	if count != 0 {
		t.Fatalf("refused report emitted %d events", count)
	}
}

func TestWorkerReportRollbackDoesNotPublishLiveMember(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "worker-rollback")
	host, actor := installWorkerHost(t, room)
	if _, err := room.store.DB().Exec(`CREATE TRIGGER reject_worker_event BEFORE INSERT ON durable_events WHEN NEW.event_type='worker.state' BEGIN SELECT RAISE(ABORT,'worker event fault'); END`); err != nil {
		t.Fatal(err)
	}
	if err := room.repo.PutWorkerReport(room.ctx, actor, host, agent.Member.ID, validWorkerReport()); err == nil {
		t.Fatal("injected fault accepted")
	}
	member, err := room.repo.GetMember(room.ctx, agent.Member.ID)
	if err != nil || member.Worker != nil {
		t.Fatalf("failed write projected worker = %#v, %v", member.Worker, err)
	}
}

// This fixture uses the current room admission and subject attach path; it
// deliberately has no predecessor service actor, ownership claim or binding.
func admitTestManaged(t *testing.T, room *roomFixture, subject AgentSubject, name string) (AgentAttachment, Actor) {
	t.Helper()
	host, actor := installWorkerHost(t, room)
	host.Adapters["test-adapter"] = subject.Namespace
	args, _ := json.Marshal(AddExistingWorkerArgs{Host: host.HostID, Template: "worker", Adapter: "test-adapter", Conversation: subject.Value, DisplayName: name, Description: ""})
	if _, err := room.repo.CreateWorker(room.ctx, room.actor, CreateWorkerRequest{Kind: "add_existing", Args: args, IdempotencyKey: "fixture-managed-" + subject.Value}, WorkerAdmission{Host: host, HostName: "Fixture", ConnectedHosts: []HostRef{host}, TemplateAdapter: "test-adapter"}); err != nil {
		t.Fatal(err)
	}
	attached, err := room.repo.ReattachAgentSession(room.ctx, AgentSessionRequest{Subject: subject, DisplayName: name, AdapterID: "test-adapter", AdapterVersion: "1"})
	if err != nil {
		t.Fatal(err)
	}
	return attached, actor
}
func attachManagedForDismissal(t *testing.T, room *roomFixture, value string) (AgentAttachment, Actor) {
	return admitTestManaged(t, room, AgentSubject{Namespace: "codex", Value: value}, "Worker")
}

func TestWorkerReportRebindToOccupiedSubjectNamesTheOtherAgent(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "mover")
	other := mustAttachAgent(t, room, "occupant")
	host, actor := installWorkerHost(t, room)
	if _, err := room.store.DB().Exec(`UPDATE agent_members SET connector_namespace='test-subject',connector_subject_value='old' WHERE member_id=?`, agent.Member.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := room.store.DB().Exec(`UPDATE agent_members SET connector_namespace='test-subject',connector_subject_value='new' WHERE member_id=?`, other.Member.ID); err != nil {
		t.Fatal(err)
	}
	command := mustGenerateID(t, "cmd")
	now := room.clock.Now().UnixMicro()
	if _, err := room.store.DB().Exec(`INSERT INTO worker_commands(command_id,member_id,kind,args_json,rebind_from_namespace,rebind_from_value,sender_kind,idempotency_key,state,created_at_us,updated_at_us) VALUES(?,?,'clear','{}','test-subject','old','operator','occupied','pending',?,?)`, command, agent.Member.ID, now, now); err != nil {
		t.Fatal(err)
	}
	report := validWorkerReport()
	report.Rebind = &WorkerRebind{CommandID: command, Subject: WorkerSubject{Namespace: "test-subject", Value: "new"}}
	err := room.repo.PutWorkerReport(room.ctx, actor, host, agent.Member.ID, report)
	var workerErr *WorkerError
	if !errors.As(err, &workerErr) || workerErr.Status != 409 || workerErr.Code != "subject_conflict" || workerErr.Message != "Another agent is already on this conversation." {
		t.Fatalf("occupied refusal = %v", err)
	}
}
