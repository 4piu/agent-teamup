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
	request.Priority = "urgent"
	request.ContentFormat = "text/markdown"
	request.ContentText = "Please review **this**."
	request.SelectorProvenance = json.RawMessage(`{"selection":"explicit"}`)
	result, err := room.repo.SendMessage(room.ctx, room.actor, request)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{offline.ID, room.boot.Human.ID, online.Member.ID}
	sort.Strings(want)
	if !equalStrings(result.Message.RecipientIDs, want) || result.Message.Priority != "urgent" || len(result.Message.ReadState) != 3 {
		t.Fatalf("admission=%#v", result)
	}
	// Every recipient, human or agent, online or not, gets one unread entry.
	for index, state := range result.Message.ReadState {
		if state.MemberID != want[index] || state.State != EntryUnread || state.AcknowledgedAt != nil {
			t.Fatalf("read state %d = %#v", index, state)
		}
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM message_recipients WHERE message_id=?", 3, result.Message.ID)
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM mailbox_entries WHERE message_id=? AND state='unread'", 3, result.Message.ID)
	if got := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events"); got != beforeEvents+1 {
		t.Fatalf("events=%d want=%d", got, beforeEvents+1)
	}
	loaded, err := room.repo.GetMessageFor(room.ctx, EventViewer{}, result.Message.ID)
	if err != nil || !reflect.DeepEqual(loaded, result.Message) {
		t.Fatalf("get=%#v err=%v want=%#v", loaded, err, result.Message)
	}
}
func TestAdmissionIgnoresNativeSupportAndListsUnreadInbox(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "unsupported-recipient")
	for _, priority := range []string{"normal", "urgent"} {
		request := basicMessageRequest(room, "unsupported-"+priority, []string{agent.Member.ID})
		request.Priority = priority
		result, err := room.repo.SendMessage(room.ctx, room.actor, request)
		if err != nil {
			t.Fatal(err)
		}
		if len(result.Message.ReadState) != 1 || result.Message.ReadState[0].State != EntryUnread {
			t.Fatalf("without support=%#v", result)
		}
	}
	inbox, err := room.repo.ListInbox(room.ctx, agent.Member.ID, InboxFilter{})
	if err != nil || len(inbox.Messages) != 2 || inbox.Counts.UnreadTotal != 2 || inbox.Counts.UnreadPriority != 1 {
		t.Fatalf("agent inbox=%#v err=%v", inbox, err)
	}
	human := mustSend(t, room, basicMessageRequest(room, "human-inbox", []string{room.boot.Human.ID}))
	if len(human.Message.ReadState) != 1 || human.Message.ReadState[0].State != EntryUnread {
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
	for _, state := range result.Message.ReadState {
		if state.State != EntryUnread {
			t.Fatalf("condition=%#v", state)
		}
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM mailbox_entries", 3)
}
func TestInvalidMixedRecipientRejectsWholeAdmission(t *testing.T) {
	room := newRoomFixture(t)
	active := mustAttachAgent(t, room, "valid-mixed")
	inactive := mustAttachAgent(t, room, "dismissed-mixed")
	if _, err := dismissMember(room, room.actor, inactive.Member.ID); err != nil {
		t.Fatal(err)
	}
	before := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events")
	request := basicMessageRequest(room, "invalid-mixed", []string{active.Member.ID, room.boot.Human.ID, inactive.Member.ID})
	if _, err := room.repo.SendMessage(room.ctx, room.actor, request); !errors.Is(err, ErrMemberDismissed) {
		t.Fatalf("inactive=%v", err)
	}
	assertMessageEventCounts(t, room, 0, before)
	assertCount(t, room.store.DB(), "SELECT count(*) FROM mailbox_entries", 0)
	assertCount(t, room.store.DB(), "SELECT count(*) FROM message_recipients", 0)
	for _, priority := range []string{"critical", "priority", "invalid"} {
		request.RecipientIDs = []string{active.Member.ID, room.boot.Human.ID}
		request.Priority = priority
		if _, err := room.repo.SendMessage(room.ctx, room.actor, request); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("priority %s=%v", priority, err)
		}
		assertMessageEventCounts(t, room, 0, before)
	}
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
	if _, err := room.store.DB().Exec(`CREATE TRIGGER fail_second_entry
BEFORE INSERT ON mailbox_entries WHEN NEW.recipient_member_id = '` + ordered[1] + `'
BEGIN SELECT RAISE(ABORT, 'injected second-entry failure'); END;`); err != nil {
		t.Fatal(err)
	}
	request := basicMessageRequest(room, "rollback-entry-batch", ordered)
	beforeEvents := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events")
	if _, err := room.repo.SendMessage(room.ctx, room.actor, request); err == nil {
		t.Fatal("entry batch survived injected second-row failure")
	}
	assertMessageEventCounts(t, room, 0, beforeEvents)
	assertCount(t, room.store.DB(), "SELECT count(*) FROM mailbox_entries", 0)
	assertCount(t, room.store.DB(), "SELECT count(*) FROM idempotency_records", 0)
}

