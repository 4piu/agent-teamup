package chat

import (
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"testing"
	"time"
)

func workerCommandRequest(kind, key string) WorkerCommandRequest {
	return WorkerCommandRequest{Kind: kind, Args: json.RawMessage(`{}`), IdempotencyKey: key}
}

func requireWorkerError(t *testing.T, err error, code string) {
	t.Helper()
	var value *WorkerError
	if !errors.As(err, &value) || value.Code != code {
		t.Fatalf("error = %v; want worker error %s", err, code)
	}
}

func createTestWorker(t *testing.T, room *roomFixture, host HostRef, key string) CreateWorkerResponse {
	t.Helper()
	args, _ := json.Marshal(CreateWorkerArgs{Host: host.HostID, Template: "worker", Folder: "/fixture", Model: "model", DisplayName: key, Description: ""})
	result, err := room.repo.CreateWorker(room.ctx, room.actor, CreateWorkerRequest{Kind: "create", Args: args, IdempotencyKey: key}, WorkerAdmission{Host: host, HostName: "Fixture", ConnectedHosts: []HostRef{host}, TemplateAdapter: "test-adapter"})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestWorkerCommandCreateIsAtomicManagedAndReplayIsSenderScoped(t *testing.T) {
	room := newRoomFixture(t)
	host, actor := installWorkerHost(t, room)
	created := createTestWorker(t, room, host, "create-atomic")
	member, err := room.repo.GetMember(room.ctx, created.MemberID)
	if err != nil || member.ControlMode != "managed" || member.Worker != nil || member.ConnectorSubjectValue != "pending:"+created.Command.CommandID {
		t.Fatalf("created member = %+v, %v", member, err)
	}
	var admitted string
	if err := room.store.DB().QueryRow(`SELECT admitted_session_id FROM worker_commands WHERE command_id=?`, created.Command.CommandID).Scan(&admitted); err != nil || admitted != actor.SessionID {
		t.Fatalf("admission = %q, %v", admitted, err)
	}
	// Replay must survive an offline host and input/name changes without another member.
	if _, err := room.store.DB().Exec(`UPDATE plugin_service_sessions SET status='revoked',closed_at_us=?,close_code='test' WHERE session_id=?`, room.clock.Now().UnixMicro(), actor.SessionID); err != nil {
		t.Fatal(err)
	}
	replayed, err := room.repo.CreateWorker(room.ctx, room.actor, CreateWorkerRequest{Kind: "create", Args: json.RawMessage(`{}`), IdempotencyKey: "create-atomic"}, WorkerAdmission{})
	if err != nil || replayed.MemberID != created.MemberID || replayed.Command.CommandID != created.Command.CommandID {
		t.Fatalf("replay = %+v, %v", replayed, err)
	}
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM worker_commands`, 1)
}

func TestWorkerCommandRefusalOrderAndRoomPause(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "command-byoc")
	request := workerCommandRequest("start", "byoc-start")
	_, err := room.repo.CreateWorkerCommand(room.ctx, Actor{}, agent.Member.ID, request)
	requireWorkerError(t, err, "forbidden")
	_, err = room.repo.CreateWorkerCommand(room.ctx, room.actor, agent.Member.ID, request)
	requireWorkerError(t, err, "byoc_worker")
	for _, kind := range []string{"pause", "resume"} {
		command, err := room.repo.CreateWorkerCommand(room.ctx, room.actor, agent.Member.ID, workerCommandRequest(kind, kind))
		if err != nil || command.State != "done" || command.ResultText == nil || *command.ResultText != "" {
			t.Fatalf("%s = %+v, %v", kind, command, err)
		}
		member, err := room.repo.GetMember(room.ctx, agent.Member.ID)
		if err != nil || member.MailPaused != (kind == "pause") {
			t.Fatalf("%s member = %+v, %v", kind, member, err)
		}
	}
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM worker_commands WHERE target_host_id IS NOT NULL`, 0)
}

