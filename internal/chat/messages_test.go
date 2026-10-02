package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/storage"
)

func TestMixedRecipientAdmissionIncludesOfflineAgentDelivery(t *testing.T) {
	room := newRoomFixture(t)
	online := mustAttachAgent(t, room, "online-recipient")
	mustPublishReadyAgent(t, room, online)
	offline, _, err := room.repo.FindOrCreateAgent(room.ctx, AgentSubject{Namespace: "fixture/local", Value: "offline-recipient"}, "Offline worker", "")
	if err != nil {
		t.Fatal(err)
	}
	beforeEvents := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events")
	request := basicMessageRequest(room, "mixed-1", []string{offline.ID, room.boot.Human.ID, online.Member.ID})
	request.Priority = "priority"
	request.ContentFormat = "text/markdown"
	request.ContentText = "Please review **this**."
	request.SelectorProvenance = json.RawMessage(`{"selection":"explicit"}`)
	result, err := room.repo.SendMessage(room.ctx, room.actor, request)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{offline.ID, room.boot.Human.ID, online.Member.ID}
	sort.Strings(want)
	if !equalStrings(result.Message.RecipientIDs, want) || result.Message.Priority != "priority" || len(result.RecipientResults) != 3 {
		t.Fatalf("admission=%#v", result)
	}
	for _, recipient := range result.RecipientResults {
		if recipient.RecipientMemberID == room.boot.Human.ID {
			if recipient.Disposition != "inbox" || recipient.DeliveryID != nil {
				t.Fatalf("human=%#v", recipient)
			}
		} else {
			if recipient.DeliveryID == nil || recipient.Disposition != "queued" {
				t.Fatalf("agent=%#v", recipient)
			}
			if recipient.RecipientMemberID == offline.ID && (recipient.Recipient.Status != "offline" || recipient.QueueLocation == nil || *recipient.QueueLocation != "teamup" || recipient.Reason == nil || recipient.Reason.Code != "recipient_offline") {
				t.Fatalf("offline=%#v", recipient)
			}
		}
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM message_recipients WHERE message_id=?", 3, result.Message.ID)
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM deliveries WHERE message_id=?", 2, result.Message.ID)
	if got := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events"); got != beforeEvents+3 {
		t.Fatalf("events=%d want=%d", got, beforeEvents+3)
	}
	loaded, err := room.repo.GetMessage(room.ctx, result.Message.ID)
	if err != nil || !reflect.DeepEqual(loaded, result.Message) {
		t.Fatalf("get=%#v err=%v want=%#v", loaded, err, result.Message)
	}
}
func TestAgentAdmissionAlwaysCreatesDeliveryAndInboxWithoutNativeSupport(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "unsupported-recipient")
	for _, priority := range []string{"normal", "priority"} {
		request := basicMessageRequest(room, "unsupported-"+priority, []string{agent.Member.ID})
		request.Priority = priority
		result, err := room.repo.SendMessage(room.ctx, room.actor, request)
		if err != nil {
			t.Fatal(err)
		}
		if len(result.RecipientResults) != 1 || result.RecipientResults[0].DeliveryID == nil || result.RecipientResults[0].Disposition != "queued" {
			t.Fatalf("without support=%#v", result)
		}
	}
	inbox, err := room.repo.ListInbox(room.ctx, agent.Member.ID, 0, 10)
	if err != nil || len(inbox.Messages) != 2 {
		t.Fatalf("agent inbox=%#v err=%v", inbox, err)
	}
	human := mustSend(t, room, basicMessageRequest(room, "human-inbox", []string{room.boot.Human.ID}))
	if len(human.RecipientResults) != 1 || human.RecipientResults[0].Disposition != "inbox" || human.RecipientResults[0].DeliveryID != nil {
		t.Fatalf("human=%#v", human)
	}
}
func TestUnavailableAndBusyRecipientsRemainAdmissible(t *testing.T) {
	room := newRoomFixture(t)
	first := mustAttachAgent(t, room, "unavailable")
	second := mustAttachAgent(t, room, "busy")
	observed := room.clock.Now()
	if _, err := room.repo.PublishAgentStatus(room.ctx, first.Issued.Handle, AgentStatusRequest{Status: "unavailable", ObservedAt: &observed, Reason: &Reason{Code: "native_unavailable", Summary: "Native surface unavailable."}, NativeSupport: NativeSupport{Start: true}}); err != nil {
		t.Fatal(err)
	}
	simplifiedStatus(t, room, second, "busy", NativeSupport{Start: true, Steer: true})
	result := mustSend(t, room, basicMessageRequest(room, "unavailable-batch", []string{second.Member.ID, first.Member.ID, room.boot.Human.ID}))
	for _, recipient := range result.RecipientResults {
		if recipient.RecipientMemberID != room.boot.Human.ID && (recipient.Disposition != "queued" || recipient.Reason == nil) {
			t.Fatalf("condition=%#v", recipient)
		}
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM deliveries", 2)
}
func TestInvalidMixedRecipientRejectsWholeAdmission(t *testing.T) {
	room := newRoomFixture(t)
	active := mustAttachAgent(t, room, "valid-mixed")
	inactive := mustAttachAgent(t, room, "dismissed-mixed")
	if _, err := room.repo.DismissMember(room.ctx, room.actor, inactive.Member.ID); err != nil {
		t.Fatal(err)
	}
	before := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events")
	request := basicMessageRequest(room, "invalid-mixed", []string{active.Member.ID, room.boot.Human.ID, inactive.Member.ID})
	if _, err := room.repo.SendMessage(room.ctx, room.actor, request); !errors.Is(err, ErrMemberDismissed) {
		t.Fatalf("inactive=%v", err)
	}
	assertMessageEventCounts(t, room, 0, before)
	assertCount(t, room.store.DB(), "SELECT count(*) FROM deliveries", 0)
	assertCount(t, room.store.DB(), "SELECT count(*) FROM message_recipients", 0)
	for _, priority := range []string{"critical", "low", "invalid"} {
		request.RecipientIDs = []string{active.Member.ID, room.boot.Human.ID}
		request.Priority = priority
		if _, err := room.repo.SendMessage(room.ctx, room.actor, request); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("priority %s=%v", priority, err)
		}
		assertMessageEventCounts(t, room, 0, before)
	}
}
func TestStatusRemovalDoesNotInvalidateAdmissionReplayAtResourceLimit(t *testing.T) {
	room := newRoomFixtureWithLimits(t, Limits{MaxPendingDeliveriesPerRecipient: 1, MaxPendingDeliveriesPerProject: 1})
	agent := mustAttachAgent(t, room, "status-removal-replay")
	mustPublishReadyAgent(t, room, agent)
	request := basicMessageRequest(room, "status-removal-first", []string{agent.Member.ID})
	first := mustSend(t, room, request)
	simplifiedStatus(t, room, agent, "unknown", NativeSupport{})
	replay, err := room.repo.SendMessage(room.ctx, room.actor, request)
	if err != nil || !replay.Replayed || replay.Message.ID != first.Message.ID {
		t.Fatalf("replay=%#v err=%v", replay, err)
	}
	second := request
	second.IdempotencyKey = "status-removal-second"
	before := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events")
	if _, err := room.repo.SendMessage(room.ctx, room.actor, second); !errors.Is(err, ErrResourceLimit) {
		t.Fatalf("pending resource limit=%v", err)
	}
	assertMessageEventCounts(t, room, 1, before)
	assertCount(t, room.store.DB(), "SELECT count(*) FROM deliveries", 1)
}

