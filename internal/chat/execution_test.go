package chat

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"sync"
	"testing"

	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/storage"
)

type pendingDeliveryFixture struct {
	agent    AgentAttachment
	delivery InitialDelivery
	message  Message
}

func newPendingDeliveryFixture(t *testing.T, room *roomFixture, subject string, _ json.RawMessage) pendingDeliveryFixture {
	t.Helper()
	agent := mustAttachAgent(t, room, subject)
	simplifiedStatus(t, room, agent, "idle", NativeSupport{Start: true, Queue: true, Steer: true, Interrupt: true})
	result := simplifiedSend(t, room, agent.Member.ID, "execution-"+subject, "normal", "")
	return pendingDeliveryFixture{agent: agent, delivery: result.Deliveries[0], message: result.Message}
}
func sendPendingToAttachedAgent(t *testing.T, room *roomFixture, agent AgentAttachment, key string) Delivery {
	t.Helper()
	result := simplifiedSend(t, room, agent.Member.ID, key, "normal", "")
	delivery, err := room.repo.GetDelivery(room.ctx, result.Deliveries[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	return delivery
}

func TestInputStartFinishEventsAndReplay(t *testing.T) {
	room := newRoomFixture(t)
	fixture := newPendingDeliveryFixture(t, room, "events", nil)
	input := simplifiedStart(t, room, fixture.agent, "start", "live", fixture.delivery.ID)
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type='delivery.executing' AND affected_entity_id=? AND affected_revision=2", 1, fixture.delivery.ID)
	request := FinishDeliveryInputRequest{ExpectedRevision: 1, Outcome: "succeeded", Boundary: "native_queue"}
	finished, err := room.repo.FinishDeliveryInput(room.ctx, ActorFromSession(fixture.agent.Issued.Session), input.ID, request)
	if err != nil {
		t.Fatal(err)
	}
	before := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events")
	replay, err := room.repo.FinishDeliveryInput(room.ctx, ActorFromSession(fixture.agent.Issued.Session), input.ID, request)
	if err != nil || !replay.Replayed || replay.Input.Receipt.FinishedAt != finished.Input.Receipt.FinishedAt {
		t.Fatalf("finish replay %#v, %v", replay, err)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM durable_events", before)
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type='delivery.succeeded' AND affected_entity_id=? AND affected_revision=3", 1, fixture.delivery.ID)
	request.Boundary = "accepted"
	if _, err := room.repo.FinishDeliveryInput(room.ctx, ActorFromSession(fixture.agent.Issued.Session), input.ID, request); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("conflict %v", err)
	}
}

func TestInputStartRevisionAuthorizationAndExclusiveOwnership(t *testing.T) {
	room := newRoomFixture(t)
	fixture := newPendingDeliveryFixture(t, room, "start-auth", nil)
	actor := ActorFromSession(fixture.agent.Issued.Session)
	request := StartDeliveryInputRequest{IdempotencyKey: "start", Kind: "live", DeliveryID: fixture.delivery.ID, ExpectedRevision: 2}
	if _, err := room.repo.StartDeliveryInput(room.ctx, actor, request); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("revision %v", err)
	}
	request.ExpectedRevision = 1
	if _, err := room.repo.StartDeliveryInput(room.ctx, room.actor, request); !errors.Is(err, ErrForbidden) {
		t.Fatalf("operator %v", err)
	}
	other := mustAttachAgent(t, room, "other")
	if _, err := room.repo.StartDeliveryInput(room.ctx, ActorFromSession(other.Issued.Session), request); !errors.Is(err, ErrForbidden) {
		t.Fatalf("other %v", err)
	}
	result, err := room.repo.StartDeliveryInput(room.ctx, actor, request)
	if err != nil {
		t.Fatal(err)
	}
	next := sendPendingToAttachedAgent(t, room, fixture.agent, "next")
	request.IdempotencyKey = "next"
	request.DeliveryID = next.ID
	if _, err := room.repo.StartDeliveryInput(room.ctx, actor, request); !errors.Is(err, ErrInputBusy) {
		t.Fatalf("unfinished ownership %v", err)
	}
	finish := FinishDeliveryInputRequest{ExpectedRevision: 1, Outcome: "succeeded", Boundary: "accepted"}
	if _, err := room.repo.FinishDeliveryInput(room.ctx, ActorFromSession(other.Issued.Session), result.Input.ID, finish); !errors.Is(err, ErrForbidden) {
		t.Fatalf("finish other %v", err)
	}
	if _, err := room.repo.ListDeliveryInputMessages(room.ctx, ActorFromSession(other.Issued.Session), result.Input.ID, 0, 10); !errors.Is(err, ErrForbidden) {
		t.Fatalf("pages other %v", err)
	}
}

func TestInputProjectExecutionLimitCountsInputs(t *testing.T) {
	room := newRoomFixtureWithLimits(t, Limits{MaxExecutingDeliveriesPerProject: 1})
	first := newPendingDeliveryFixture(t, room, "budget-one", nil)
	second := newPendingDeliveryFixture(t, room, "budget-two", nil)
	input := simplifiedStart(t, room, first.agent, "first", "live", first.delivery.ID)
	before := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events")
	if _, err := room.repo.StartDeliveryInput(room.ctx, ActorFromSession(second.agent.Issued.Session), StartDeliveryInputRequest{IdempotencyKey: "second", Kind: "live", DeliveryID: second.delivery.ID, ExpectedRevision: 1}); !errors.Is(err, ErrResourceLimit) {
		t.Fatalf("budget %v", err)
	}
	assertPendingDeliveryUnchanged(t, room, second.delivery.ID, before)
	simplifiedFinish(t, room, first.agent, input, "succeeded", "accepted")
	simplifiedStart(t, room, second.agent, "second", "live", second.delivery.ID)
}

func TestCompetingInputStartAndFinishHaveSingleTransitions(t *testing.T) {
	room := newRoomFixture(t)
	fixture := newPendingDeliveryFixture(t, room, "compete", nil)
	actor := ActorFromSession(fixture.agent.Issued.Session)
	gate := make(chan struct{})
	var wait sync.WaitGroup
	var mu sync.Mutex
	var inputs []DeliveryInput
	var failures []error
	for _, key := range []string{"a", "b"} {
		wait.Add(1)
		go func(key string) {
			defer wait.Done()
			<-gate
			result, err := room.repo.StartDeliveryInput(room.ctx, actor, StartDeliveryInputRequest{IdempotencyKey: key, Kind: "live", DeliveryID: fixture.delivery.ID, ExpectedRevision: 1})
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				inputs = append(inputs, *result.Input)
			} else {
				failures = append(failures, err)
			}
		}(key)
	}
	close(gate)
	wait.Wait()
	if len(inputs) != 1 || len(failures) != 1 || !errors.Is(failures[0], ErrInputBusy) {
		t.Fatalf("starts %#v %v", inputs, failures)
	}
	gate = make(chan struct{})
	var results []FinishDeliveryInputResult
	failures = nil
	request := FinishDeliveryInputRequest{ExpectedRevision: 1, Outcome: "succeeded", Boundary: "accepted"}
	for i := 0; i < 2; i++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			<-gate
			result, err := room.repo.FinishDeliveryInput(room.ctx, actor, inputs[0].ID, request)
			mu.Lock()
			defer mu.Unlock()
			results = append(results, result)
			if err != nil {
				failures = append(failures, err)
			}
		}()
	}
	close(gate)
	wait.Wait()
	if len(failures) != 0 || len(results) != 2 || results[0].Replayed == results[1].Replayed {
		t.Fatalf("finishes %#v %v", results, failures)
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type='delivery.succeeded' AND affected_entity_id=?", 1, fixture.delivery.ID)
}