func TestWorkerCommandDispatchSessionGuardsAndCommittedResults(t *testing.T) {
	room := newRoomFixture(t)
	host, actor := installWorkerHost(t, room)
	created := createTestWorker(t, room, host, "dispatch")
	items, err := room.repo.ListPendingHostCommands(room.ctx, actor, host)
	if err != nil || len(items) != 1 || items[0].CommandID != created.Command.CommandID {
		t.Fatalf("pending = %+v, %v", items, err)
	}
	if err := room.repo.ExpireHostCommands(room.ctx, host.HostID, actor.SessionID); err != nil {
		t.Fatal(err)
	}
	history, err := room.repo.ListWorkerCommands(room.ctx, room.actor, created.MemberID, 50, "")
	if err != nil || len(history.Items) != 1 || history.Items[0].State != "unknown" || *history.Items[0].ResultText != "The host went offline during this command." {
		t.Fatalf("history = %+v, %v", history, err)
	}
	result := WorkerCommandResult{Outcome: "done", Text: ""}
	if err := room.repo.ApplyWorkerResult(room.ctx, actor, host, created.Command.CommandID, result); err != nil {
		t.Fatal(err)
	}
	var events int
	_ = room.store.DB().QueryRow(`SELECT count(*) FROM durable_events WHERE event_type='worker.command'`).Scan(&events)
	if err := room.repo.ApplyWorkerResult(room.ctx, actor, host, created.Command.CommandID, result); err != nil {
		t.Fatal(err)
	}
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM durable_events WHERE event_type='worker.command'`, events)
	requireWorkerError(t, room.repo.ApplyWorkerResult(room.ctx, actor, host, created.Command.CommandID, WorkerCommandResult{Outcome: "failed", Text: "different"}), "result_conflict")
	other, otherActor := installWorkerHost(t, room)
	requireWorkerError(t, room.repo.ApplyWorkerResult(room.ctx, otherActor, other, created.Command.CommandID, result), "not_this_host")
}

func TestWorkerCommandUnfetchedCreatesDismissTogetherAndHooksRunAfterUnlock(t *testing.T) {
	room := newRoomFixture(t)
	host, actor := installWorkerHost(t, room)
	a := createTestWorker(t, room, host, "unfetched-a")
	b := createTestWorker(t, room, host, "unfetched-b")
	called := make(map[string]int)
	room.repo.onMemberDismissed = func(id string) { // synchronous re-entry proves chat lock is released.
		member, err := room.repo.GetMember(room.ctx, id)
		if err != nil || member.Membership != MemberDismissed {
			t.Errorf("callback member = %+v, %v", member, err)
		}
		called[id]++
	}
	if err := room.repo.ExpireHostCommands(room.ctx, host.HostID, actor.SessionID); err != nil {
		t.Fatal(err)
	}
	for _, memberID := range []string{a.MemberID, b.MemberID} {
		if called[memberID] != 1 {
			t.Fatalf("dismiss callbacks = %v", called)
		}
		assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM member_dismissals WHERE member_id=? AND kind='system' AND command_id IS NOT NULL AND actor_scope='system' AND revision_confirmed IS NULL AND delete_native_session=0`, 1, memberID)
		history, err := room.repo.ListWorkerCommands(room.ctx, room.actor, memberID, 50, "")
		if err != nil || history.Items[0].State != "failed" || *history.Items[0].ResultText != "The host went offline before the worker was created." {
			t.Fatalf("unfetched result = %+v, %v", history, err)
		}
	}
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM durable_events WHERE event_type='host.updated'`, 1)
}

func TestWorkerCommandRelistAndNewAdmissionSurviveDelayedOldEnd(t *testing.T) {
	room := newRoomFixture(t)
	host, oldActor := installWorkerHost(t, room)
	first := createTestWorker(t, room, host, "old-admission")
	if _, err := room.repo.ListPendingHostCommands(room.ctx, oldActor, host); err != nil {
		t.Fatal(err)
	}
	newActor := oldActor
	newActor.SessionID = mustGenerateID(t, "ses")
	now := room.clock.Now()
	if _, err := room.store.DB().Exec(`INSERT INTO plugin_service_sessions(session_id,service_id,enablement_revision,server_instance_id,status,issued_at_us,last_renewed_at_us,expires_at_us) VALUES(?,?,1,?,'active',?,?,?)`, newActor.SessionID, host.HostID, room.sessions.ServerInstanceID(), now.UnixMicro(), now.UnixMicro(), now.Add(time.Hour).UnixMicro()); err != nil {
		t.Fatal(err)
	}
	if _, err := room.store.DB().Exec(`UPDATE plugin_service_current_sessions SET session_id=? WHERE service_id=?`, newActor.SessionID, host.HostID); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.ListPendingHostCommands(room.ctx, newActor, host); err != nil {
		t.Fatal(err)
	}
	second := createTestWorker(t, room, host, "new-admission")
	if err := room.repo.ExpireHostCommands(room.ctx, host.HostID, oldActor.SessionID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{first.Command.CommandID, second.Command.CommandID} {
		assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM worker_commands WHERE command_id=? AND state='pending'`, 1, id)
	}
	requireWorkerError(t, func() error { _, err := room.repo.ListPendingHostCommands(room.ctx, oldActor, host); return err }(), "not_a_host")
}

