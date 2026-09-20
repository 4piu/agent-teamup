package chat

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/storage"
)

type pendingDeliveryFixture struct {
	agent    AgentAttachment
	delivery InitialDelivery
	message  Message
}

func newPendingDeliveryFixture(t *testing.T, room *roomFixture, subject string, resultSchema json.RawMessage) pendingDeliveryFixture {
	t.Helper()
	agent := mustAttachAgent(t, room, subject)
	status := validAgentStatus(room.clock.Now())
	status.Methods = []AgentMethod{{
		MethodID: "fixture/queue", ContractVersion: 1, DisplayLabel: "Fixture queue",
		ArgumentsSchema: json.RawMessage(`{"type":"object","required":["value"],"properties":{"value":{"type":"integer"}},"additionalProperties":false}`),
		ResultSchema:    resultSchema, MaximumArgumentsBytes: maxMethodArguments,
		SuccessBoundary: "The fixture durably records the queue entry.",
	}}
	if _, err := room.repo.PublishAgentStatus(room.ctx, agent.Issued.Handle, status); err != nil {
		t.Fatal(err)
	}
	request := basicMessageRequest(room, "execution-"+subject, []string{agent.Member.ID})
	request.Method = DeliveryMethod{
		ID: "fixture/queue", ContractVersion: 1,
		Arguments: json.RawMessage(`{"value":1}`),
	}
	accepted, err := room.repo.SendMessage(room.ctx, room.actor, request)
	if err != nil {
		t.Fatal(err)
	}
	if len(accepted.Deliveries) != 1 {
		t.Fatalf("initial deliveries = %#v", accepted.Deliveries)
	}
	return pendingDeliveryFixture{agent: agent, delivery: accepted.Deliveries[0], message: accepted.Message}
}

func TestStartAndFinishDeliveryCommitStateEventsAndReplay(t *testing.T) {
	room := newRoomFixture(t)
	fixture := newPendingDeliveryFixture(t, room, "start-finish",
		json.RawMessage(`{"type":"object","required":["ledger_sequence"],"properties":{"ledger_sequence":{"type":"integer","minimum":1}},"additionalProperties":false}`))
	beforeStartEvents := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events")
	started, err := room.repo.StartDelivery(room.ctx, fixture.agent.Issued.Handle,
		fixture.delivery.ID, StartDeliveryRequest{ExpectedRevision: 1})
	if err != nil {
		t.Fatal(err)
	}
	if started.Disposition != StartDeliveryExecute || started.Delivery.State != DeliveryExecuting ||
		started.Delivery.Revision != 2 || started.Delivery.StartedAt.IsZero() ||
		started.Message == nil || started.Message.ID != fixture.message.ID {
		t.Fatalf("start result = %#v", started)
	}
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM durable_events
WHERE event_type = 'delivery.executing' AND affected_entity_id = ? AND affected_revision = 2`,
		1, fixture.delivery.ID)
	if got := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events"); got != beforeStartEvents+1 {
		t.Fatalf("start event count = %d, want %d", got, beforeStartEvents+1)
	}

	finish := FinishDeliveryRequest{
		ExpectedRevision: 2, Outcome: DeliverySucceeded,
		Code: "queued", Summary: "The fixture durably queued the message.",
		Result: json.RawMessage(`{"ledger_sequence":7}`),
	}
	staleFinish := finish
	staleFinish.ExpectedRevision = 1
	if _, err := room.repo.FinishDelivery(room.ctx, fixture.agent.Issued.Handle,
		fixture.delivery.ID, staleFinish); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("stale executing finish = %v", err)
	}
	finished, err := room.repo.FinishDelivery(room.ctx, fixture.agent.Issued.Handle,
		fixture.delivery.ID, finish)
	if err != nil {
		t.Fatal(err)
	}
	if finished.Replayed || finished.Delivery.State != DeliverySucceeded ||
		finished.Delivery.Revision != 3 || finished.Delivery.TerminalCode != finish.Code ||
		string(finished.Delivery.Result) != `{"ledger_sequence":7}` {
		t.Fatalf("finish result = %#v", finished)
	}
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM durable_events
WHERE event_type = 'delivery.succeeded' AND affected_entity_id = ? AND affected_revision = 3`,
		1, fixture.delivery.ID)
	beforeReplayEvents := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events")
	canonicalReplay := finish
	canonicalReplay.Result = json.RawMessage(`{"ledger_sequence":7.0}`)
	replay, err := room.repo.FinishDelivery(room.ctx, fixture.agent.Issued.Handle,
		fixture.delivery.ID, canonicalReplay)
	if err != nil || !replay.Replayed || replay.Delivery.Revision != 3 {
		t.Fatalf("finish replay = %#v, %v", replay, err)
	}
	if got := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events"); got != beforeReplayEvents {
		t.Fatal("equivalent finish replay appended an event")
	}
	conflict := finish
	conflict.Summary = "different terminal assertion"
	if _, err := room.repo.FinishDelivery(room.ctx, fixture.agent.Issued.Handle,
		fixture.delivery.ID, conflict); !errors.Is(err, ErrDeliveryAlreadyStarted) {
		t.Fatalf("conflicting terminal repeat = %v", err)
	}
}