func TestInputFinishValidationDoesNotCloseOwnership(t *testing.T) {
	for _, request := range []FinishDeliveryInputRequest{
		{ExpectedRevision: 0, Outcome: "succeeded", Boundary: "accepted"},
		{ExpectedRevision: 1, Outcome: "failed", Boundary: "accepted", Reason: reason("no_effect", "No input effect.")},
		{ExpectedRevision: 1, Outcome: "deferred", Boundary: "no_input_effect"},
		{ExpectedRevision: 1, Outcome: "outcome_unknown", Boundary: "no_input_effect", Reason: reason("unknown", "Uncertain input.")},
		{ExpectedRevision: 1, Outcome: "succeeded", Boundary: "steered", PriorityResult: &PriorityResult{Action: "steer", Outcome: "applied"}},
	} {
		t.Run(request.Outcome+"/"+request.Boundary, func(t *testing.T) {
			room := newRoomFixture(t)
			fixture := newPendingDeliveryFixture(t, room, "invalid", nil)
			input := simplifiedStart(t, room, fixture.agent, "start", "live", fixture.delivery.ID)
			before := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events")
			if _, err := room.repo.FinishDeliveryInput(room.ctx, ActorFromSession(fixture.agent.Issued.Session), input.ID, request); !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("validation %v", err)
			}
			delivery, err := room.repo.GetDelivery(room.ctx, fixture.delivery.ID)
			if err != nil || delivery.State != DeliveryExecuting || delivery.Revision != 2 {
				t.Fatalf("ownership %#v, %v", delivery, err)
			}
			assertCount(t, room.store.DB(), "SELECT count(*) FROM durable_events", before)
		})
	}
}