func TestWorkerCommandRemoveCutsOffImmediatelyAndCanFinishAfterFailure(t *testing.T) {
	room := newRoomFixture(t)
	host, actor := installWorkerHost(t, room)
	created := createTestWorker(t, room, host, "remove-worker")
	if err := room.repo.PutWorkerReport(room.ctx, actor, host, created.MemberID, validWorkerReport()); err != nil {
		t.Fatal(err)
	}
	command, err := room.repo.CreateWorkerCommand(room.ctx, room.actor, created.MemberID, WorkerCommandRequest{Kind: "remove", Args: json.RawMessage(`{"conversation":"keep"}`), IdempotencyKey: "remove"})
	if err != nil || command.State != "pending" {
		t.Fatalf("remove = %+v, %v", command, err)
	}
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM member_dismissals WHERE member_id=? AND command_id=? AND kind='remove' AND actor_scope=?`, 1, created.MemberID, command.CommandID, actorScope(room.actor))
	if err := room.repo.ExpireHostCommands(room.ctx, host.HostID, actor.SessionID); err != nil {
		t.Fatal(err)
	}
	for _, outcome := range []string{"failed", "done"} {
		if err := room.repo.ApplyWorkerResult(room.ctx, actor, host, command.CommandID, WorkerCommandResult{Outcome: outcome, Text: outcome, Result: json.RawMessage(`{"type":"remove","conversation":"kept"}`)}); err != nil {
			t.Fatal(err)
		}
	}
	requireWorkerError(t, func() error {
		_, err := room.repo.CreateWorkerCommand(room.ctx, room.actor, created.MemberID, workerCommandRequest("start", "after-remove"))
		return err
	}(), "member_removed")
	replayed, err := room.repo.CreateWorkerCommand(room.ctx, room.actor, created.MemberID, WorkerCommandRequest{Kind: "remove", Args: json.RawMessage(`{"conversation":"keep"}`), IdempotencyKey: "remove"})
	if err != nil || replayed.State != "done" {
		t.Fatalf("removed replay = %+v, %v", replayed, err)
	}
}

func TestWorkerCommandFailureRollbackDoesNotDismissOrPublish(t *testing.T) {
	room := newRoomFixture(t)
	host, actor := installWorkerHost(t, room)
	created := createTestWorker(t, room, host, "rollback")
	if _, err := room.store.DB().Exec(`CREATE TRIGGER fail_worker_result BEFORE INSERT ON member_dismissals BEGIN SELECT RAISE(ABORT,'system cutoff fault'); END`); err != nil {
		t.Fatal(err)
	}
	called := false
	room.repo.onMemberDismissed = func(string) { called = true }
	if err := room.repo.ApplyWorkerResult(room.ctx, actor, host, created.Command.CommandID, WorkerCommandResult{Outcome: "failed", Text: "could not create"}); err == nil {
		t.Fatal("faulted result committed")
	}
	if called {
		t.Fatal("rollback called dismissal hook")
	}
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM worker_commands WHERE command_id=? AND state='pending'`, 1, created.Command.CommandID)
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM members WHERE member_id=? AND status='active'`, 1, created.MemberID)
}

func TestWorkerCommandCreateRechecksConnectedHostsAtAdmission(t *testing.T) {
	room := newRoomFixture(t)
	host, actor := installWorkerHost(t, room)
	args, _ := json.Marshal(CreateWorkerArgs{Host: host.HostID, Template: "worker", Folder: "/fixture", Model: "model", DisplayName: "stale-directory"})
	request := CreateWorkerRequest{Kind: "create", Args: args, IdempotencyKey: "stale-directory"}
	admission := WorkerAdmission{Host: host, HostName: "Fixture", ConnectedHosts: []HostRef{host}, TemplateAdapter: "test-adapter"}
	if _, err := room.store.DB().Exec(`UPDATE plugin_service_sessions SET status='revoked',closed_at_us=?,close_code='test' WHERE session_id=?`, room.clock.Now().UnixMicro(), actor.SessionID); err != nil {
		t.Fatal(err)
	}
	_, err := room.repo.CreateWorker(room.ctx, room.actor, request, admission)
	requireWorkerError(t, err, "no_host")
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM worker_commands`, 0)
}

