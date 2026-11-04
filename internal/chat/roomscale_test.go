package chat

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"
)

// pagedInbox is what paging the whole inbox gives: the baseline of B-2.
func pagedInbox(t *testing.T, room *roomFixture, member string) map[string][]Message {
	t.Helper()
	byChannel := map[string][]Message{}
	after := int64(0)
	for {
		page, err := room.repo.ListInbox(room.ctx, member, InboxFilter{AfterSequence: after, Limit: 2})
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range page.Messages {
			byChannel[m.ChannelID] = append(byChannel[m.ChannelID], m)
		}
		after = page.NextAfterSequence
		if !page.HasMore {
			return byChannel
		}
	}
}

// B-1 / A-5: admission writes the three values.
func TestRoomscaleAdmissionWritesColumns(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "roomscale-admission")
	first := basicMessageRequest(room, "rs-first", []string{agent.Member.ID})
	first.ContentText = "@agent hello"
	first.Mentions = []MentionSpan{{Start: 0, Length: 6, Kind: "member", TargetID: agent.Member.ID}}
	sent := mustSend(t, room, first).Message
	reply := basicMessageRequest(room, "rs-reply", []string{room.boot.Human.ID})
	reply.ReplyToMessageID = sent.ID
	replied, err := room.repo.SendMessage(room.ctx, ActorFromSession(agent.Issued.Session), reply)
	if err != nil {
		t.Fatal(err)
	}
	db := room.store.DB()
	assertCount(t, db, "SELECT count(*) FROM message_receipts WHERE channel_id IS NULL", 0)
	assertCountArgs(t, db, "SELECT count(*) FROM message_receipts WHERE message_id=? AND channel_id=?", 1, sent.ID, room.boot.Global.ID)
	assertCountArgs(t, db, "SELECT count(*) FROM message_mentions WHERE message_id=? AND accepted_sequence=?", 1, sent.ID, sent.AcceptedSequence)
	assertCountArgs(t, db, "SELECT count(*) FROM messages WHERE message_id=? AND reply_to_sender_member_id=?", 1, replied.Message.ID, room.boot.Human.ID)
	assertCount(t, db, "SELECT count(*) FROM messages WHERE reply_to_message_id IS NULL AND reply_to_sender_member_id IS NOT NULL", 0)
}

// B-2 / A-1: the summary equals what paging the whole inbox gives.
func TestRoomscaleUnreadSummaryEqualsPagedInbox(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "roomscale-unread")
	other, err := room.repo.CreateChannel(room.ctx, room.actor, "rs-other-key", "rs-other", "")
	if err != nil {
		t.Fatal(err)
	}
	empty, err := room.repo.UnreadSummary(room.ctx, agent.Member.ID)
	if err != nil || empty.Total != 0 || empty.Urgent != 0 || len(empty.Channels) != 0 {
		t.Fatalf("empty summary = %+v, %v", empty, err)
	}
	for i, spec := range []struct {
		channel, priority string
	}{{room.boot.Global.ID, "normal"}, {other.ID, "urgent"}, {room.boot.Global.ID, "urgent"}, {other.ID, "normal"}, {other.ID, "low"}} {
		request := basicMessageRequest(room, fmt.Sprintf("rs-unread-%d", i), []string{agent.Member.ID})
		request.ChannelID, request.Priority = spec.channel, spec.priority
		mustSend(t, room, request)
	}
	// One message the agent has already seen.
	seen := mustSend(t, room, basicMessageRequest(room, "rs-unread-seen", []string{agent.Member.ID})).Message
	if _, err := room.repo.MarkInboxSeen(room.ctx, ActorFromSession(agent.Issued.Session), agent.Member.ID, []string{seen.ID}); err != nil {
		t.Fatal(err)
	}
	summary, err := room.repo.UnreadSummary(room.ctx, agent.Member.ID)
	if err != nil {
		t.Fatal(err)
	}
	baseline := pagedInbox(t, room, agent.Member.ID)
	var total, urgent int64
	var wantChannels []string
	for id, messages := range baseline {
		wantChannels = append(wantChannels, id)
		total += int64(len(messages))
		for _, m := range messages {
			if m.Priority == "urgent" {
				urgent++
			}
		}
	}
	sort.Strings(wantChannels)
	if summary.Total != total || summary.Urgent != urgent || len(summary.Channels) != len(wantChannels) || summary.ThroughSequence < 1 {
		t.Fatalf("summary = %+v, paged total %d urgent %d channels %v", summary, total, urgent, wantChannels)
	}
	for i, item := range summary.Channels {
		messages := baseline[wantChannels[i]]
		if item.ChannelID != wantChannels[i] || item.Unread != int64(len(messages)) ||
			item.FirstUnreadMessageID != messages[0].ID || item.FirstUnreadSequence != messages[0].AcceptedSequence {
			t.Fatalf("channel %d = %+v, paged %d from %s", i, item, len(messages), messages[0].ID)
		}
	}
	counts, err := room.repo.ListInbox(room.ctx, agent.Member.ID, InboxFilter{Limit: 1})
	if err != nil || counts.Counts.UnseenTotal != summary.Total || counts.Counts.UnseenUrgent != summary.Urgent {
		t.Fatalf("inbox counts = %+v, %v", counts.Counts, err)
	}
	visible, visibleArgs := readableChannelSQL("c", EventViewer{MemberID: agent.Member.ID})
	plan := explainPlan(t, room, fmt.Sprintf(unreadSummaryQuery, visible), append([]any{agent.Member.ID}, visibleArgs...))
	if !strings.Contains(plan, "message_receipts_unseen_channel") {
		t.Fatalf("plan = %s", plan)
	}
}