func TestInputBatchTransactionFaultRollsBackEveryRow(t *testing.T) {
	for _, stage := range []string{"start", "finish"} {
		t.Run(stage, func(t *testing.T) {
			room := newRoomFixture(t)
			fixture := newPendingDeliveryFixture(t, room, "fault-"+stage, nil)
			second := sendPendingToAttachedAgent(t, room, fixture.agent, "second-"+stage)
			var input DeliveryInput
			if stage == "finish" {
				input = simplifiedStart(t, room, fixture.agent, "start", "backlog", "")
			}
			event := "delivery.executing"
			if stage == "finish" {
				event = "delivery.succeeded"
			}
			// Fault the second selected row, after the first row and its event
			// were written inside the transaction. Neither may survive rollback.
			trigger := "CREATE TRIGGER fail_input_event BEFORE INSERT ON durable_events WHEN NEW.event_type='" + event + "' AND NEW.affected_entity_id='" + second.ID + "' BEGIN SELECT RAISE(ABORT, 'injected input event fault'); END;"
			if _, err := room.store.DB().Exec(trigger); err != nil {
				t.Fatal(err)
			}
			before := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events")
			if stage == "start" {
				if _, err := room.repo.StartDeliveryInput(room.ctx, ActorFromSession(fixture.agent.Issued.Session), StartDeliveryInputRequest{IdempotencyKey: "start", Kind: "backlog"}); err == nil {
					t.Fatal("start fault acknowledged")
				}
				assertPendingDeliveryUnchanged(t, room, fixture.delivery.ID, before)
				assertPendingDeliveryUnchanged(t, room, second.ID, before)
				assertCount(t, room.store.DB(), "SELECT count(*) FROM delivery_inputs", 0)
				assertCount(t, room.store.DB(), "SELECT count(*) FROM delivery_input_start_keys", 0)
			} else {
				if _, err := room.repo.FinishDeliveryInput(room.ctx, ActorFromSession(fixture.agent.Issued.Session), input.ID, FinishDeliveryInputRequest{ExpectedRevision: 1, Outcome: "succeeded", Boundary: "accepted"}); err == nil {
					t.Fatal("finish fault acknowledged")
				}
				for _, id := range []string{fixture.delivery.ID, second.ID} {
					delivery, err := room.repo.GetDelivery(room.ctx, id)
					if err != nil || delivery.State != DeliveryExecuting {
						t.Fatalf("half batch %#v, %v", delivery, err)
					}
				}
				assertCount(t, room.store.DB(), "SELECT count(*) FROM durable_events", before)
				assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM delivery_inputs WHERE input_id=? AND state='executing' AND receipt_json IS NULL", 1, input.ID)
			}
			if _, err := room.store.DB().Exec("DROP TRIGGER fail_input_event"); err != nil {
				t.Fatal(err)
			}
		})
	}
}

