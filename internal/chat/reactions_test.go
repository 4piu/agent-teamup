package chat

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/emoji"
)

const (
	thumbsUp = "\U0001F44D"
	check    = "✅"
	eyes     = "\U0001F440"
)

func react(t *testing.T, room *roomFixture, actor Actor, operation, messageID, value, key string) ReactionReceipt {
	t.Helper()
	request := ReactionRequest{MessageID: messageID, Emoji: value, IdempotencyKey: key}
	var receipt ReactionReceipt
	var err error
	if operation == ReactionAdd {
		receipt, err = room.repo.AddReaction(room.ctx, actor, request)
	} else {
		receipt, err = room.repo.RemoveReaction(room.ctx, actor, request)
	}
	if err != nil {
		t.Fatalf("%s %q with %s: %v", operation, value, key, err)
	}
	return receipt
}

func reactionMessage(t *testing.T, room *roomFixture, key string) string {
	t.Helper()
	return mustSend(t, room, basicMessageRequest(room, key, []string{room.boot.Human.ID})).Message.ID
}

func messageReactions(t *testing.T, room *roomFixture, viewer, messageID string) MessageReactions {
	t.Helper()
	message, err := room.repo.GetMessageFor(room.ctx, EventViewer{MemberID: viewer}, messageID)
	if err != nil {
		t.Fatal(err)
	}
	return message.Reactions
}

// Every row of the state table: absent/present by add/remove, with exactly
// one event per change and none for a no-op.
func TestReactionStateTable(t *testing.T) {
	room := newRoomFixture(t)
	id := reactionMessage(t, room, "state-table")
	events := func() int {
		return queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type = 'message.reactions.updated'")
	}
	added := react(t, room, room.actor, ReactionAdd, id, thumbsUp, "add-1")
	if !added.Changed || added.ReactionsSequence == 0 || added.Replayed || events() != 1 {
		t.Fatalf("absent + add = %+v, events %d", added, events())
	}
	again := react(t, room, room.actor, ReactionAdd, id, thumbsUp, "add-2")
	if again.Changed || again.ReactionsSequence != added.ReactionsSequence || events() != 1 {
		t.Fatalf("present + add = %+v, events %d", again, events())
	}
	removed := react(t, room, room.actor, ReactionRemove, id, thumbsUp, "remove-1")
	if !removed.Changed || removed.ReactionsSequence <= added.ReactionsSequence || events() != 2 {
		t.Fatalf("present + remove = %+v, events %d", removed, events())
	}
	missing := react(t, room, room.actor, ReactionRemove, id, thumbsUp, "remove-2")
	if missing.Changed || missing.ReactionsSequence != removed.ReactionsSequence || events() != 2 {
		t.Fatalf("absent + remove = %+v, events %d", missing, events())
	}
	// Add then remove leaves no items and the removal's sequence, never 0.
	if reactions := messageReactions(t, room, room.boot.Human.ID, id); len(reactions.Items) != 0 ||
		reactions.Sequence != removed.ReactionsSequence || reactions.MoreEmoji != 0 || reactions.NextCursor != "" {
		t.Fatalf("after add and remove: %+v", reactions)
	}
	// A no-op on a message that never had a reaction reports sequence 0.
	other := reactionMessage(t, room, "never-reacted")
	if receipt := react(t, room, room.actor, ReactionRemove, other, thumbsUp, "remove-never"); receipt.Changed || receipt.ReactionsSequence != 0 {
		t.Fatalf("remove on an unreacted message = %+v", receipt)
	}
}