func TestWorkerCommandDuplicateConversationRefusesWithoutCreatingRows(t *testing.T) {
	room := newRoomFixture(t)
	host, _ := installWorkerHost(t, room)
	host.Adapters = map[string]string{"claude-stream-json": "test-subject"}
	admission := WorkerAdmission{Host: host, HostName: "Fixture", ConnectedHosts: []HostRef{host}, TemplateAdapter: "claude-stream-json"}
	args := AddExistingWorkerArgs{Host: host.HostID, Template: "worker", Adapter: "claude-stream-json", Conversation: "existing", DisplayName: "First"}
	body, _ := json.Marshal(args)
	if _, err := room.repo.CreateWorker(room.ctx, room.actor, CreateWorkerRequest{Kind: "add_existing", Args: body, IdempotencyKey: "first"}, admission); err != nil {
		t.Fatal(err)
	}
	args.DisplayName = "Second"
	body, _ = json.Marshal(args)
	_, err := room.repo.CreateWorker(room.ctx, room.actor, CreateWorkerRequest{Kind: "add_existing", Args: body, IdempotencyKey: "second"}, admission)
	var refusal *WorkerError
	if !errors.As(err, &refusal) || refusal.Status != 409 || refusal.Code != "conversation_in_room" || refusal.Message != "This conversation is already in the room as First." {
		t.Fatalf("duplicate refusal = %v", err)
	}
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM worker_commands`, 1)
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM members WHERE display_name='Second'`, 0)
}

func TestWorkerCommandBeforeFirstReportUsesCreationHost(t *testing.T) {
	room := newRoomFixture(t)
	host, actor := installWorkerHost(t, room)
	created := createTestWorker(t, room, host, "before-report")
	command, err := room.repo.CreateWorkerCommand(room.ctx, room.actor, created.MemberID, WorkerCommandRequest{Kind: "remove", Args: json.RawMessage(`{"conversation":"keep"}`), IdempotencyKey: "early-remove"})
	if err != nil {
		t.Fatal(err)
	}
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM worker_commands WHERE command_id=? AND target_host_id=? AND admitted_session_id=?`, 1, command.CommandID, host.HostID, actor.SessionID)
}

func TestWorkerCommandTemplateAdapterAdmissionRefusals(t *testing.T) {
	for _, mismatch := range []bool{false, true} {
		t.Run(map[bool]string{false: "unavailable", true: "mismatch"}[mismatch], func(t *testing.T) {
			room := newRoomFixture(t)
			host, _ := installWorkerHost(t, room)
			admission := WorkerAdmission{Host: host, HostName: "Fixture", ConnectedHosts: []HostRef{host}, TemplateAdapter: "claude-stream-json"}
			args := AddExistingWorkerArgs{Host: host.HostID, Template: "worker", Adapter: "claude-stream-json", Conversation: "existing", DisplayName: "Worker"}
			code, message, status := "adapter_unavailable", "The host Fixture can't run Claude Code workers.", 409
			if mismatch {
				host.Adapters["claude-stream-json"] = "claude-session"
				args.Adapter = "codex-app-server"
				code, message, status = "input_invalid", "The template worker is for Claude Code, not Codex.", 422
			}
			body, _ := json.Marshal(args)
			_, err := room.repo.CreateWorker(room.ctx, room.actor, CreateWorkerRequest{Kind: "add_existing", Args: body, IdempotencyKey: "adapter"}, admission)
			var refusal *WorkerError
			if !errors.As(err, &refusal) || refusal.Status != status || refusal.Code != code || refusal.Message != message {
				t.Fatalf("adapter refusal = %v", err)
			}
			assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM worker_commands`, 0)
		})
	}
}