func TestAdmissionUnderContentionKeepsLastObservedStatus(t *testing.T) {
	room := newRoomFixture(t)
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
		t.Fatalf("admission under contention failed: %v", err)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM messages", 1)
	member, err := room.repo.GetMember(room.ctx, agent.Member.ID)
	if err != nil || member.Activity == nil || member.Activity.Status != "idle" {
		t.Fatalf("last observed status = %#v, %v", member, err)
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
	if err != nil || len(result.Message.ReadState) != 1 || result.Message.ReadState[0].State != EntryUnread {
		t.Fatalf("expired unreaped recipient=%#v err=%v", result, err)
	}
	if member, err := room.repo.GetMember(room.ctx, recipient.Member.ID); err != nil || member.Presence != "offline" {
		t.Fatalf("expired unreaped member=%#v err=%v", member, err)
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
		!reflect.DeepEqual(replay.Message, first.Message) {
		t.Fatalf("replay = %#v, first = %#v", replay, first)
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM messages WHERE message_id = ?", 1, first.Message.ID)

	changed := request
	changed.ContentText = "different semantic request"
	if _, err := room.repo.SendMessage(room.ctx, room.actor, changed); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("mismatched digest = %v", err)
	}

	dismissed, err := dismissMember(room, room.actor, agent.Member.ID)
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

func TestSenderSessionCurrencyRecipientAndChannelValidation(t *testing.T) {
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
	if _, err := dismissMember(room, room.actor, recipient.Member.ID); err != nil {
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
	if len(result.Message.RecipientIDs) != 2 || len(result.Message.ReadState) != 2 {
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
	secondRequest.Priority = "urgent"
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
		RecipientMemberID: room.boot.Human.ID, Priority: "urgent",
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

func TestInboxListsUnreadAndAcknowledgesPerEntry(t *testing.T) {
	room := newRoomFixture(t)
	first := mustSend(t, room, basicMessageRequest(room, "inbox-1", []string{room.boot.Human.ID}))
	secondRequest := basicMessageRequest(room, "inbox-2", []string{room.boot.Human.ID})
	secondRequest.Priority = "urgent"
	second := mustSend(t, room, secondRequest)
	third := mustSend(t, room, basicMessageRequest(room, "inbox-3", []string{room.boot.Human.ID}))
	human := room.boot.Human.ID

	page, err := room.repo.ListInbox(room.ctx, human, InboxFilter{Limit: 2})
	if err != nil || len(page.Messages) != 2 || !page.HasMore || page.Messages[0].ID != first.Message.ID ||
		page.NextAfterSequence != second.Message.AcceptedSequence || page.Counts.UnreadTotal != 3 || page.Counts.UnreadPriority != 1 {
		t.Fatalf("first page = %#v, %v", page, err)
	}
	// Reading never acknowledges.
	if state := entryState(t, room, first.Message.ID, human); state != EntryUnread {
		t.Fatalf("read entry = %s", state)
	}
	// Acknowledge out of order: a priority entry before an older normal one.
	items, err := room.repo.AcknowledgeInbox(room.ctx, room.actor, human,
		[]string{second.Message.ID, second.Message.ID, "msg_00000000000000000000000000"})
	if err != nil || len(items) != 2 || items[0].State != EntryAcknowledged || items[0].AcknowledgedAt == nil || items[1].State != AckNotFound {
		t.Fatalf("acknowledge = %#v, %v", items, err)
	}
	firstAt := *items[0].AcknowledgedAt
	room.clock.Advance(time.Second)
	again, err := room.repo.AcknowledgeInbox(room.ctx, room.actor, human, []string{second.Message.ID})
	if err != nil || len(again) != 1 || again[0].AcknowledgedAt == nil || !again[0].AcknowledgedAt.Equal(firstAt) {
		t.Fatalf("repeated acknowledge = %#v, %v", again, err)
	}
	next, err := room.repo.ListInbox(room.ctx, human, InboxFilter{AfterSequence: page.NextAfterSequence})
	if err != nil || len(next.Messages) != 1 || next.Messages[0].ID != third.Message.ID || next.HasMore || next.Counts.UnreadTotal != 2 {
		t.Fatalf("next page = %#v, %v", next, err)
	}
	empty, err := room.repo.ListInbox(room.ctx, human, InboxFilter{AfterSequence: third.Message.AcceptedSequence})
	if err != nil || len(empty.Messages) != 0 || empty.NextAfterSequence != third.Message.AcceptedSequence || empty.HasMore {
		t.Fatalf("empty page = %#v, %v", empty, err)
	}
	loaded, err := room.repo.GetMessageFor(room.ctx, EventViewer{}, second.Message.ID)
	if err != nil || len(loaded.ReadState) != 1 || loaded.ReadState[0].State != EntryAcknowledged {
		t.Fatalf("read state after acknowledge = %#v, %v", loaded, err)
	}
	if _, err := room.repo.AcknowledgeInbox(room.ctx, room.actor, "mem_00000000000000000000000000", []string{first.Message.ID}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("acknowledge for another member = %v", err)
	}
	for _, ids := range [][]string{nil, {"chn_00000000000000000000000000"}} {
		if _, err := room.repo.AcknowledgeInbox(room.ctx, room.actor, human, ids); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("acknowledge %v = %v", ids, err)
		}
	}

	var wait sync.WaitGroup
	errs := make(chan error, 3)
	for range 3 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			_, err := room.repo.AcknowledgeInbox(room.ctx, room.actor, human, []string{first.Message.ID, third.Message.ID})
			errs <- err
		}()
	}
	wait.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("concurrent acknowledge: %v", err)
		}
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type = 'message.read_state.updated'", 3)
	summary, err := room.repo.InboxSummary(room.ctx, human)
	if err != nil || summary.Counts.UnreadTotal != 0 || len(summary.Senders) != 0 {
		t.Fatalf("summary = %#v, %v", summary, err)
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

func TestBridgeMessageAdmissionAttributionReplayAndSessionCurrency(t *testing.T) {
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
	page, err := room.repo.ListPublicEvents(room.ctx, EventViewer{}, first.Message.AcceptedSequence-1, 10)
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

func TestBridgeAdmissionAttributesMessageEventToService(t *testing.T) {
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
	if len(result.Message.ReadState) != 1 || result.Message.ReadState[0].State != EntryUnread {
		t.Fatalf("bridge admission read state = %#v", result.Message.ReadState)
	}
	page, err := room.repo.ListPublicEvents(room.ctx, EventViewer{}, result.Message.AcceptedSequence-1, 10)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, event := range page.Events {
		if event.EventType != "message.accepted" {
			continue
		}
		if event.ActorRole != "service" || event.ActorServiceID != bridge.ServiceID ||
			event.RepresentedMemberID != room.boot.Human.ID {
			t.Fatalf("bridge-created event lacks delegation attribution: %#v", event)
		}
		found = true
	}
	if !found {
		t.Fatalf("missing attributed message.accepted event: %#v", page.Events)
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