func TestStartDeliveryRevisionAuthorizationAndStatePriority(t *testing.T) {
	room := newRoomFixture(t)
	fixture := newPendingDeliveryFixture(t, room, "start-priority", nil)
	if _, err := room.repo.StartDelivery(room.ctx, room.operator.Handle,
		fixture.delivery.ID, StartDeliveryRequest{ExpectedRevision: 1}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("operator start = %v", err)
	}
	if _, err := room.repo.StartDelivery(room.ctx, fixture.agent.Issued.Handle,
		fixture.delivery.ID, StartDeliveryRequest{ExpectedRevision: 2}); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("pending stale revision = %v", err)
	}
	started, err := room.repo.StartDelivery(room.ctx, fixture.agent.Issued.Handle,
		fixture.delivery.ID, StartDeliveryRequest{ExpectedRevision: 1})
	if err != nil || started.Delivery.State != DeliveryExecuting {
		t.Fatalf("start = %#v, %v", started, err)
	}
	if _, err := room.repo.StartDelivery(room.ctx, fixture.agent.Issued.Handle,
		fixture.delivery.ID, StartDeliveryRequest{ExpectedRevision: 1}); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("started stale revision priority = %v", err)
	}
	if _, err := room.repo.StartDelivery(room.ctx, fixture.agent.Issued.Handle,
		fixture.delivery.ID, StartDeliveryRequest{ExpectedRevision: 2}); !errors.Is(err, ErrDeliveryAlreadyStarted) {
		t.Fatalf("correctly revised executing start = %v", err)
	}

	other := mustAttachAgent(t, room, "wrong-recipient")
	if _, err := room.repo.StartDelivery(room.ctx, other.Issued.Handle,
		fixture.delivery.ID, StartDeliveryRequest{ExpectedRevision: 2}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("wrong recipient start = %v", err)
	}
}

func TestStartDeliveryRejectsFencedSessionAndLeavesPending(t *testing.T) {
	room := newRoomFixture(t)
	fixture := newPendingDeliveryFixture(t, room, "fenced-start", nil)
	if _, err := room.store.DB().Exec(`UPDATE agent_members SET current_session_id = NULL
WHERE member_id = ?`, fixture.agent.Member.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.StartDelivery(room.ctx, fixture.agent.Issued.Handle,
		fixture.delivery.ID, StartDeliveryRequest{ExpectedRevision: 1}); !errors.Is(err, ErrSessionFence) {
		t.Fatalf("fenced start = %v", err)
	}
	delivery, err := room.repo.GetDelivery(room.ctx, fixture.delivery.ID)
	if err != nil || delivery.State != DeliveryPending || delivery.Revision != 1 {
		t.Fatalf("fenced start changed delivery = %#v, %v", delivery, err)
	}
}

func TestExecutingDeliveryLimitsLeavePendingUnchanged(t *testing.T) {
	t.Run("recipient", func(t *testing.T) {
		room := newRoomFixtureWithConfig(t, Config{Limits: Limits{
			MaxExecutingDeliveriesPerRecipient: 1,
			MaxExecutingDeliveriesPerProject:   10,
		}})
		first := newPendingDeliveryFixture(t, room, "execution-recipient-limit", nil)
		second := sendPendingToAttachedAgent(t, room, first.agent, "execution-recipient-limit-second")
		if _, err := room.repo.StartDelivery(room.ctx, first.agent.Issued.Handle,
			first.delivery.ID, StartDeliveryRequest{ExpectedRevision: 1}); err != nil {
			t.Fatal(err)
		}
		beforeEvents := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events")
		if _, err := room.repo.StartDelivery(room.ctx, first.agent.Issued.Handle,
			second.ID, StartDeliveryRequest{ExpectedRevision: 1}); !errors.Is(err, ErrResourceLimit) {
			t.Fatalf("recipient execution limit = %v", err)
		}
		assertPendingDeliveryUnchanged(t, room, second.ID, beforeEvents)
	})

	t.Run("project", func(t *testing.T) {
		room := newRoomFixtureWithConfig(t, Config{Limits: Limits{
			MaxExecutingDeliveriesPerRecipient: 2,
			MaxExecutingDeliveriesPerProject:   1,
		}})
		first := newPendingDeliveryFixture(t, room, "execution-project-first", nil)
		second := newPendingDeliveryFixture(t, room, "execution-project-second", nil)
		if _, err := room.repo.StartDelivery(room.ctx, first.agent.Issued.Handle,
			first.delivery.ID, StartDeliveryRequest{ExpectedRevision: 1}); err != nil {
			t.Fatal(err)
		}
		beforeEvents := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events")
		if _, err := room.repo.StartDelivery(room.ctx, second.agent.Issued.Handle,
			second.delivery.ID, StartDeliveryRequest{ExpectedRevision: 1}); !errors.Is(err, ErrResourceLimit) {
			t.Fatalf("project execution limit = %v", err)
		}
		assertPendingDeliveryUnchanged(t, room, second.delivery.ID, beforeEvents)
	})
}

func TestCompetingStartAndFinishHaveSingleTransitions(t *testing.T) {
	room := newRoomFixture(t)
	fixture := newPendingDeliveryFixture(t, room, "competing-execution", json.RawMessage(`{}`))
	type startResult struct {
		result StartDeliveryResult
		err    error
	}
	starts := make(chan startResult, 2)
	var wait sync.WaitGroup
	for index := 0; index < 2; index++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			result, err := room.repo.StartDelivery(room.ctx, fixture.agent.Issued.Handle,
				fixture.delivery.ID, StartDeliveryRequest{ExpectedRevision: 1})
			starts <- startResult{result: result, err: err}
		}()
	}
	wait.Wait()
	close(starts)
	executes, stale := 0, 0
	for outcome := range starts {
		switch {
		case outcome.err == nil && outcome.result.Disposition == StartDeliveryExecute:
			executes++
		case errors.Is(outcome.err, ErrStaleRevision):
			stale++
		default:
			t.Fatalf("competing start = %#v, %v", outcome.result, outcome.err)
		}
	}
	if executes != 1 || stale != 1 {
		t.Fatalf("competing starts execute=%d stale=%d", executes, stale)
	}

	finish := FinishDeliveryRequest{
		ExpectedRevision: 2, Outcome: DeliverySucceeded, Code: "done",
		Summary: "Reached the success boundary.", Result: json.RawMessage(`{}`),
	}
	type finishResult struct {
		result FinishDeliveryResult
		err    error
	}
	finishes := make(chan finishResult, 2)
	wait = sync.WaitGroup{}
	for index := 0; index < 2; index++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			result, err := room.repo.FinishDelivery(room.ctx, fixture.agent.Issued.Handle,
				fixture.delivery.ID, finish)
			finishes <- finishResult{result: result, err: err}
		}()
	}
	wait.Wait()
	close(finishes)
	commits, replays := 0, 0
	for outcome := range finishes {
		if outcome.err != nil {
			t.Fatalf("competing finish: %v", outcome.err)
		}
		if outcome.result.Replayed {
			replays++
		} else {
			commits++
		}
	}
	if commits != 1 || replays != 1 {
		t.Fatalf("competing finishes commits=%d replays=%d", commits, replays)
	}
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM durable_events
WHERE event_type = 'delivery.executing' AND affected_entity_id = ?`, 1, fixture.delivery.ID)
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM durable_events
WHERE event_type = 'delivery.succeeded' AND affected_entity_id = ?`, 1, fixture.delivery.ID)
}