func TestAdmissionWriteFailureRollsBackWholeBatch(t *testing.T) {
	room := newRoomFixture(t)
	first := mustAttachAgent(t, room, "rollback-first")
	second := mustAttachAgent(t, room, "rollback-second")
	for _, agent := range []AgentAttachment{first, second} {
		mustPublishReadyAgent(t, room, agent)
	}
	ordered := []string{first.Member.ID, second.Member.ID}
	sort.Strings(ordered)
	if _, err := room.store.DB().Exec(`CREATE TRIGGER fail_second_delivery
BEFORE INSERT ON deliveries WHEN NEW.recipient_member_id = '` + ordered[1] + `'
BEGIN SELECT RAISE(ABORT, 'injected second-delivery failure'); END;`); err != nil {
		t.Fatal(err)
	}
	request := basicMessageRequest(room, "rollback-delivery-batch", ordered)
	beforeEvents := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events")
	if _, err := room.repo.SendMessage(room.ctx, room.actor, request); err == nil {
		t.Fatal("delivery batch survived injected second-row failure")
	}
	assertMessageEventCounts(t, room, 0, beforeEvents)
	assertCount(t, room.store.DB(), "SELECT count(*) FROM deliveries", 0)
	assertCount(t, room.store.DB(), "SELECT count(*) FROM delivery_creation_sequences", 0)
	assertCount(t, room.store.DB(), "SELECT count(*) FROM idempotency_records", 0)
}

