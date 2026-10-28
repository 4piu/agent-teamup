package chat

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"
	"time"
)

func TestMemberMessagesReceiptIndependenceAndViewer(t *testing.T) {
	room := newRoomFixture(t)
	a := mustAttachAgent(t, room, "member-page")
	b := mustAttachAgent(t, room, "reactor")
	var ids []string
	for i := 0; i < 4; i++ {
		m := mustSend(t, room, basicMessageRequest(room, fmt.Sprintf("page-%d", i), []string{a.Member.ID, b.Member.ID}))
		ids = append(ids, m.Message.ID)
	}
	react(t, room, ActorFromSession(a.Issued.Session), ReactionAdd, ids[3], thumbsUp, "mine")
	react(t, room, ActorFromSession(b.Issued.Session), ReactionAdd, ids[3], eyes, "theirs")
	f := MemberMessageFilter{MemberID: a.Member.ID, Limit: 2, Newest: true}
	page, err := room.repo.ListMemberMessages(room.ctx, f)
	if err != nil {
		t.Fatal(err)
	}
	summary, err := room.repo.SummarizeMemberMessages(room.ctx, a.Member.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !page.HasMore || len(page.Messages) != 2 || page.Messages[0].ID != ids[3] {
		t.Fatalf("page=%+v", page)
	}
	standard, err := room.repo.GetMessageFor(room.ctx, a.Member.ID, ids[3])
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(page.Messages[0], standard) {
		t.Fatalf("batched document differs:\n%+v\n%+v", page.Messages[0], standard)
	}
	for _, actor := range []Actor{ActorFromSession(a.Issued.Session), ActorFromSession(b.Issued.Session)} {
		if _, err := room.repo.MarkInboxSeen(room.ctx, actor, actor.MemberID, ids); err != nil {
			t.Fatal(err)
		}
		if _, err := room.repo.AcknowledgeInbox(room.ctx, actor, actor.MemberID, ids); err != nil {
			t.Fatal(err)
		}
	}
	again, err := room.repo.ListMemberMessages(room.ctx, f)
	if err != nil {
		t.Fatal(err)
	}
	after, err := room.repo.SummarizeMemberMessages(room.ctx, a.Member.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(summary, after) || page.HasMore != again.HasMore {
		t.Fatal("receipts changed summary/has_more")
	}
	changed := !reflect.DeepEqual(page.Messages[0].ReadState, again.Messages[0].ReadState)
	for i := range page.Messages {
		page.Messages[i].ReadState = nil
		again.Messages[i].ReadState = nil
	}
	if !changed || !reflect.DeepEqual(page, again) {
		t.Fatal("receipts changed selection or did not enrich read_state")
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM message_recipients WHERE accepted_sequence=0", 0)
}

func TestMemberMessagesRandomSummaryAndNewest(t *testing.T) {
	room := newRoomFixture(t)
	a := mustAttachAgent(t, room, "random-member")
	b := mustAttachAgent(t, room, "other-member")
	ch, err := room.repo.CreateChannel(room.ctx, room.actor, "random-channel", "random-channel", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = room.repo.SetChannelCohort(room.ctx, room.actor, ch.ID, ch.Revision, []string{b.Member.ID}); err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewPCG(17, 29))
	var expected []Message
	for i := 0; i < 90; i++ {
		req := basicMessageRequest(room, fmt.Sprintf("random-%d", i), []string{a.Member.ID})
		req.Priority = []string{"urgent", "normal", "low"}[rng.IntN(3)]
		hidden := rng.IntN(4) == 0
		own := rng.IntN(6) == 0
		addressed := rng.IntN(4) != 0
		if hidden {
			req.ChannelID = ch.ID
		}
		if !addressed {
			req.RecipientIDs = []string{b.Member.ID}
		}
		actor := room.actor
		if own {
			actor = ActorFromSession(a.Issued.Session)
		}
		result, e := room.repo.SendMessage(room.ctx, actor, req)
		if e != nil {
			t.Fatal(e)
		}
		if !hidden && !own && addressed {
			expected = append(expected, result.Message)
		}
		room.clock.Advance(time.Microsecond)
	}
	for _, limit := range []int{1, 7, 100} {
		for _, cursor := range []int64{0, expected[len(expected)/2].AcceptedSequence} {
			var want []Message
			var wantSummary MemberMessageSummary
			wantSummary.ThroughSequence = cursor
			for _, m := range expected {
				if m.AcceptedSequence > cursor {
					want = append(want, m)
					wantSummary.Count++
					wantSummary.ThroughSequence = m.AcceptedSequence
					p := &wantSummary.Normal
					if m.Priority == "urgent" {
						p = &wantSummary.Urgent
					}
					if m.Priority == "low" {
						p = &wantSummary.Low
					}
					p.Count++
					if p.OldestSentAt == nil {
						at := m.CreatedAt
						p.OldestSentAt = &at
					}
				}
			}
			got, e := room.repo.SummarizeMemberMessages(room.ctx, a.Member.ID, cursor)
			if e != nil || !reflect.DeepEqual(got, wantSummary) {
				t.Fatalf("summary=%+v want=%+v %v", got, wantSummary, e)
			}
			slices.Reverse(want)
			page, e := room.repo.ListMemberMessages(room.ctx, MemberMessageFilter{MemberID: a.Member.ID, AfterSequence: cursor, Limit: limit, Newest: true})
			if e != nil {
				t.Fatal(e)
			}
			if page.HasMore != (len(want) > limit) {
				t.Fatal("has_more")
			}
			if len(want) > limit {
				want = want[:limit]
			}
			if len(page.Messages) != len(want) {
				t.Fatal("page length")
			}
			for i := range want {
				if page.Messages[i].ID != want[i].ID {
					t.Fatal("newest differs")
				}
			}
		}
	}
}