func TestReactionConcurrentRequestsSerialize(t *testing.T) {
	room := newRoomFixture(t)
	for _, test := range []struct {
		name   string
		second string
	}{{"add/add", ReactionAdd}, {"add/remove", ReactionRemove}} {
		t.Run(test.name, func(t *testing.T) {
			id := reactionMessage(t, room, "concurrent-"+test.second)
			receipts := make([]ReactionReceipt, 2)
			errs := make([]error, 2)
			var wait sync.WaitGroup
			for index, operation := range []string{ReactionAdd, test.second} {
				wait.Add(1)
				go func() {
					defer wait.Done()
					request := ReactionRequest{MessageID: id, Emoji: thumbsUp, IdempotencyKey: fmt.Sprintf("concurrent-%s-%d", test.second, index)}
					if operation == ReactionAdd {
						receipts[index], errs[index] = room.repo.AddReaction(room.ctx, room.actor, request)
					} else {
						receipts[index], errs[index] = room.repo.RemoveReaction(room.ctx, room.actor, request)
					}
				}()
			}
			wait.Wait()
			if errs[0] != nil || errs[1] != nil {
				t.Fatal(errs)
			}
			changes := 0
			for _, receipt := range receipts {
				if receipt.Changed {
					changes++
				}
			}
			present := queryCount(t, room.store.DB(), "SELECT count(*) FROM message_reactions WHERE message_id = '"+id+"'")
			events := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type = 'message.reactions.updated' AND affected_entity_id = '"+id+"'")
			switch test.second {
			case ReactionAdd:
				// One add changed; the other found it present.
				if changes != 1 || present != 1 || events != 1 {
					t.Fatalf("add/add: receipts %+v, present %d, events %d", receipts, present, events)
				}
			default:
				// Either order is a valid serialization; the state matches it.
				if (present == 1) != (changes == 1) || events != changes {
					t.Fatalf("add/remove: receipts %+v, present %d, events %d", receipts, present, events)
				}
			}
		})
	}
}

// A replay returns the original receipt, even after the state moved on, and
// never applies the request again.
func TestReactionReplayReturnsTheOriginalReceipt(t *testing.T) {
	room := newRoomFixture(t)
	id := reactionMessage(t, room, "replay")
	added := react(t, room, room.actor, ReactionAdd, id, thumbsUp, "replay-add")
	noop := react(t, room, room.actor, ReactionAdd, id, thumbsUp, "replay-noop")
	removed := react(t, room, room.actor, ReactionRemove, id, thumbsUp, "replay-remove")

	replayed := react(t, room, room.actor, ReactionAdd, id, thumbsUp, "replay-add")
	if !replayed.Replayed || !replayed.Changed || replayed.ReactionsSequence != added.ReactionsSequence {
		t.Fatalf("replayed add = %+v, original %+v", replayed, added)
	}
	if reactions := messageReactions(t, room, "", id); len(reactions.Items) != 0 || reactions.Sequence != removed.ReactionsSequence {
		t.Fatalf("replaying an old add re-added it: %+v", reactions)
	}
	// A no-op replay keeps its own original sequence after later changes.
	if again := react(t, room, room.actor, ReactionAdd, id, thumbsUp, "replay-noop"); !again.Replayed || again.Changed ||
		again.ReactionsSequence != noop.ReactionsSequence {
		t.Fatalf("replayed no-op = %+v, original %+v", again, noop)
	}
	// The same key with a different request is a conflict.
	for _, request := range []ReactionRequest{
		{MessageID: id, Emoji: check, IdempotencyKey: "replay-add"},
		{MessageID: reactionMessage(t, room, "replay-other"), Emoji: thumbsUp, IdempotencyKey: "replay-add"},
	} {
		if _, err := room.repo.AddReaction(room.ctx, room.actor, request); !errors.Is(err, ErrIdempotencyConflict) {
			t.Fatalf("digest conflict = %v", err)
		}
	}
	// Add and remove keep separate ledgers, as their operations differ.
	if receipt := react(t, room, room.actor, ReactionRemove, id, thumbsUp, "replay-add"); receipt.Replayed || receipt.Changed {
		t.Fatalf("remove with an add's key = %+v", receipt)
	}
}