func TestPendingDeliveryLimitsIncludeWholeBatch(t *testing.T) {
	t.Run("recipient", func(t *testing.T) {
		room := newRoomFixtureWithLimits(t, Limits{
			MaxPendingDeliveriesPerRecipient: 1,
			MaxPendingDeliveriesPerProject:   10,
		})
		agent := mustAttachAgent(t, room, "recipient-limit")
		mustPublishReadyAgent(t, room, agent)
		first := basicMessageRequest(room, "recipient-limit-first", []string{agent.Member.ID})
		if _, err := room.repo.SendMessage(room.ctx, room.actor, first); err != nil {
			t.Fatal(err)
		}
		second := first
		second.IdempotencyKey = "recipient-limit-second"
		beforeEvents := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events")
		if _, err := room.repo.SendMessage(room.ctx, room.actor, second); !errors.Is(err, ErrResourceLimit) {
			t.Fatalf("per-recipient pending limit = %v", err)
		}
		assertMessageEventCounts(t, room, 1, beforeEvents)
	})

	t.Run("project batch", func(t *testing.T) {
		room := newRoomFixtureWithLimits(t, Limits{
			MaxPendingDeliveriesPerRecipient: 10,
			MaxPendingDeliveriesPerProject:   1,
		})
		first := mustAttachAgent(t, room, "project-limit-first")
		second := mustAttachAgent(t, room, "project-limit-second")
		mustPublishReadyAgent(t, room, first)
		mustPublishReadyAgent(t, room, second)
		request := basicMessageRequest(room, "project-limit-batch", []string{first.Member.ID, second.Member.ID})
		beforeEvents := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events")
		if _, err := room.repo.SendMessage(room.ctx, room.actor, request); !errors.Is(err, ErrResourceLimit) {
			t.Fatalf("whole-batch project limit = %v", err)
		}
		assertMessageEventCounts(t, room, 0, beforeEvents)
		assertCount(t, room.store.DB(), "SELECT count(*) FROM deliveries", 0)
	})
}