func TestFinishEnvelopeValidationLeavesExecutingUnchanged(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*FinishDeliveryRequest)
	}{
		{"invalid_outcome", func(request *FinishDeliveryRequest) { request.Outcome = DeliveryPending }},
		{"invalid_code", func(request *FinishDeliveryRequest) { request.Code = "Not Safe" }},
		{"empty_summary", func(request *FinishDeliveryRequest) { request.Summary = "" }},
		{"null_result", func(request *FinishDeliveryRequest) { request.Result = json.RawMessage(`null`) }},
		{"oversized_result", func(request *FinishDeliveryRequest) {
			request.Result = json.RawMessage(`{"value":"` + strings.Repeat("x", maxDeliveryResultBytes) + `"}`)
		}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			room := newRoomFixture(t)
			fixture := newPendingDeliveryFixture(t, room, "invalid-finish-"+test.name, json.RawMessage(`{}`))
			if _, err := room.repo.StartDelivery(room.ctx, fixture.agent.Issued.Handle,
				fixture.delivery.ID, StartDeliveryRequest{ExpectedRevision: 1}); err != nil {
				t.Fatal(err)
			}
			request := FinishDeliveryRequest{
				ExpectedRevision: 2, Outcome: DeliveryFailed, Code: "no_effect",
				Summary: "No native effect occurred.",
			}
			test.mutate(&request)
			beforeEvents := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events")
			if _, err := room.repo.FinishDelivery(room.ctx, fixture.agent.Issued.Handle,
				fixture.delivery.ID, request); !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("invalid finish envelope = %v", err)
			}
			delivery, err := room.repo.GetDelivery(room.ctx, fixture.delivery.ID)
			if err != nil || delivery.State != DeliveryExecuting || delivery.Revision != 2 {
				t.Fatalf("invalid finish changed delivery = %#v, %v", delivery, err)
			}
			if got := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events"); got != beforeEvents {
				t.Fatal("invalid finish appended an event")
			}
		})
	}
}