func TestReactionEmojiValidation(t *testing.T) {
	room := newRoomFixture(t)
	id := reactionMessage(t, room, "emoji")
	for name, value := range map[string]string{
		"text": "ok", "two emoji": thumbsUp + thumbsUp, "unqualified heart": "❤", "empty": "",
	} {
		_, err := room.repo.AddReaction(room.ctx, room.actor, ReactionRequest{MessageID: id, Emoji: value, IdempotencyKey: "bad"})
		if !errors.Is(err, ErrInvalidEmoji) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for index, value := range []string{
		"\U0001F1EF\U0001F1F5", thumbsUp + "\U0001F3FD", "1️⃣",
		"\U0001F468‍\U0001F469‍\U0001F467", "❤️",
	} {
		if receipt := react(t, room, room.actor, ReactionAdd, id, value, fmt.Sprintf("good-%d", index)); !receipt.Changed {
			t.Errorf("%q: %+v", value, receipt)
		}
	}
}

// A new request on an archived channel's message is refused like a send; an
// exact replay still answers with its receipt. After a channel delete the
// ledger is gone, so the replay is a new request for a missing message.
func TestReactionArchivedAndDeletedChannels(t *testing.T) {
	room := newRoomFixture(t)
	channel, err := room.repo.CreateChannel(room.ctx, room.actor, "reaction-channel", "reactions", "")
	if err != nil {
		t.Fatal(err)
	}
	request := basicMessageRequest(room, "in-channel", []string{room.boot.Human.ID})
	request.ChannelID = channel.ID
	id := mustSend(t, room, request).Message.ID
	added := react(t, room, room.actor, ReactionAdd, id, thumbsUp, "archived-add")
	archived, err := room.repo.ArchiveChannel(room.ctx, room.actor, channel.ID, channel.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if replay := react(t, room, room.actor, ReactionAdd, id, thumbsUp, "archived-add"); !replay.Replayed || replay != (ReactionReceipt{
		MessageID: id, Emoji: thumbsUp, Changed: true, ReactionsSequence: added.ReactionsSequence, Replayed: true}) {
		t.Fatalf("replay after archive = %+v", replay)
	}
	for _, operation := range []string{ReactionAdd, ReactionRemove} {
		request := ReactionRequest{MessageID: id, Emoji: check, IdempotencyKey: "archived-new-" + operation}
		var err error
		if operation == ReactionAdd {
			_, err = room.repo.AddReaction(room.ctx, room.actor, request)
		} else {
			_, err = room.repo.RemoveReaction(room.ctx, room.actor, request)
		}
		if !errors.Is(err, ErrChannelArchived) {
			t.Fatalf("new %s on an archived channel: %v", operation, err)
		}
	}
	if err := room.repo.DeleteChannel(room.ctx, room.actor, channel.ID, archived.Revision, nil); err != nil {
		t.Fatal(err)
	}
	waitChannelPurge(t, room)
	for _, table := range []string{"message_reactions", "message_reaction_state", "reaction_requests"} {
		assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM "+table+" WHERE message_id = ?", 0, id)
	}
	if _, err := room.repo.AddReaction(room.ctx, room.actor, ReactionRequest{MessageID: id, Emoji: thumbsUp, IdempotencyKey: "archived-add"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("replay after channel delete = %v", err)
	}
}

// Equal sequences mean equal state; only reacted_by_caller follows the reader.
func TestReactionSummaryIsPerCallerOnlyInReactedByCaller(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "reactor")
	agentActor := ActorFromSession(agent.Issued.Session)
	id := reactionMessage(t, room, "per-caller")
	react(t, room, agentActor, ReactionAdd, id, thumbsUp, "agent-add")
	human := messageReactions(t, room, room.boot.Human.ID, id)
	mine := messageReactions(t, room, agent.Member.ID, id)
	nobody := messageReactions(t, room, "", id)
	if human.Sequence != mine.Sequence || human.Items[0].ReactedByCaller || !mine.Items[0].ReactedByCaller || nobody.Items[0].ReactedByCaller {
		t.Fatalf("human %+v, agent %+v, no viewer %+v", human, mine, nobody)
	}
	mine.Items[0].ReactedByCaller = false
	if fmt.Sprint(human) != fmt.Sprint(mine) {
		t.Fatalf("same sequence, different state: %+v vs %+v", human, mine)
	}
	// Inbox and history carry the reader's view too.
	page, err := room.repo.ListInbox(room.ctx, room.boot.Human.ID, InboxFilter{})
	if err != nil || len(page.Messages) == 0 || page.Messages[len(page.Messages)-1].Reactions.Sequence != human.Sequence {
		t.Fatalf("inbox reactions = %+v, %v", page, err)
	}
	history, err := room.repo.ListMessages(room.ctx, MessageFilter{Viewer: EventViewer{MemberID: agent.Member.ID}, Limit: 10})
	if err != nil || !history.Messages[len(history.Messages)-1].Reactions.Items[0].ReactedByCaller {
		t.Fatalf("history reactions = %+v, %v", history, err)
	}
}

// Emoji go by their earliest current reaction, ties by UTF-8 bytes; a remove
// and re-add moves an emoji to its new time. Reactors go by time, then ID.
func TestReactionOrdering(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "order-agent")
	agentActor := ActorFromSession(agent.Issued.Session)
	id := reactionMessage(t, room, "ordering")
	// Same instant: ties break by bytes (U+2705 sorts before U+1F440).
	react(t, room, room.actor, ReactionAdd, id, eyes, "order-eyes")
	react(t, room, room.actor, ReactionAdd, id, check, "order-check")
	room.clock.Advance(time.Second)
	react(t, room, room.actor, ReactionAdd, id, thumbsUp, "order-up")
	react(t, room, agentActor, ReactionAdd, id, check, "order-agent-check")
	order := func() []string {
		var values []string
		for _, item := range messageReactions(t, room, "", id).Items {
			values = append(values, item.Emoji)
		}
		return values
	}
	if got := fmt.Sprint(order()); got != fmt.Sprint([]string{check, eyes, thumbsUp}) {
		t.Fatalf("emoji order = %q", got)
	}
	room.clock.Advance(time.Second)
	react(t, room, room.actor, ReactionRemove, id, eyes, "order-eyes-remove")
	react(t, room, room.actor, ReactionAdd, id, eyes, "order-eyes-again")
	if got := fmt.Sprint(order()); got != fmt.Sprint([]string{check, thumbsUp, eyes}) {
		t.Fatalf("emoji order after re-add = %q", got)
	}
	reactors, err := room.repo.ListReactors(room.ctx, ReactionFilter{MessageID: id, Emoji: check})
	if err != nil || len(reactors.Items) != 2 || reactors.Items[0].MemberID != room.boot.Human.ID || reactors.Items[1].MemberID != agent.Member.ID {
		t.Fatalf("reactor order = %+v, %v", reactors, err)
	}
	// Same instant reactors tie by member ID.
	tied := reactionMessage(t, room, "tied-reactors")
	react(t, room, agentActor, ReactionAdd, tied, thumbsUp, "tie-agent")
	react(t, room, room.actor, ReactionAdd, tied, thumbsUp, "tie-human")
	reactors, err = room.repo.ListReactors(room.ctx, ReactionFilter{MessageID: tied, Emoji: thumbsUp})
	first, second := room.boot.Human.ID, agent.Member.ID
	if second < first {
		first, second = second, first
	}
	if err != nil || reactors.Items[0].MemberID != first || reactors.Items[1].MemberID != second {
		t.Fatalf("tied reactors = %+v, %v", reactors, err)
	}
}

func emoticons(t *testing.T, count int) []string {
	t.Helper()
	var values []string
	for code := rune(0x1F600); code <= 0x1F64F && len(values) < count; code++ {
		if value := string(code); emoji.Valid(value) {
			values = append(values, value)
		}
	}
	if len(values) < count {
		t.Fatalf("only %d emoticons", len(values))
	}
	return values
}

// Paging is exact within one reaction state; any change since the first page
// makes a continuation fail, so the listing restarts.
func TestReactionPagingIsBoundToTheReactionState(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "paging-agent")
	agentActor := ActorFromSession(agent.Issued.Session)
	id := reactionMessage(t, room, "paging")
	values := emoticons(t, 5)
	for index, value := range values {
		room.clock.Advance(time.Millisecond)
		react(t, room, room.actor, ReactionAdd, id, value, fmt.Sprintf("page-%d", index))
	}
	var seen []string
	filter := ReactionFilter{MessageID: id, Limit: 2}
	for {
		page, err := room.repo.ListReactionSummaries(room.ctx, filter)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range page.Items {
			seen = append(seen, item.Emoji)
		}
		if page.NextCursor == "" {
			break
		}
		filter.Cursor = page.NextCursor
	}
	if fmt.Sprint(seen) != fmt.Sprint(values) {
		t.Fatalf("paged %q, want %q", seen, values)
	}

	// Any change between pages, including removing an emoji's earliest
	// reactor, refuses the continuation.
	react(t, room, agentActor, ReactionAdd, id, values[0], "page-agent")
	for _, change := range []func(){
		func() { react(t, room, room.actor, ReactionAdd, id, check, "page-change-add") },
		func() { react(t, room, room.actor, ReactionRemove, id, values[0], "page-change-earliest") },
	} {
		first, err := room.repo.ListReactionSummaries(room.ctx, ReactionFilter{MessageID: id, Limit: 2})
		if err != nil {
			t.Fatal(err)
		}
		reactors, err := room.repo.ListReactors(room.ctx, ReactionFilter{MessageID: id, Emoji: values[0], Limit: 1})
		if err != nil || reactors.NextCursor == "" {
			t.Fatalf("reactors = %+v, %v", reactors, err)
		}
		change()
		if _, err := room.repo.ListReactionSummaries(room.ctx, ReactionFilter{MessageID: id, Limit: 2, Cursor: first.NextCursor}); !errors.Is(err, ErrReactionsChanged) {
			t.Fatalf("summary continuation after a change = %v", err)
		}
		if _, err := room.repo.ListReactors(room.ctx, ReactionFilter{MessageID: id, Emoji: values[0], Limit: 1, Cursor: reactors.NextCursor}); !errors.Is(err, ErrReactionsChanged) {
			t.Fatalf("reactor continuation after a change = %v", err)
		}
	}
	// A cursor for another message or listing, or garbage, is invalid.
	first, err := room.repo.ListReactionSummaries(room.ctx, ReactionFilter{MessageID: id, Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	other := reactionMessage(t, room, "paging-other")
	for name, filter := range map[string]ReactionFilter{
		"other message": {MessageID: other, Cursor: first.NextCursor},
		"other listing": {MessageID: id, Emoji: values[1], Cursor: first.NextCursor},
		"garbage":       {MessageID: id, Cursor: "not-a-cursor"},
	} {
		var err error
		if filter.Emoji == "" {
			_, err = room.repo.ListReactionSummaries(room.ctx, filter)
		} else {
			_, err = room.repo.ListReactors(room.ctx, filter)
		}
		if !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("%s cursor = %v", name, err)
		}
	}
	if _, err := room.repo.ListReactors(room.ctx, ReactionFilter{MessageID: id, Emoji: "x"}); !errors.Is(err, ErrInvalidEmoji) {
		t.Fatalf("invalid emoji filter = %v", err)
	}
}

// A message's summary is the first page; the rest stay reachable through
// more_emoji and next_cursor, and summaries name at most three reactors.
func TestMessageReactionsBeyondOnePage(t *testing.T) {
	room := newRoomFixture(t)
	id := reactionMessage(t, room, "many")
	values := emoticons(t, defaultHistoryLimit+3)
	for index, value := range values {
		room.clock.Advance(time.Millisecond)
		react(t, room, room.actor, ReactionAdd, id, value, fmt.Sprintf("many-%d", index))
	}
	reactions := messageReactions(t, room, "", id)
	if len(reactions.Items) != defaultHistoryLimit || reactions.MoreEmoji != 3 || reactions.NextCursor == "" {
		t.Fatalf("summary: %d items, more %d, cursor %q", len(reactions.Items), reactions.MoreEmoji, reactions.NextCursor)
	}
	rest, err := room.repo.ListReactionSummaries(room.ctx, ReactionFilter{MessageID: id, Cursor: reactions.NextCursor})
	if err != nil || len(rest.Items) != 3 || rest.Items[2].Emoji != values[len(values)-1] || rest.NextCursor != "" {
		t.Fatalf("rest = %+v, %v", rest, err)
	}

	crowded := reactionMessage(t, room, "crowded")
	for index := range 5 {
		agent := mustAttachAgent(t, room, fmt.Sprintf("crowd-%d", index))
		react(t, room, ActorFromSession(agent.Issued.Session), ReactionAdd, crowded, thumbsUp, fmt.Sprintf("crowd-%d", index))
	}
	summary := messageReactions(t, room, "", crowded).Items[0]
	if summary.Count != 5 || len(summary.MemberIDs) != 3 || summary.MoreMembers != 2 {
		t.Fatalf("crowded summary = %+v", summary)
	}
}

// A dismissed member's reaction stays, under their last known name.
func TestDismissedReactorStays(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "leaving")
	id := reactionMessage(t, room, "dismissed")
	react(t, room, ActorFromSession(agent.Issued.Session), ReactionAdd, id, thumbsUp, "leaving-add")
	member, err := room.repo.GetMember(room.ctx, agent.Member.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.DismissMember(room.ctx, room.actor, DismissRequest{MemberID: member.ID,
		ExpectedRevision: member.Revision, Confirm: true, IdempotencyKey: "dismiss-reactor"}); err != nil {
		t.Fatal(err)
	}
	reactors, err := room.repo.ListReactors(room.ctx, ReactionFilter{MessageID: id, Emoji: thumbsUp})
	if err != nil || len(reactors.Items) != 1 || reactors.Items[0].Membership != MemberDismissed ||
		reactors.Items[0].DisplayName != member.DisplayName {
		t.Fatalf("dismissed reactor = %+v, %v", reactors, err)
	}
	if summary := messageReactions(t, room, "", id).Items[0]; summary.MemberIDs[0] != member.ID {
		t.Fatalf("summary = %+v", summary)
	}
	// A dismissed member cannot react any more.
	if _, err := room.repo.AddReaction(room.ctx, ActorFromSession(agent.Issued.Session),
		ReactionRequest{MessageID: id, Emoji: check, IdempotencyKey: "after-dismiss"}); err == nil {
		t.Fatal("a dismissed member reacted")
	}
}

// A reaction is a public event, and nothing else: no mailbox entry, no read
// state change, and no wake.
func TestReactionIsAnEventWithoutMailboxChanges(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "reaction-agent")
	sent := simplifiedSend(t, room, agent.Member.ID, "reaction-message", "urgent", "")
	entries := queryCount(t, room.store.DB(), "SELECT count(*) FROM message_receipts")
	before, err := room.repo.GetMessageFor(room.ctx, EventViewer{}, sent.Message.ID)
	if err != nil {
		t.Fatal(err)
	}
	actor := ActorFromSession(agent.Issued.Session)
	first := react(t, room, actor, ReactionAdd, sent.Message.ID, thumbsUp, "wake-add")
	second := react(t, room, room.actor, ReactionAdd, sent.Message.ID, check, "wake-add-human")
	if second.ReactionsSequence <= first.ReactionsSequence {
		t.Fatalf("sequence not monotonic: %d then %d", first.ReactionsSequence, second.ReactionsSequence)
	}
	if got := queryCount(t, room.store.DB(), "SELECT count(*) FROM message_receipts"); got != entries {
		t.Fatalf("mailbox entries %d, want %d", got, entries)
	}
	after, err := room.repo.GetMessageFor(room.ctx, EventViewer{}, sent.Message.ID)
	if err != nil || fmt.Sprint(after.ReadState) != fmt.Sprint(before.ReadState) {
		t.Fatalf("read state changed: %+v vs %+v, %v", after.ReadState, before.ReadState, err)
	}
	page, err := room.repo.ListPublicEvents(room.ctx, EventViewer{}, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, event := range page.Events {
		if event.EventType == "message.reactions.updated" && event.ResourceID == sent.Message.ID {
			found++
		}
	}
	if found != 2 {
		t.Fatalf("public reaction events = %d", found)
	}
}