type lifecycleDeliveryFixture struct {
	agent              AgentAttachment
	executing, pending Delivery
	input              DeliveryInput
}

func newLifecycleDeliveryFixture(t *testing.T, room *roomFixture, subject string) lifecycleDeliveryFixture {
	t.Helper()
	first := newPendingDeliveryFixture(t, room, subject, nil)
	input := simplifiedStart(t, room, first.agent, "input-"+subject, "live", first.delivery.ID)
	pending := sendPendingToAttachedAgent(t, room, first.agent, "pending-"+subject)
	executing, err := room.repo.GetDelivery(room.ctx, first.delivery.ID)
	if err != nil {
		t.Fatal(err)
	}
	return lifecycleDeliveryFixture{agent: first.agent, executing: executing, pending: pending, input: input}
}
func assertLifecycleDelivery(t *testing.T, room *roomFixture, id string, state DeliveryState, code string) {
	t.Helper()
	delivery, err := room.repo.GetDelivery(room.ctx, id)
	if err != nil || delivery.State != state || delivery.TerminalCode != code {
		t.Fatalf("delivery %#v, %v; expected %s/%s", delivery, err, state, code)
	}
}
func assertPendingDeliveryUnchanged(t *testing.T, room *roomFixture, id string, eventCount int) {
	t.Helper()
	delivery, err := room.repo.GetDelivery(room.ctx, id)
	if err != nil || delivery.State != DeliveryPending || delivery.Revision != 1 {
		t.Fatalf("pending %#v, %v", delivery, err)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM durable_events", eventCount)
}
func TestSessionLifecycleResolvesInputAndPreservesPending(t *testing.T) {
	tests := []struct {
		name, code string
		act        func(*testing.T, *roomFixture, lifecycleDeliveryFixture)
	}{
		{"close", "client_closed", func(t *testing.T, r *roomFixture, f lifecycleDeliveryFixture) {
			_, err := r.repo.CloseSession(r.ctx, f.agent.Issued.Handle)
			if err != nil {
				t.Fatal(err)
			}
		}},
		{"expiry", "lease_expired", func(t *testing.T, r *roomFixture, _ lifecycleDeliveryFixture) {
			r.clock.Advance(session.DefaultLeaseDuration)
			if _, err := r.repo.ReapExpiredSessions(r.ctx); err != nil {
				t.Fatal(err)
			}
		}},
		{"revoke", "session_revoked", func(t *testing.T, r *roomFixture, f lifecycleDeliveryFixture) {
			if _, err := r.sessions.Revoke(f.agent.Issued.Handle); err != nil {
				t.Fatal(err)
			}
			if _, err := r.repo.LookupSession(r.ctx, f.agent.Issued.Handle); !errors.Is(err, session.ErrSessionRevoked) {
				t.Fatalf("revoke %v", err)
			}
		}},
		{"detach", "session_detached", func(t *testing.T, r *roomFixture, f lifecycleDeliveryFixture) {
			member, err := r.repo.GetMember(r.ctx, f.agent.Member.ID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.repo.DetachCurrentSession(r.ctx, r.actor, member.ID, member.Revision); err != nil {
				t.Fatal(err)
			}
		}},
		{"shutdown", "server_shutdown", func(t *testing.T, r *roomFixture, _ lifecycleDeliveryFixture) {
			if err := r.repo.ShutdownSessions(r.ctx); err != nil {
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
			assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM delivery_inputs WHERE input_id=? AND state='finished' AND json_extract(receipt_json,'$.outcome')='outcome_unknown'", 1, fixture.input.ID)
		})
	}
}
func TestInputLifecycleEventFailureRollsBackWholeReceipt(t *testing.T) {
	room := newRoomFixture(t)
	fixture := newLifecycleDeliveryFixture(t, room, "close-fault")
	if _, err := room.store.DB().Exec("CREATE TRIGGER lifecycle_fault BEFORE INSERT ON durable_events WHEN NEW.event_type='delivery.outcome_unknown' BEGIN SELECT RAISE(ABORT,'injected lifecycle failure'); END"); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.CloseSession(room.ctx, fixture.agent.Issued.Handle); err == nil {
		t.Fatal("lifecycle failure acknowledged")
	}
	assertLifecycleDelivery(t, room, fixture.executing.ID, DeliveryExecuting, "")
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM delivery_inputs WHERE input_id=? AND state='executing' AND receipt_json IS NULL", 1, fixture.input.ID)
	if _, err := room.store.DB().Exec("DROP TRIGGER lifecycle_fault"); err != nil {
		t.Fatal(err)
	}
	// Terminal persistence is retried through the existing pending-terminal seam.
	if _, err := room.repo.ReapExpiredSessions(room.ctx); err != nil {
		t.Fatal(err)
	}
	assertLifecycleDelivery(t, room, fixture.executing.ID, DeliveryOutcomeUnknown, "client_closed")
}
func TestInputRestartReconciliationPreservesPendingAndNativeProof(t *testing.T) {
	room := newRoomFixture(t)
	fixture := newLifecycleDeliveryFixture(t, room, "restart")
	if err := room.store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := storage.OpenWithOptions(testProjectID, room.path, storage.Options{Now: room.clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	manager, err := session.NewManager("instance-b", session.Config{Clock: room.clock})
	if err != nil {
		t.Fatal(err)
	}
	repo, err := New(context.Background(), store, manager, Config{Clock: room.clock})
	if err != nil {
		t.Fatal(err)
	}
	delivery, err := repo.GetDelivery(room.ctx, fixture.executing.ID)
	if err != nil || delivery.State != DeliveryOutcomeUnknown || delivery.TerminalCode != "server_restart" {
		t.Fatalf("restart executing %#v, %v", delivery, err)
	}
	delivery, err = repo.GetDelivery(room.ctx, fixture.pending.ID)
	if err != nil || delivery.State != DeliveryPending {
		t.Fatalf("restart pending %#v, %v", delivery, err)
	}
	assertCountArgs(t, store.DB(), "SELECT count(*) FROM delivery_inputs WHERE input_id=? AND state='finished' AND json_extract(receipt_json,'$.outcome')='outcome_unknown'", 1, fixture.input.ID)
}
func TestLifecycleDeliveryEventsKeepGlobalIDOrder(t *testing.T) {
	for _, kind := range []string{"expiry", "shutdown"} {
		t.Run(kind, func(t *testing.T) {
			room := newRoomFixture(t)
			a := newLifecycleDeliveryFixture(t, room, "a")
			b := newLifecycleDeliveryFixture(t, room, "b")
			if kind == "expiry" {
				room.clock.Advance(session.DefaultLeaseDuration)
				if _, err := room.repo.ReapExpiredSessions(room.ctx); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := room.repo.ShutdownSessions(room.ctx); err != nil {
					t.Fatal(err)
				}
			}
			rows, err := room.store.DB().Query("SELECT affected_entity_id FROM durable_events WHERE event_type='delivery.outcome_unknown' ORDER BY sequence")
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var actual []string
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					t.Fatal(err)
				}
				actual = append(actual, id)
			}
			expected := []string{a.executing.ID, b.executing.ID}
			sort.Strings(expected)
			if !equalStrings(actual, expected) {
				t.Fatalf("events %v != %v", actual, expected)
			}
		})
	}
}