func TestStartAndFinishEventFailuresRollbackStateAndCache(t *testing.T) {
	t.Run("start", func(t *testing.T) {
		room := newRoomFixture(t)
		fixture := newPendingDeliveryFixture(t, room, "start-event-rollback", nil)
		if _, err := room.store.DB().Exec(`CREATE TRIGGER fail_delivery_executing_event
BEFORE INSERT ON durable_events WHEN NEW.event_type = 'delivery.executing'
BEGIN SELECT RAISE(ABORT, 'injected start event failure'); END;`); err != nil {
			t.Fatal(err)
		}
		beforeEvents := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events")
		if _, err := room.repo.StartDelivery(room.ctx, fixture.agent.Issued.Handle,
			fixture.delivery.ID, StartDeliveryRequest{ExpectedRevision: 1}); err == nil {
			t.Fatal("start survived injected event failure")
		}
		assertPendingDeliveryUnchanged(t, room, fixture.delivery.ID, beforeEvents)
		if _, exists := room.repo.executionContracts[fixture.delivery.ID]; exists {
			t.Fatal("failed start captured an execution contract")
		}
	})

	t.Run("finish", func(t *testing.T) {
		room := newRoomFixture(t)
		fixture := newPendingDeliveryFixture(t, room, "finish-event-rollback", json.RawMessage(`{}`))
		if _, err := room.repo.StartDelivery(room.ctx, fixture.agent.Issued.Handle,
			fixture.delivery.ID, StartDeliveryRequest{ExpectedRevision: 1}); err != nil {
			t.Fatal(err)
		}
		if _, err := room.store.DB().Exec(`CREATE TRIGGER fail_delivery_succeeded_event
BEFORE INSERT ON durable_events WHEN NEW.event_type = 'delivery.succeeded'
BEGIN SELECT RAISE(ABORT, 'injected finish event failure'); END;`); err != nil {
			t.Fatal(err)
		}
		finish := FinishDeliveryRequest{
			ExpectedRevision: 2, Outcome: DeliverySucceeded, Code: "done",
			Summary: "Reached the fixture success boundary.", Result: json.RawMessage(`{}`),
		}
		beforeEvents := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events")
		if _, err := room.repo.FinishDelivery(room.ctx, fixture.agent.Issued.Handle,
			fixture.delivery.ID, finish); err == nil {
			t.Fatal("finish survived injected event failure")
		}
		delivery, err := room.repo.GetDelivery(room.ctx, fixture.delivery.ID)
		if err != nil || delivery.State != DeliveryExecuting || delivery.Revision != 2 {
			t.Fatalf("failed finish changed delivery = %#v, %v", delivery, err)
		}
		if got := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events"); got != beforeEvents {
			t.Fatal("failed finish retained an event")
		}
		if _, exists := room.repo.executionContracts[fixture.delivery.ID]; !exists {
			t.Fatal("failed finish deleted the execution contract")
		}
		if _, err := room.store.DB().Exec("DROP TRIGGER fail_delivery_succeeded_event"); err != nil {
			t.Fatal(err)
		}
		if _, err := room.repo.FinishDelivery(room.ctx, fixture.agent.Issued.Handle,
			fixture.delivery.ID, finish); err != nil {
			t.Fatalf("finish retry after transactional rollback: %v", err)
		}
		if _, exists := room.repo.executionContracts[fixture.delivery.ID]; exists {
			t.Fatal("committed finish retained execution contract")
		}
	})
}