func TestWorkerCreateFinalFailuresDismissAtomically(t *testing.T) {
	for _, kind := range []string{"create", "add_existing"} {
		for _, outcome := range []string{"failed", "refused"} {
			t.Run(kind+"/"+outcome, func(t *testing.T) {
				room := newRoomFixture(t)
				host, actor := installWorkerHost(t, room)
				created := createTestWorker(t, room, host, "final-failure")
				// This unit exercises result finality, independently of admission parsing.
				if _, err := room.store.DB().Exec(`UPDATE worker_commands SET kind=?,rebind_from_namespace=NULL,rebind_from_value=NULL WHERE command_id=?`, kind, created.Command.CommandID); err != nil {
					t.Fatal(err)
				}
				result := WorkerCommandResult{Outcome: outcome, Text: "cannot create"}
				if _, err := room.store.DB().Exec(`CREATE TRIGGER reject_create_cutoff BEFORE INSERT ON member_dismissals BEGIN SELECT RAISE(ABORT,'cutoff fault'); END`); err != nil {
					t.Fatal(err)
				}
				if err := room.repo.ApplyWorkerResult(room.ctx, actor, host, created.Command.CommandID, result); err == nil {
					t.Fatal("result committed without its dismissal")
				}
				assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM worker_commands WHERE command_id=? AND state='pending'`, 1, created.Command.CommandID)
				if _, err := room.store.DB().Exec(`DROP TRIGGER reject_create_cutoff`); err != nil {
					t.Fatal(err)
				}
				if err := room.repo.ApplyWorkerResult(room.ctx, actor, host, created.Command.CommandID, result); err != nil {
					t.Fatal(err)
				}
				member, err := room.repo.GetMember(room.ctx, created.MemberID)
				if err != nil || member.Membership != MemberDismissed {
					t.Fatalf("member=%+v err=%v", member, err)
				}
				assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM member_dismissals WHERE member_id=? AND command_id=? AND kind='system'`, 1, created.MemberID, created.Command.CommandID)
			})
		}
	}
}