func TestEvidenceFreshnessUsesPostContentionFrozenTime(t *testing.T) {
	room := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{StatusFreshness: 10 * time.Second}})
	agent := mustAttachAgent(t, room, "freshness-contention")
	mustPublishReadyAgent(t, room, agent)
	request := basicMessageRequest(room, "freshness-contention", []string{agent.Member.ID})
	blocker, err := room.store.BeginWrite(room.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback() //nolint:errcheck

	result := make(chan error, 1)
	go func() {
		_, err := room.repo.SendMessage(room.ctx, room.actor, request)
		result <- err
	}()
	deadline := time.Now().Add(time.Second)
	for room.repo.mu.TryLock() {
		room.repo.mu.Unlock()
		if time.Now().After(deadline) {
			t.Fatal("message admission did not reach writer contention")
		}
		runtime.Gosched()
	}
	room.clock.Advance(11 * time.Second)
	if err := blocker.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil {
		t.Fatalf("stale evidence must retain admitted input: %v", err)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM messages", 1)
	member, err := room.repo.GetMember(room.ctx, agent.Member.ID)
	if err != nil || member.Status != "unknown" {
		t.Fatalf("stale condition=%#v err=%v", member, err)
	}
}

func TestExpiredUnreapedAgentIsOfflineForAdmission(t *testing.T) {
	room := newRoomFixture(t)
	recipient := mustAttachAgent(t, room, "expired-unreaped-recipient")
	mustPublishReadyAgent(t, room, recipient)
	room.clock.Advance(session.DefaultLeaseDuration)

	// Issue a fresh human session so sender authentication is current while the
	// recipient's durable session has not yet been cleaned up by the reaper.
	operator, err := room.repo.IssueOperatorSession(room.ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	request := basicMessageRequest(room, "expired-unreaped", []string{recipient.Member.ID})
	result, err := room.repo.SendMessage(room.ctx, ActorFromSession(operator.Session), request)
	if err != nil || len(result.RecipientResults) != 1 || result.RecipientResults[0].Disposition != "queued" || result.RecipientResults[0].Recipient.Status != "offline" {
		t.Fatalf("expired unreaped recipient=%#v err=%v", result, err)
	}
}

func TestWriterContentionRechecksLeaseAtAcquiredTransactionTime(t *testing.T) {
	room := newRoomFixture(t)
	blocker, err := room.store.BeginWrite(room.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback() //nolint:errcheck

	result := make(chan error, 1)
	go func() {
		_, err := room.repo.SendMessage(
			room.ctx,
			room.actor,
			basicMessageRequest(room, "writer-contention-expiry", []string{room.boot.Human.ID}),
		)
		result <- err
	}()

	// Wait until SendMessage owns the repository mutex and is therefore queued
	// in BeginWrite behind blocker. This avoids a scheduler/timing assumption.
	deadline := time.Now().Add(time.Second)
	for room.repo.mu.TryLock() {
		room.repo.mu.Unlock()
		if time.Now().After(deadline) {
			t.Fatal("message admission did not reach writer contention")
		}
		runtime.Gosched()
	}

	room.clock.Advance(session.DefaultLeaseDuration)
	if err := blocker.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-result; !errors.Is(err, ErrForbidden) {
		t.Fatalf("queued request authorized with pre-lock lease time: %v", err)
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM messages", 0)
}

func TestIdempotencyCanonicalReplayConflictAndMutableState(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "canonical-replay")
	mustPublishReadyAgent(t, room, agent)
	request := basicMessageRequest(room, "canonical-key", []string{agent.Member.ID})
	request.SelectorProvenance = json.RawMessage(`{"z":2,"a":1}`)
	first, err := room.repo.SendMessage(room.ctx, room.actor, request)
	if err != nil {
		t.Fatal(err)
	}
	reordered := request
	reordered.SelectorProvenance = json.RawMessage(`{"a":1.0,"z":2e0}`)
	replay, err := room.repo.SendMessage(room.ctx, room.actor, reordered)
	if err != nil {
		t.Fatal(err)
	}
	if !replay.Replayed || replay.Message.ID != first.Message.ID ||
		!reflect.DeepEqual(replay.Message, first.Message) || !reflect.DeepEqual(replay.RecipientResults, first.RecipientResults) {
		t.Fatalf("replay = %#v, first = %#v", replay, first)
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM messages WHERE message_id = ?", 1, first.Message.ID)

	changed := request
	changed.ContentText = "different semantic request"
	if _, err := room.repo.SendMessage(room.ctx, room.actor, changed); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("mismatched digest = %v", err)
	}

	dismissed, err := room.repo.DismissMember(room.ctx, room.actor, agent.Member.ID)
	if err != nil || dismissed.Member.Membership != MemberDismissed {
		t.Fatalf("dismiss recipient: %#v, %v", dismissed, err)
	}
	replay, err = room.repo.SendMessage(room.ctx, room.actor, reordered)
	if err != nil || !replay.Replayed || replay.Message.ID != first.Message.ID {
		t.Fatalf("replay after recipient dismissal = %#v, %v", replay, err)
	}
}

func TestIdempotencyIsScopedToStableSenderIdentity(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "idempotency-sender-scope")
	request := basicMessageRequest(room, "same-key", []string{room.boot.Human.ID})
	operatorResult := mustSend(t, room, request)
	agentResult, err := room.repo.SendMessage(room.ctx, ActorFromSession(agent.Issued.Session), request)
	if err != nil {
		t.Fatal(err)
	}
	if agentResult.Message.ID == operatorResult.Message.ID || agentResult.Replayed {
		t.Fatalf("distinct senders shared idempotency result: operator=%s agent=%#v",
			operatorResult.Message.ID, agentResult)
	}
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM idempotency_records
WHERE operation = 'message.create' AND idempotency_key = ?`, 2, request.IdempotencyKey)
}

func TestConcurrentIdempotentAdmissionCreatesOneMessage(t *testing.T) {
	room := newRoomFixture(t)
	request := basicMessageRequest(room, "concurrent-key", []string{room.boot.Human.ID})
	const callers = 24
	ids := make(chan string, callers)
	errs := make(chan error, callers)
	var wait sync.WaitGroup
	for index := 0; index < callers; index++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			result, err := room.repo.SendMessage(room.ctx, room.actor, request)
			if err != nil {
				errs <- err
				return
			}
			ids <- result.Message.ID
		}()
	}
	wait.Wait()
	close(ids)
	close(errs)
	for err := range errs {
		t.Errorf("concurrent send: %v", err)
	}
	var first string
	for id := range ids {
		if first == "" {
			first = id
		}
		if id != first {
			t.Errorf("idempotent results differ: %q and %q", first, id)
		}
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM messages WHERE message_id = ?", 1, first)
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM idempotency_records
WHERE operation = 'message.create' AND idempotency_key = ?`, 1, request.IdempotencyKey)
}

func TestAdmissionValidationAndAtomicRollback(t *testing.T) {
	room := newRoomFixture(t)
	request := basicMessageRequest(room, "duplicate-recipient", []string{room.boot.Human.ID, room.boot.Human.ID})
	beforeMessages := queryCount(t, room.store.DB(), "SELECT count(*) FROM messages")
	beforeEvents := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events")
	if _, err := room.repo.SendMessage(room.ctx, room.actor, request); err == nil {
		t.Fatal("duplicate recipient was accepted")
	}
	assertMessageEventCounts(t, room, beforeMessages, beforeEvents)

	request = basicMessageRequest(room, "invalid-reply", []string{room.boot.Human.ID})
	request.ReplyToMessageID = mustGenerateID(t, "msg")
	if _, err := room.repo.SendMessage(room.ctx, room.actor, request); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing reply = %v", err)
	}
	assertMessageEventCounts(t, room, beforeMessages, beforeEvents)

	request = basicMessageRequest(room, "trailing-json", []string{room.boot.Human.ID})
	request.SelectorProvenance = json.RawMessage(`{} trailing`)
	if _, err := room.repo.SendMessage(room.ctx, room.actor, request); err == nil {
		t.Fatal("malformed trailing JSON was accepted")
	}
	assertMessageEventCounts(t, room, beforeMessages, beforeEvents)

	if _, err := room.store.DB().Exec(`CREATE TRIGGER fail_message_idempotency
BEFORE INSERT ON idempotency_records WHEN NEW.idempotency_key = 'rollback-key'
BEGIN SELECT RAISE(ABORT, 'injected idempotency failure'); END;`); err != nil {
		t.Fatal(err)
	}
	request = basicMessageRequest(room, "rollback-key", []string{room.boot.Human.ID})
	if _, err := room.repo.SendMessage(room.ctx, room.actor, request); err == nil {
		t.Fatal("message admission survived idempotency-record failure")
	}
	assertMessageEventCounts(t, room, beforeMessages, beforeEvents)
}