func TestSessionLifecycleResolvesExecutingAndPreservesPending(t *testing.T) {
	tests := []struct {
		name string
		code string
		act  func(*testing.T, *roomFixture, lifecycleDeliveryFixture)
	}{
		{"client_close", "client_closed", func(t *testing.T, room *roomFixture, fixture lifecycleDeliveryFixture) {
			if _, err := room.repo.CloseSession(room.ctx, fixture.agent.Issued.Handle); err != nil {
				t.Fatal(err)
			}
		}},
		{"lease_expiry", "lease_expired", func(t *testing.T, room *roomFixture, _ lifecycleDeliveryFixture) {
			room.clock.Advance(session.DefaultLeaseDuration)
			if _, err := room.repo.ReapExpiredSessions(room.ctx); err != nil {
				t.Fatal(err)
			}
		}},
		{"session_revoke", "session_revoked", func(t *testing.T, room *roomFixture, fixture lifecycleDeliveryFixture) {
			if _, err := room.sessions.Revoke(fixture.agent.Issued.Handle); err != nil {
				t.Fatal(err)
			}
			if _, err := room.repo.LookupSession(room.ctx, fixture.agent.Issued.Handle); !errors.Is(err, session.ErrSessionRevoked) {
				t.Fatalf("revoked lookup = %v", err)
			}
		}},
		{"session_detach", "session_detached", func(t *testing.T, room *roomFixture, fixture lifecycleDeliveryFixture) {
			member, err := room.repo.GetMember(room.ctx, fixture.agent.Member.ID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := room.repo.DetachCurrentSession(room.ctx, room.actor, member.ID, member.Revision); err != nil {
				t.Fatal(err)
			}
		}},
		{"server_shutdown", "server_shutdown", func(t *testing.T, room *roomFixture, _ lifecycleDeliveryFixture) {
			if err := room.repo.ShutdownSessions(room.ctx); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			room := newRoomFixture(t)
			fixture := newLifecycleDeliveryFixture(t, room, test.name)
			test.act(t, room, fixture)
			assertLifecycleDelivery(t, room, fixture.executing.ID, DeliveryOutcomeUnknown, test.code)
			assertLifecycleDelivery(t, room, fixture.pending.ID, DeliveryPending, "")
			assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM durable_events
WHERE event_type = 'delivery.outcome_unknown' AND affected_entity_id = ? AND affected_revision = 3`,
				1, fixture.executing.ID)
			if _, exists := room.repo.executionContracts[fixture.executing.ID]; exists {
				t.Fatal("terminal lifecycle retained execution contract")
			}
		})
	}
}

func TestDismissalTransitionsEveryDeliveryInGlobalIDOrder(t *testing.T) {
	room := newRoomFixture(t)
	fixture := newLifecycleDeliveryFixture(t, room, "dismissal-state-machine")
	before := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events")
	result, err := room.repo.DismissMember(room.ctx, room.actor, fixture.agent.Member.ID)
	if err != nil {
		t.Fatal(err)
	}
	if result.CancelledDeliveries != 1 || result.UnknownDeliveries != 1 {
		t.Fatalf("dismissal counts = %#v", result)
	}
	assertLifecycleDelivery(t, room, fixture.pending.ID, DeliveryCancelled, "member_dismissed")
	assertLifecycleDelivery(t, room, fixture.executing.ID, DeliveryOutcomeUnknown, "member_dismissed")
	rows, err := room.store.DB().Query(`SELECT affected_entity_id FROM durable_events
WHERE sequence > ? AND event_type IN ('delivery.cancelled','delivery.outcome_unknown')
ORDER BY sequence`, before)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var eventIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		eventIDs = append(eventIDs, id)
	}
	want := []string{fixture.pending.ID, fixture.executing.ID}
	sort.Strings(want)
	if !equalStrings(eventIDs, want) {
		t.Fatalf("dismissal delivery event order = %v, want %v", eventIDs, want)
	}
	if _, exists := room.repo.executionContracts[fixture.executing.ID]; exists {
		t.Fatal("dismissal retained execution contract")
	}
}

func TestLifecycleEventFailureRollsBackStateAndRetainsContract(t *testing.T) {
	room := newRoomFixture(t)
	fixture := newLifecycleDeliveryFixture(t, room, "lifecycle-rollback")
	if _, err := room.store.DB().Exec(`CREATE TRIGGER fail_delivery_resolution_event
BEFORE INSERT ON durable_events WHEN NEW.event_type = 'delivery.outcome_unknown'
BEGIN SELECT RAISE(ABORT, 'injected delivery event failure'); END;`); err != nil {
		t.Fatal(err)
	}
	beforeEvents := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events")
	if _, err := room.repo.CloseSession(room.ctx, fixture.agent.Issued.Handle); err == nil {
		t.Fatal("close survived injected lifecycle event failure")
	}
	assertLifecycleDelivery(t, room, fixture.executing.ID, DeliveryExecuting, "")
	assertString(t, room.store.DB(), "SELECT status FROM logical_sessions WHERE session_id = ?",
		"active", fixture.agent.Issued.Session.ID)
	if got := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events"); got != beforeEvents {
		t.Fatal("failed lifecycle transaction retained an event")
	}
	if _, exists := room.repo.executionContracts[fixture.executing.ID]; !exists {
		t.Fatal("failed lifecycle transaction deleted execution contract")
	}
	if _, err := room.store.DB().Exec("DROP TRIGGER fail_delivery_resolution_event"); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.ReapExpiredSessions(room.ctx); err != nil {
		t.Fatal(err)
	}
	assertLifecycleDelivery(t, room, fixture.executing.ID, DeliveryOutcomeUnknown, "client_closed")
	if _, exists := room.repo.executionContracts[fixture.executing.ID]; exists {
		t.Fatal("committed lifecycle retry retained execution contract")
	}
}

func TestRestartReconciliationResolvesExecutingPreservesPendingAndOrdersEvents(t *testing.T) {
	room := newRoomFixture(t)
	first := newLifecycleDeliveryFixture(t, room, "restart-first")
	second := newLifecycleDeliveryFixture(t, room, "restart-second")
	path := room.path
	clock := room.clock
	before := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events")
	if err := room.store.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := storage.OpenWithOptions(testProjectID, path, storage.Options{Now: clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	manager, err := session.NewManager("instance-after-crash", session.Config{Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	repo, err := New(context.Background(), store, manager, Config{Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	for _, deliveryID := range []string{first.executing.ID, second.executing.ID} {
		delivery, err := repo.GetDelivery(context.Background(), deliveryID)
		if err != nil || delivery.State != DeliveryOutcomeUnknown || delivery.TerminalCode != "server_restart" {
			t.Fatalf("restart execution resolution = %#v, %v", delivery, err)
		}
	}
	for _, deliveryID := range []string{first.pending.ID, second.pending.ID} {
		delivery, err := repo.GetDelivery(context.Background(), deliveryID)
		if err != nil || delivery.State != DeliveryPending {
			t.Fatalf("restart pending delivery = %#v, %v", delivery, err)
		}
	}
	rows, err := store.DB().Query(`SELECT affected_entity_id FROM durable_events
WHERE sequence > ? AND event_type = 'delivery.outcome_unknown' ORDER BY sequence`, before)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	want := []string{first.executing.ID, second.executing.ID}
	sort.Strings(want)
	if !equalStrings(ids, want) {
		t.Fatalf("restart delivery event order = %v, want %v", ids, want)
	}
}

func TestReapExpiredSessionsOrdersDeliveryEventsGlobally(t *testing.T) {
	room := newRoomFixture(t)
	first := newLifecycleDeliveryFixture(t, room, "expiry-order-first")
	second := newLifecycleDeliveryFixture(t, room, "expiry-order-second")
	before := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events")
	room.clock.Advance(session.DefaultLeaseDuration)
	if _, err := room.repo.ReapExpiredSessions(room.ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := room.store.DB().Query(`SELECT affected_entity_id FROM durable_events
WHERE sequence > ? AND event_type = 'delivery.outcome_unknown' ORDER BY sequence`, before)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	want := []string{first.executing.ID, second.executing.ID}
	sort.Strings(want)
	if !equalStrings(ids, want) {
		t.Fatalf("expiry delivery event order = %v, want %v", ids, want)
	}
	for _, id := range want {
		assertLifecycleDelivery(t, room, id, DeliveryOutcomeUnknown, "lease_expired")
	}
}

func TestShutdownSessionsOrdersDeliveryEventsGlobally(t *testing.T) {
	room := newRoomFixture(t)
	first := newLifecycleDeliveryFixture(t, room, "shutdown-order-first")
	second := newLifecycleDeliveryFixture(t, room, "shutdown-order-second")
	before := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events")
	if err := room.repo.ShutdownSessions(room.ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := room.store.DB().Query(`SELECT affected_entity_id FROM durable_events
WHERE sequence > ? AND event_type = 'delivery.outcome_unknown' ORDER BY sequence`, before)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	want := []string{first.executing.ID, second.executing.ID}
	sort.Strings(want)
	if !equalStrings(ids, want) {
		t.Fatalf("shutdown delivery event order = %v, want %v", ids, want)
	}
	for _, id := range want {
		assertLifecycleDelivery(t, room, id, DeliveryOutcomeUnknown, "server_shutdown")
	}
}

func sendPendingToAttachedAgent(
	t *testing.T,
	room *roomFixture,
	agent AgentAttachment,
	key string,
) InitialDelivery {
	t.Helper()
	request := basicMessageRequest(room, key, []string{agent.Member.ID})
	request.Method = DeliveryMethod{
		ID: "fixture/queue", ContractVersion: 1,
		Arguments: json.RawMessage(`{"value":1}`),
	}
	result, err := room.repo.SendMessage(room.ctx, room.actor, request)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Deliveries) != 1 {
		t.Fatalf("initial deliveries = %#v", result.Deliveries)
	}
	return result.Deliveries[0]
}

func assertPendingDeliveryUnchanged(t *testing.T, room *roomFixture, deliveryID string, eventCount int) {
	t.Helper()
	delivery, err := room.repo.GetDelivery(room.ctx, deliveryID)
	if err != nil || delivery.State != DeliveryPending || delivery.Revision != 1 {
		t.Fatalf("pending delivery changed = %#v, %v", delivery, err)
	}
	if got := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events"); got != eventCount {
		t.Fatalf("failed transition event count = %d, want %d", got, eventCount)
	}
}

type lifecycleDeliveryFixture struct {
	agent     AgentAttachment
	executing InitialDelivery
	pending   InitialDelivery
}

func newLifecycleDeliveryFixture(t *testing.T, room *roomFixture, subject string) lifecycleDeliveryFixture {
	t.Helper()
	first := newPendingDeliveryFixture(t, room, subject, nil)
	second := sendPendingToAttachedAgent(t, room, first.agent, "pending-"+subject)
	if _, err := room.repo.StartDelivery(room.ctx, first.agent.Issued.Handle,
		first.delivery.ID, StartDeliveryRequest{ExpectedRevision: 1}); err != nil {
		t.Fatal(err)
	}
	return lifecycleDeliveryFixture{agent: first.agent, executing: first.delivery, pending: second}
}

func assertLifecycleDelivery(
	t *testing.T,
	room *roomFixture,
	deliveryID string,
	wantState DeliveryState,
	wantCode string,
) {
	t.Helper()
	delivery, err := room.repo.GetDelivery(room.ctx, deliveryID)
	if err != nil {
		t.Fatal(err)
	}
	if delivery.State != wantState || delivery.TerminalCode != wantCode {
		t.Fatalf("delivery %s = state %s code %q, want %s/%q",
			deliveryID, delivery.State, delivery.TerminalCode, wantState, wantCode)
	}
}

func TestStartUnsupportedBecomesDefiniteFailure(t *testing.T) {
	room := newRoomFixture(t)
	fixture := newPendingDeliveryFixture(t, room, "unsupported-start", nil)
	empty := validAgentStatus(room.clock.Now())
	empty.Methods = []AgentMethod{}
	if _, err := room.repo.PublishAgentStatus(room.ctx, fixture.agent.Issued.Handle, empty); err != nil {
		t.Fatal(err)
	}
	result, err := room.repo.StartDelivery(room.ctx, fixture.agent.Issued.Handle,
		fixture.delivery.ID, StartDeliveryRequest{ExpectedRevision: 1})
	if err != nil {
		t.Fatal(err)
	}
	if result.Disposition != StartDeliveryTerminal || result.Message != nil ||
		result.Delivery.State != DeliveryFailed || result.Delivery.Revision != 2 ||
		result.Delivery.TerminalCode != "method_unavailable" || !result.Delivery.StartedAt.IsZero() {
		t.Fatalf("unsupported start = %#v", result)
	}
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM durable_events
WHERE event_type = 'delivery.failed' AND affected_entity_id = ?`, 1, fixture.delivery.ID)
}

func TestStartRevalidatesStoredArgumentsAgainstCurrentSessionContract(t *testing.T) {
	room := newRoomFixture(t)
	fixture := newPendingDeliveryFixture(t, room, "argument-revalidation", nil)
	if _, err := room.repo.CloseSession(room.ctx, fixture.agent.Issued.Handle); err != nil {
		t.Fatal(err)
	}
	reconnected, err := room.repo.IssueAgentSession(room.ctx, testAgentRequest("argument-revalidation"))
	if err != nil {
		t.Fatal(err)
	}
	status := validAgentStatus(room.clock.Now())
	status.Methods = []AgentMethod{{
		MethodID: "fixture/queue", ContractVersion: 1, DisplayLabel: "Changed connector contract",
		ArgumentsSchema:       json.RawMessage(`{"type":"object","required":["value"],"properties":{"value":{"type":"string"}},"additionalProperties":false}`),
		MaximumArgumentsBytes: maxMethodArguments,
		SuccessBoundary:       "The fixture durably records the queue entry.",
	}}
	if _, err := room.repo.PublishAgentStatus(room.ctx, reconnected.Issued.Handle, status); err != nil {
		t.Fatal(err)
	}
	result, err := room.repo.StartDelivery(room.ctx, reconnected.Issued.Handle,
		fixture.delivery.ID, StartDeliveryRequest{ExpectedRevision: 1})
	if err != nil {
		t.Fatal(err)
	}
	if result.Disposition != StartDeliveryTerminal || result.Delivery.State != DeliveryFailed ||
		result.Delivery.TerminalCode != "method_unavailable" {
		t.Fatalf("argument revalidation result = %#v", result)
	}
}

func TestStartUsesPostContentionFrozenCapabilityTime(t *testing.T) {
	room := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{StatusFreshness: 10 * time.Second}})
	fixture := newPendingDeliveryFixture(t, room, "start-contention-freshness", nil)
	blocker, err := room.store.BeginWrite(room.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback() //nolint:errcheck
	type result struct {
		value StartDeliveryResult
		err   error
	}
	done := make(chan result, 1)
	go func() {
		value, err := room.repo.StartDelivery(room.ctx, fixture.agent.Issued.Handle,
			fixture.delivery.ID, StartDeliveryRequest{ExpectedRevision: 1})
		done <- result{value: value, err: err}
	}()
	deadline := time.Now().Add(time.Second)
	for room.repo.mu.TryLock() {
		room.repo.mu.Unlock()
		if time.Now().After(deadline) {
			t.Fatal("delivery start did not reach writer contention")
		}
		runtime.Gosched()
	}
	room.clock.Advance(11 * time.Second)
	if err := blocker.Commit(); err != nil {
		t.Fatal(err)
	}
	started := <-done
	if started.err != nil || started.value.Disposition != StartDeliveryTerminal ||
		started.value.Delivery.TerminalCode != "method_unavailable" {
		t.Fatalf("post-contention capability decision = %#v, %v", started.value, started.err)
	}
}

func TestFinishUsesCapturedContractAfterStatusRemoval(t *testing.T) {
	room := newRoomFixture(t)
	fixture := newPendingDeliveryFixture(t, room, "captured-contract",
		json.RawMessage(`{"type":"object","required":["ok"],"properties":{"ok":{"const":true}},"additionalProperties":false}`))
	if _, err := room.repo.StartDelivery(room.ctx, fixture.agent.Issued.Handle,
		fixture.delivery.ID, StartDeliveryRequest{ExpectedRevision: 1}); err != nil {
		t.Fatal(err)
	}
	empty := validAgentStatus(room.clock.Now())
	empty.Methods = []AgentMethod{}
	if _, err := room.repo.PublishAgentStatus(room.ctx, fixture.agent.Issued.Handle, empty); err != nil {
		t.Fatal(err)
	}
	finish := FinishDeliveryRequest{
		ExpectedRevision: 2, Outcome: DeliverySucceeded, Code: "done",
		Summary: "Reached the captured success boundary.", Result: json.RawMessage(`{"ok":true}`),
	}
	if _, err := room.repo.FinishDelivery(room.ctx, fixture.agent.Issued.Handle,
		fixture.delivery.ID, finish); err != nil {
		t.Fatalf("finish after status removal: %v", err)
	}
}

func TestFinishResultMustMatchCapturedSchema(t *testing.T) {
	t.Run("schema violation", func(t *testing.T) {
		room := newRoomFixture(t)
		fixture := newPendingDeliveryFixture(t, room, "result-invalid",
			json.RawMessage(`{"type":"object","required":["ok"],"properties":{"ok":{"type":"boolean"}}}`))
		if _, err := room.repo.StartDelivery(room.ctx, fixture.agent.Issued.Handle,
			fixture.delivery.ID, StartDeliveryRequest{ExpectedRevision: 1}); err != nil {
			t.Fatal(err)
		}
		_, err := room.repo.FinishDelivery(room.ctx, fixture.agent.Issued.Handle,
			fixture.delivery.ID, FinishDeliveryRequest{
				ExpectedRevision: 2, Outcome: DeliverySucceeded, Code: "done",
				Summary: "Invalid result.", Result: json.RawMessage(`{"ok":"yes"}`),
			})
		if !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("schema-invalid result = %v", err)
		}
		delivery, getErr := room.repo.GetDelivery(room.ctx, fixture.delivery.ID)
		if getErr != nil || delivery.State != DeliveryExecuting || delivery.Revision != 2 {
			t.Fatalf("invalid result changed delivery = %#v, %v", delivery, getErr)
		}
	})

	t.Run("schema omitted", func(t *testing.T) {
		room := newRoomFixture(t)
		fixture := newPendingDeliveryFixture(t, room, "result-omitted-schema", nil)
		if _, err := room.repo.StartDelivery(room.ctx, fixture.agent.Issued.Handle,
			fixture.delivery.ID, StartDeliveryRequest{ExpectedRevision: 1}); err != nil {
			t.Fatal(err)
		}
		_, err := room.repo.FinishDelivery(room.ctx, fixture.agent.Issued.Handle,
			fixture.delivery.ID, FinishDeliveryRequest{
				ExpectedRevision: 2, Outcome: DeliveryFailed, Code: "no_effect",
				Summary: "No native effect occurred.", Result: json.RawMessage(`{}`),
			})
		if !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("result without schema = %v", err)
		}
	})
}