func TestOpenWorkerCommandsPagingAndRemovalVisibility(t *testing.T) {
	room := newRoomFixture(t)
	host, hostActor := installWorkerHost(t, room)
	a := createTestWorker(t, room, host, "open-a")
	b := createTestWorker(t, room, host, "open-b")
	c := createTestWorker(t, room, host, "open-c")
	// Equal timestamps force the command-ID tie break, independent of insertion.
	want := []string{a.Command.CommandID, b.Command.CommandID, c.Command.CommandID}
	sort.Sort(sort.Reverse(sort.StringSlice(want)))
	page, err := room.repo.ListOpenWorkerCommands(room.ctx, room.actor, 1, "")
	if err != nil || len(page.Items) != 1 || !page.HasMore || page.Items[0].Command.CommandID != want[0] {
		t.Fatalf("first = %+v, %v; want %s", page, err, want[0])
	}
	cursor := page.Items[0].Command.CommandID
	// The cursor leaves the open set, but still positions the following page.
	if err := room.repo.ApplyWorkerResult(room.ctx, hostActor, host, cursor, WorkerCommandResult{Outcome: "done", Text: ""}); err != nil {
		t.Fatal(err)
	}
	next, err := room.repo.ListOpenWorkerCommands(room.ctx, room.actor, 1, cursor)
	if err != nil || len(next.Items) != 1 || !next.HasMore || next.Items[0].Command.CommandID != want[1] {
		t.Fatalf("closed cursor = %+v, %v", next, err)
	}
	last, err := room.repo.ListOpenWorkerCommands(room.ctx, room.actor, 1, next.Items[0].Command.CommandID)
	if err != nil || len(last.Items) != 1 || last.HasMore || last.Items[0].Command.CommandID != want[2] {
		t.Fatalf("last = %+v, %v", last, err)
	}
	// Projection joins the current name. Removing a member keeps that row/name.
	if _, err := room.store.DB().Exec(`UPDATE members SET display_name='Renamed' WHERE member_id=?`, a.MemberID); err != nil {
		t.Fatal(err)
	}
	remove, err := room.repo.CreateWorkerCommand(room.ctx, room.actor, a.MemberID, WorkerCommandRequest{Kind: "remove", Args: json.RawMessage(`{"conversation":"keep"}`), IdempotencyKey: "open-remove"})
	if err != nil {
		t.Fatal(err)
	}
	if err := room.repo.ApplyWorkerResult(room.ctx, hostActor, host, remove.CommandID, WorkerCommandResult{Outcome: "failed", Text: "cleanup failed"}); err != nil {
		t.Fatal(err)
	}
	// A failed non-remove command must not appear beside the failed remove.
	if b.Command.CommandID != cursor {
		if err := room.repo.ApplyWorkerResult(room.ctx, hostActor, host, b.Command.CommandID, WorkerCommandResult{Outcome: "failed", Text: "create failed"}); err != nil {
			t.Fatal(err)
		}
	}
	page, err = room.repo.ListOpenWorkerCommands(room.ctx, room.actor, 100, "")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range page.Items {
		if item.Command.CommandID == remove.CommandID {
			found = true
			if item.MemberName != "Renamed" || item.Command.State != "failed" {
				t.Fatalf("remove = %+v", item)
			}
		}
		if item.Command.CommandID == b.Command.CommandID {
			t.Fatal("closed create appears in open set")
		}
	}
	if !found {
		t.Fatal("dismissed member's failed removal missing")
	}
	if err := room.repo.ApplyWorkerResult(room.ctx, hostActor, host, remove.CommandID, WorkerCommandResult{Outcome: "done", Text: "", Result: json.RawMessage(`{"type":"remove","conversation":"kept"}`)}); err != nil {
		t.Fatal(err)
	}
	page, err = room.repo.ListOpenWorkerCommands(room.ctx, room.actor, 100, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range page.Items {
		if item.Command.CommandID == remove.CommandID {
			t.Fatal("completed removal still open")
		}
	}
	for _, before := range []string{"bad", mustGenerateID(t, "cmd")} {
		_, err := room.repo.ListOpenWorkerCommands(room.ctx, room.actor, 50, before)
		requireWorkerError(t, err, "invalid_request")
	}
	_, err = room.repo.ListWorkerCommands(room.ctx, room.actor, a.MemberID, 50, b.Command.CommandID)
	requireWorkerError(t, err, "invalid_request")
	var indexSQL string
	if err := room.store.DB().QueryRow(`SELECT sql FROM sqlite_schema WHERE name='worker_commands_open'`).Scan(&indexSQL); err != nil || !strings.Contains(indexSQL, "state = 'pending'") {
		t.Fatalf("index=%s, %v", indexSQL, err)
	}
	agent := mustAttachAgent(t, room, "open-reader")
	actor := ActorFromSession(agent.Issued.Session)
	empty, err := room.repo.ListOpenWorkerCommands(room.ctx, actor, 0, "bad")
	if err != nil || len(empty.Items) != 0 || empty.HasMore {
		t.Fatalf("reader=%+v,%v", empty, err)
	}
	if _, err := room.store.DB().Exec(`UPDATE agent_members SET profile='coordinator' WHERE member_id=?`, agent.Member.ID); err != nil {
		t.Fatal(err)
	}
	allowed, err := room.repo.ListOpenWorkerCommands(room.ctx, actor, 50, "")
	if err != nil || len(allowed.Items) != len(page.Items) {
		t.Fatalf("coordinator=%+v,%v", allowed, err)
	}
}

func TestUnavailableAdapterRefusesCreateAndAdoptAtLatestReport(t *testing.T) {
	for _, kind := range []string{"create", "add_existing"} {
		t.Run(kind, func(t *testing.T) {
			room := newRoomFixture(t)
			host, actor := installWorkerHost(t, room)
			host.Adapters = map[string]string{"codex-app-server": "codex"}
			admission := WorkerAdmission{Host: host, HostName: "Fixture", ConnectedHosts: []HostRef{host}, TemplateAdapter: "codex-app-server"}
			report := CapabilityReport{DefaultFolder: "/fixture", Adapters: []AdapterCapabilities{{Adapter: "codex-app-server", Available: false, UnavailableReason: "Codex isn't signed in. Sign in to Codex, then try again."}}}
			if err := room.repo.PutHostReport(room.ctx, actor, host, report); err != nil {
				t.Fatal(err)
			}
			args := json.RawMessage(`{"host":"` + host.HostID + `","template":"worker","adapter":"codex-app-server","conversation":"existing","folder":"/fixture","model":"model","display_name":"New worker"}`)
			req := CreateWorkerRequest{Kind: kind, Args: args, IdempotencyKey: kind}
			_, err := room.repo.CreateWorker(room.ctx, room.actor, req, admission)
			var refusal *WorkerError
			if !errors.As(err, &refusal) || refusal.Status != 409 || refusal.Code != "adapter_unavailable" || refusal.Message != "Codex isn't available on Fixture: Codex isn't signed in. Sign in to Codex, then try again." {
				t.Fatal(err)
			}
			assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM worker_commands`, 0)
			report.Adapters[0].Available = true
			report.Adapters[0].UnavailableReason = ""
			if err := room.repo.PutHostReport(room.ctx, actor, host, report); err != nil {
				t.Fatal(err)
			}
			if _, err = room.repo.CreateWorker(room.ctx, room.actor, req, admission); err != nil {
				t.Fatal(err)
			}
		})
	}
}