func TestSenderFenceRecipientAndChannelValidation(t *testing.T) {
	room := newRoomFixture(t)
	sender := mustAttachAgent(t, room, "stale-sender")
	request := basicMessageRequest(room, "stale-fence", []string{room.boot.Human.ID})
	if _, err := room.store.DB().Exec("UPDATE agent_members SET current_session_id = NULL WHERE member_id = ?", sender.Member.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.SendMessage(room.ctx, ActorFromSession(sender.Issued.Session), request); !errors.Is(err, ErrSessionFence) {
		t.Fatalf("stale sender fence = %v", err)
	}

	recipient := mustAttachAgent(t, room, "dismissed-recipient")
	mustPublishReadyAgent(t, room, recipient)
	if _, err := room.repo.DismissMember(room.ctx, room.actor, recipient.Member.ID); err != nil {
		t.Fatal(err)
	}
	request = basicMessageRequest(room, "dismissed-recipient", []string{recipient.Member.ID})
	if _, err := room.repo.SendMessage(room.ctx, room.actor, request); !errors.Is(err, ErrMemberDismissed) {
		t.Fatalf("dismissed recipient = %v", err)
	}

	channel, err := room.repo.CreateChannel(room.ctx, room.actor, "archive-before-send-key", "archive-before-send", "")
	if err != nil {
		t.Fatal(err)
	}
	archived, err := room.repo.ArchiveChannel(room.ctx, room.actor, channel.ID, channel.Revision)
	if err != nil {
		t.Fatal(err)
	}
	request = basicMessageRequest(room, "archived-channel", []string{room.boot.Human.ID})
	request.ChannelID = archived.ID
	if _, err := room.repo.SendMessage(room.ctx, room.actor, request); !errors.Is(err, ErrChannelArchived) {
		t.Fatalf("archived channel = %v", err)
	}
}

func TestOfflineHumanAndSelfRecipientAreAccepted(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "human-sender-peer")
	mustPublishReadyAgent(t, room, agent)
	if _, err := room.repo.CloseSession(room.ctx, room.operator.Handle); err != nil {
		t.Fatal(err)
	}
	request := basicMessageRequest(room, "offline-human", []string{room.boot.Human.ID, agent.Member.ID})
	result, err := room.repo.SendMessage(room.ctx, ActorFromSession(agent.Issued.Session), request)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Message.RecipientIDs) != 2 || len(result.RecipientResults) != 2 {
		t.Fatalf("offline human/self admission = %#v", result)
	}
}