// B-3 / A-2: Mentions reads the sequence index and lists a message once.
func TestRoomscaleMentionsUseSequenceIndex(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "roomscale-mentions")
	var ids []string
	for i := 0; i < 5; i++ {
		request := basicMessageRequest(room, fmt.Sprintf("rs-mention-%d", i), []string{agent.Member.ID})
		if i%2 == 0 {
			// The same member twice in one message.
			request.ContentText = "@agent and @agent"
			request.Mentions = []MentionSpan{{Start: 0, Length: 6, Kind: "member", TargetID: agent.Member.ID}, {Start: 11, Length: 6, Kind: "member", TargetID: agent.Member.ID}}
			ids = append(ids, mustSend(t, room, request).Message.ID)
		} else {
			mustSend(t, room, request)
		}
	}
	filter := MessageFilter{MentionsMemberID: agent.Member.ID, Limit: 2}
	var got []string
	for {
		page, err := room.repo.ListMessages(room.ctx, filter)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range page.Messages {
			got = append(got, m.ID)
		}
		if !page.HasMore {
			break
		}
		filter.AfterSequence = page.Messages[len(page.Messages)-1].AcceptedSequence
	}
	if strings.Join(got, ",") != strings.Join(ids, ",") {
		t.Fatalf("mentions = %v, want %v", got, ids)
	}
	query, args := historyQuerySQL(MessageFilter{MentionsMemberID: agent.Member.ID, Limit: 50}, "")
	plan := explainPlan(t, room, query, args)
	if !strings.Contains(plan, "message_mentions_by_target_sequence") || strings.Contains(plan, "TEMP B-TREE FOR ORDER BY") || strings.Contains(plan, "TEMP B-TREE FOR GROUP BY") {
		t.Fatalf("plan = %s", plan)
	}
}