func TestFinishDeliveryLegalOutcomesAndAuthorization(t *testing.T) {
	for _, outcome := range []DeliveryState{DeliverySucceeded, DeliveryFailed, DeliveryOutcomeUnknown} {
		t.Run(string(outcome), func(t *testing.T) {
			room := newRoomFixture(t)
			fixture := newPendingDeliveryFixture(t, room, "legal-"+string(outcome), nil)
			if _, err := room.repo.StartDelivery(room.ctx, fixture.agent.Issued.Handle,
				fixture.delivery.ID, StartDeliveryRequest{ExpectedRevision: 1}); err != nil {
				t.Fatal(err)
			}
			result, err := room.repo.FinishDelivery(room.ctx, fixture.agent.Issued.Handle,
				fixture.delivery.ID, FinishDeliveryRequest{
					ExpectedRevision: 2, Outcome: outcome, Code: "fixture_terminal",
					Summary: "The fixture reported its exact terminal boundary.",
				})
			if err != nil || result.Delivery.State != outcome || result.Delivery.Revision != 3 {
				t.Fatalf("finish %s = %#v, %v", outcome, result, err)
			}
			assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM durable_events
WHERE event_type = ? AND affected_entity_id = ?`, 1,
				"delivery."+string(outcome), fixture.delivery.ID)
		})
	}

	room := newRoomFixture(t)
	fixture := newPendingDeliveryFixture(t, room, "finish-auth", nil)
	if _, err := room.repo.StartDelivery(room.ctx, fixture.agent.Issued.Handle,
		fixture.delivery.ID, StartDeliveryRequest{ExpectedRevision: 1}); err != nil {
		t.Fatal(err)
	}
	request := FinishDeliveryRequest{
		ExpectedRevision: 2, Outcome: DeliveryFailed, Code: "no_effect",
		Summary: "No native effect occurred.",
	}
	if _, err := room.repo.FinishDelivery(room.ctx, room.operator.Handle,
		fixture.delivery.ID, request); !errors.Is(err, ErrForbidden) {
		t.Fatalf("operator finish = %v", err)
	}
	other := mustAttachAgent(t, room, "finish-wrong-recipient")
	if _, err := room.repo.FinishDelivery(room.ctx, other.Issued.Handle,
		fixture.delivery.ID, request); !errors.Is(err, ErrForbidden) {
		t.Fatalf("wrong recipient finish = %v", err)
	}

	pending := sendPendingToAttachedAgent(t, room, fixture.agent, "finish-pending")
	if _, err := room.repo.FinishDelivery(room.ctx, fixture.agent.Issued.Handle,
		pending.ID, FinishDeliveryRequest{
			ExpectedRevision: 1, Outcome: DeliveryFailed, Code: "no_effect",
			Summary: "No native effect occurred.",
		}); !errors.Is(err, ErrDeliveryAlreadyStarted) {
		t.Fatalf("finish pending delivery = %v", err)
	}
}