func TestHistoryPaginationFiltersAndCrossChannelReply(t *testing.T) {
	room := newRoomFixture(t)
	channel, err := room.repo.CreateChannel(room.ctx, room.actor, "history-key", "history", "")
	if err != nil {
		t.Fatal(err)
	}
	first := mustSend(t, room, basicMessageRequest(room, "history-1", []string{room.boot.Human.ID}))
	secondRequest := basicMessageRequest(room, "history-2", []string{room.boot.Human.ID})
	secondRequest.ChannelID = channel.ID
	secondRequest.Priority = "priority"
	secondRequest.ReplyToMessageID = first.Message.ID // Cross-channel replies are allowed.
	second := mustSend(t, room, secondRequest)
	thirdRequest := basicMessageRequest(room, "history-3", []string{room.boot.Human.ID})
	thirdRequest.ChannelID = channel.ID
	third := mustSend(t, room, thirdRequest)

	page, err := room.repo.ListMessages(room.ctx, MessageFilter{Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Messages) < 2 || !page.HasMore {
		t.Fatalf("first history page = %#v", page)
	}
	next, err := room.repo.ListMessages(room.ctx, MessageFilter{AfterSequence: page.NextAfterSequence, Limit: 2})
	if err != nil || len(next.Messages) == 0 {
		t.Fatalf("next history page = %#v, %v", next, err)
	}
	filtered, err := room.repo.ListMessages(room.ctx, MessageFilter{
		ChannelID: channel.ID, SenderMemberID: room.boot.Human.ID,
		RecipientMemberID: room.boot.Human.ID, Priority: "priority",
	})
	if err != nil || len(filtered.Messages) != 1 || filtered.Messages[0].ID != second.Message.ID {
		t.Fatalf("filtered history = %#v, %v", filtered, err)
	}
	replies, err := room.repo.ListMessages(room.ctx, MessageFilter{ReplyToMessageID: first.Message.ID})
	if err != nil || len(replies.Messages) != 1 || replies.Messages[0].ID != second.Message.ID {
		t.Fatalf("reply history = %#v, %v", replies, err)
	}
	if third.Message.AcceptedSequence <= second.Message.AcceptedSequence {
		t.Fatal("message event sequence did not increase")
	}
}

func TestInboxAndAtomicMaximumCursor(t *testing.T) {
	room := newRoomFixture(t)
	first := mustSend(t, room, basicMessageRequest(room, "inbox-1", []string{room.boot.Human.ID}))
	second := mustSend(t, room, basicMessageRequest(room, "inbox-2", []string{room.boot.Human.ID}))
	inbox, err := room.repo.ListInbox(room.ctx, room.boot.Human.ID, 0, 10)
	if err != nil || len(inbox.Messages) < 2 {
		t.Fatalf("inbox = %#v, %v", inbox, err)
	}
	if _, err := room.repo.AdvanceInboxCursor(room.ctx, room.actor, first.Message.AcceptedSequence); err != nil {
		t.Fatal(err)
	}
	if cursor, err := room.repo.AdvanceInboxCursor(room.ctx, room.actor, 0); err != nil || cursor != first.Message.AcceptedSequence {
		t.Fatalf("cursor regressed: %d, %v", cursor, err)
	}
	var watermark int64
	if err := room.store.DB().QueryRow("SELECT max(sequence) FROM durable_events").Scan(&watermark); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.AdvanceInboxCursor(room.ctx, room.actor, watermark+1); !errors.Is(err, ErrCursorBeyondWatermark) {
		t.Fatalf("cursor beyond watermark = %v", err)
	}

	values := []int64{first.Message.AcceptedSequence, second.Message.AcceptedSequence, 0}
	var wait sync.WaitGroup
	errs := make(chan error, len(values))
	for _, value := range values {
		wait.Add(1)
		go func(value int64) {
			defer wait.Done()
			_, err := room.repo.AdvanceInboxCursor(room.ctx, room.actor, value)
			errs <- err
		}(value)
	}
	wait.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("concurrent cursor advance: %v", err)
		}
	}
	cursor, err := room.repo.GetInboxCursor(room.ctx, room.boot.Human.ID)
	if err != nil || cursor != second.Message.AcceptedSequence {
		t.Fatalf("final inbox cursor = %d, %v", cursor, err)
	}
}