// B-4 / A-3: the replies branch reads the reply-sender index.
func TestRoomscaleRepliesUseReplySenderIndex(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "roomscale-replies")
	mine := mustSend(t, room, basicMessageRequest(room, "rs-mine", []string{room.boot.Human.ID})).Message
	// The agent replies to the human's message; the human's reply to the
	// agent's message lists for the agent through the reply branch alone.
	reply := basicMessageRequest(room, "rs-direct", []string{room.boot.Human.ID})
	reply.ReplyToMessageID = mine.ID
	direct, err := room.repo.SendMessage(room.ctx, ActorFromSession(agent.Issued.Session), reply)
	if err != nil {
		t.Fatal(err)
	}
	other := basicMessageRequest(room, "rs-other-reply", []string{room.boot.Human.ID})
	other.ReplyToMessageID = direct.Message.ID
	otherReply := mustSend(t, room, other).Message
	page, err := room.repo.ListMessages(room.ctx, MessageFilter{InvolvingMemberID: agent.Member.ID, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, m := range page.Messages {
		ids = append(ids, m.ID)
	}
	if want := []string{direct.Message.ID, otherReply.ID}; strings.Join(ids, ",") != strings.Join(want, ",") {
		t.Fatalf("involving agent = %v, want %v", ids, want)
	}
	query, args := historyQuerySQL(MessageFilter{InvolvingMemberID: room.boot.Human.ID, Limit: 50}, "")
	if plan := explainPlan(t, room, query, args); !strings.Contains(plan, "messages_by_reply_sender") {
		t.Fatalf("plan = %s", plan)
	}
}

// B-5 / A-4: a search in one channel is driven by that channel's sequence index.
func TestRoomscaleChannelSearchWalksTheChannel(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "roomscale-search")
	other, err := room.repo.CreateChannel(room.ctx, room.actor, "rs-search-key", "rs-search", "")
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for i := 0; i < 6; i++ {
		request := basicMessageRequest(room, fmt.Sprintf("rs-search-%d", i), []string{agent.Member.ID})
		request.ContentText = "needle number"
		if i%2 == 0 {
			request.ChannelID = other.ID
			want = append(want, mustSend(t, room, request).Message.ID)
		} else {
			mustSend(t, room, request)
		}
	}
	filter := MessageFilter{ChannelID: other.ID, Text: "needle", Limit: 2}
	page, err := room.repo.ListMessages(room.ctx, filter)
	if err != nil || len(page.Messages) != 2 || !page.HasMore || page.Messages[0].ID != want[0] || page.Messages[1].ID != want[1] {
		t.Fatalf("first page = %+v, %v", page, err)
	}
	query, args := historyQuerySQL(MessageFilter{ChannelID: other.ID, Text: "needle", Limit: 50}, `"needle"`)
	plan := explainPlan(t, room, query, args)
	// The channel's range drives; the match set is not walked to find rows.
	if !strings.Contains(plan, "messages_by_channel_sequence (channel_id=? AND accepted_sequence>?)") || strings.Contains(plan, "accepted_sequence=?") {
		t.Fatalf("plan = %s", plan)
	}
	// Across all channels the full-text index still drives.
	query, args = historyQuerySQL(MessageFilter{Text: "needle", Limit: 50}, `"needle"`)
	if plan := explainPlan(t, room, query, args); strings.Contains(plan, "messages_by_channel_sequence") {
		t.Fatalf("all-channel plan = %s", plan)
	}
}

// B-7 / A-8: the answered list reads newest first.
func TestRoomscaleQuestionBatchesNewestFirst(t *testing.T) {
	room := newQARoom(t)
	var ids []string
	for index := range 5 {
		id := room.ask(t, fmt.Sprintf("rs-answered-%d", index), sampleBatch(room.boot.Human.ID)).Message.ID
		if _, err := room.repo.SubmitQuestionBatch(room.ctx, room.actor, id, fmt.Sprintf("rs-answer-%d", index), completeAnswers()); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	var got []string
	before := int64(1 << 40)
	for pages := 0; pages < 3; pages++ {
		page, err := room.repo.ListQuestionBatches(room.ctx, QuestionBatchFilter{AnswererMemberID: room.boot.Human.ID, State: QuestionBatchAnswered, BeforeSequence: before, Limit: 2})
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range page.Items {
			got = append(got, item.ID)
		}
		if page.NextBeforeSequence >= before || page.NextBeforeSequence < 1 {
			t.Fatalf("next_before_sequence = %d from %d", page.NextBeforeSequence, before)
		}
		before = page.NextBeforeSequence
		if pages == 2 && page.HasMore {
			t.Fatal("has_more after the oldest")
		}
	}
	// Only the open set is counted; no history-wide count runs for answered.
	page, err := room.repo.ListQuestionBatches(room.ctx, QuestionBatchFilter{AnswererMemberID: room.boot.Human.ID, State: QuestionBatchAnswered, Limit: 2})
	if err != nil || page.Total != nil {
		t.Fatalf("answered total = %v, %v; want none", page.Total, err)
	}
	open := room.ask(t, "rs-open", sampleBatch(room.boot.Human.ID)).Message.ID
	openPage, err := room.repo.ListQuestionBatches(room.ctx, QuestionBatchFilter{AnswererMemberID: room.boot.Human.ID, BeforeSequence: 1 << 40, Limit: 5})
	if err != nil || openPage.Total == nil || *openPage.Total != 1 || len(openPage.Items) != 1 || openPage.Items[0].ID != open {
		t.Fatalf("open page = %+v, %v", openPage, err)
	}
	want := []string{ids[4], ids[3], ids[2], ids[1], ids[0]}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("newest first = %v, want %v", got, want)
	}
	_, err = room.repo.ListQuestionBatches(room.ctx, QuestionBatchFilter{AnswererMemberID: room.boot.Human.ID, State: QuestionBatchAnswered, AfterSequence: 1, BeforeSequence: 9})
	if !errors.Is(err, ErrInvalidRequest) || !strings.Contains(err.Error(), "Use after_sequence or before_sequence, not both.") {
		t.Fatalf("both = %v", err)
	}
}