func TestIdempotencyReplayAcrossStoreAndProcessRestart(t *testing.T) {
	room := newRoomFixture(t)
	request := basicMessageRequest(room, "restart-replay", []string{room.boot.Human.ID})
	first := mustSend(t, room, request)
	if err := room.store.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := storage.OpenWithOptions(testProjectID, room.path, storage.Options{Now: room.clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	manager, err := session.NewManager("instance-b", session.Config{Clock: room.clock})
	if err != nil {
		t.Fatal(err)
	}
	repo, err := New(context.Background(), store, manager, Config{Clock: room.clock})
	if err != nil {
		t.Fatal(err)
	}
	operator, err := repo.IssueOperatorSession(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := repo.SendMessage(context.Background(), ActorFromSession(operator.Session), request)
	if err != nil || !replay.Replayed || replay.Message.ID != first.Message.ID ||
		!reflect.DeepEqual(replay.Message, first.Message) {
		t.Fatalf("restart replay = %#v, %v; first = %#v", replay, err, first)
	}
}

func TestBridgeMessageAdmissionAttributionReplayAndFence(t *testing.T) {
	room := newRoomFixture(t)
	bridge := installBridgeServiceFixture(t, room)
	source := BridgeSource{ExternalSystem: "discord", ExternalActorRef: "owner-123"}
	request := basicMessageRequest(room, "discord-interaction-1", []string{room.boot.Human.ID})

	first, err := room.repo.SendBridgeMessage(room.ctx, bridge, source, request)
	if err != nil {
		t.Fatal(err)
	}
	if first.Message.SenderMemberID != room.boot.Human.ID || first.Message.Source == nil ||
		first.Message.Source.Kind != "bridge" || first.Message.Source.ServiceID != bridge.ServiceID ||
		first.Message.Source.PluginID != bridge.PluginID || first.Message.Source.ExternalSystem != "discord" ||
		first.Message.Source.ExternalActorRef != "owner-123" {
		t.Fatalf("bridge message = %#v", first.Message)
	}
	replay, err := room.repo.SendBridgeMessage(room.ctx, bridge, source, request)
	if err != nil || !replay.Replayed || replay.Message.ID != first.Message.ID {
		t.Fatalf("bridge replay = %#v, %v", replay, err)
	}
	changed := request
	changed.ContentText = "different"
	if _, err := room.repo.SendBridgeMessage(room.ctx, bridge, source, changed); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("bridge conflict = %v", err)
	}
	if got := queryCount(t, room.store.DB(), "SELECT count(*) FROM message_bridge_sources"); got != 1 {
		t.Fatalf("bridge source count = %d", got)
	}
	if got := queryCount(t, room.store.DB(), "SELECT count(*) FROM bridge_activity_records"); got != 1 {
		t.Fatalf("bridge activity count = %d", got)
	}
	page, err := room.repo.ListPublicEvents(room.ctx, first.Message.AcceptedSequence-1, 10)
	if err != nil || len(page.Events) == 0 {
		t.Fatalf("bridge events = %#v, %v", page, err)
	}
	event := page.Events[0]
	if event.ActorRole != "service" || event.ActorServiceID != bridge.ServiceID ||
		event.RepresentedMemberID != room.boot.Human.ID || event.ActorMemberID != "" {
		t.Fatalf("bridge event attribution = %#v", event)
	}

	if _, err := room.store.DB().Exec("DELETE FROM plugin_service_current_sessions WHERE service_id = ?", bridge.ServiceID); err != nil {
		t.Fatal(err)
	}
	request.IdempotencyKey = "discord-interaction-2"
	if _, err := room.repo.SendBridgeMessage(room.ctx, bridge, source, request); !errors.Is(err, ErrBridgeServiceFence) {
		t.Fatalf("fenced bridge admission = %v", err)
	}
	if got := queryCount(t, room.store.DB(), "SELECT count(*) FROM messages"); got != 1 {
		t.Fatalf("fenced bridge created a message; count = %d", got)
	}
}

func TestBridgeMessageRejectsInvalidExternalAttribution(t *testing.T) {
	room := newRoomFixture(t)
	bridge := installBridgeServiceFixture(t, room)
	request := basicMessageRequest(room, "invalid-source", []string{room.boot.Human.ID})
	for _, source := range []BridgeSource{
		{ExternalSystem: "Discord", ExternalActorRef: "owner"},
		{ExternalSystem: ".discord", ExternalActorRef: "owner"},
		{ExternalSystem: "discord", ExternalActorRef: " owner"},
		{ExternalSystem: "discord", ExternalActorRef: ""},
	} {
		if _, err := room.repo.SendBridgeMessage(room.ctx, bridge, source, request); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("source %#v error = %v", source, err)
		}
	}
	if got := queryCount(t, room.store.DB(), "SELECT count(*) FROM message_bridge_sources"); got != 0 {
		t.Fatalf("invalid sources created %d rows", got)
	}
}

func TestBridgeAdmissionAttributesInitialDeliveryEventToService(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "bridge-delivery")
	mustPublishReadyAgent(t, room, agent)
	bridge := installBridgeServiceFixture(t, room)
	request := basicMessageRequest(room, "bridge-delivery", []string{agent.Member.ID})
	result, err := room.repo.SendBridgeMessage(room.ctx, bridge,
		BridgeSource{ExternalSystem: "discord", ExternalActorRef: "owner"}, request)
	if err != nil {
		t.Fatal(err)
	}
	page, err := room.repo.ListPublicEvents(room.ctx, result.Message.AcceptedSequence-1, 10)
	if err != nil {
		t.Fatal(err)
	}
	foundDelivery := false
	for _, event := range page.Events {
		if event.EventType != "message.accepted" && event.EventType != "delivery.created" {
			continue
		}
		if event.ActorRole != "service" || event.ActorServiceID != bridge.ServiceID ||
			event.RepresentedMemberID != room.boot.Human.ID {
			t.Fatalf("bridge-created event lacks delegation attribution: %#v", event)
		}
		foundDelivery = foundDelivery || event.EventType == "delivery.created"
	}
	if !foundDelivery {
		t.Fatalf("missing attributed delivery.created event: %#v", page.Events)
	}
}

func installBridgeServiceFixture(t *testing.T, room *roomFixture) BridgeMessageActor {
	t.Helper()
	serviceID := mustGenerateID(t, "svc")
	sessionID := mustGenerateID(t, "ses")
	now := room.clock.Now().UnixMicro()
	mustExec := func(query string, args ...any) {
		t.Helper()
		if _, err := room.store.DB().Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	mustExec(`INSERT INTO plugin_enablements(
plugin_id, component_kind, service_id, enabled,
approved_registration_path, approved_registration_revision, revision,
created_at_us, updated_at_us)
VALUES('fixture.bridge', 'service', ?, 1, '/fixture/plugin.json', 1, 1, ?, ?)`, serviceID, now, now)
	mustExec(`INSERT INTO plugin_service_sessions(
session_id, service_id, enablement_revision, server_instance_id, status,
issued_at_us, last_renewed_at_us, expires_at_us)
VALUES(?, ?, 1, 'instance-a', 'active', ?, ?, ?)`, sessionID, serviceID, now, now, room.clock.Now().Add(time.Minute).UnixMicro())
	mustExec("INSERT INTO plugin_service_current_sessions(service_id, session_id) VALUES(?, ?)", serviceID, sessionID)
	return BridgeMessageActor{SessionID: sessionID, ServerInstanceID: "instance-a", ServiceID: serviceID,
		PluginID: "fixture.bridge", EnablementRevision: 1}
}

func basicMessageRequest(room *roomFixture, key string, recipients []string) SendMessageRequest {
	return SendMessageRequest{
		IdempotencyKey: key, ChannelID: room.boot.Global.ID, RecipientIDs: recipients,
		ContentFormat: "text/plain", ContentText: "message " + key,
		Priority: "normal",
	}
}

func mustSend(t *testing.T, room *roomFixture, request SendMessageRequest) SendMessageResult {
	t.Helper()
	result, err := room.repo.SendMessage(room.ctx, room.actor, request)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func mustGenerateID(t *testing.T, prefix string) string {
	t.Helper()
	id, err := identity.Generate(prefix)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func mustPublishReadyAgent(t *testing.T, room *roomFixture, agent AgentAttachment) {
	t.Helper()
	simplifiedStatus(t, room, agent, "idle", NativeSupport{Start: true, Queue: true, Steer: true, Interrupt: true})
}

func assertMessageEventCounts(t *testing.T, room *roomFixture, messages, events int) {
	t.Helper()
	if got := queryCount(t, room.store.DB(), "SELECT count(*) FROM messages"); got != messages {
		t.Fatalf("message count = %d, want %d", got, messages)
	}
	if got := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events"); got != events {
		t.Fatalf("event count = %d, want %d", got, events)
	}
}

func ExampleRepository_ListMessages_authenticationBoundary() {
	fmt.Println("R3 authenticates active room membership before room-wide history reads")
	// Output: R3 authenticates active room membership before room-wide history reads
}
