package chat

import (
	"fmt"
	"github.com/4piu/agent-teamup/internal/storage"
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
	standard, err := room.repo.GetMessageFor(room.ctx, EventViewer{MemberID: a.Member.ID}, ids[3])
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
		if _, err := room.repo.MarkInboxSeen(room.ctx, actor, actor.MemberID, ids); err != nil {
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
		outside := rng.IntN(4) == 0
		own := rng.IntN(6) == 0
		addressed := rng.IntN(4) != 0
		if outside {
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
		if !own && addressed {
			expected = append(expected, result.Message)
		}
		room.clock.Advance(time.Microsecond)
	}
	for _, limit := range []int{1, 7, 100} {
		for _, cursor := range []int64{0, expected[len(expected)/2].AcceptedSequence} {
			var want []Message
			var wantSummary MemberMessageSummary
			wantSummary.ThroughSequence, wantSummary.Usage = cursor, []UsageEntry{}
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

func TestMemberMessagesFullEnrichmentMatchesStandard(t *testing.T) {
	room := newRoomFixture(t)
	a := mustAttachAgent(t, room, "full-document")
	req := basicMessageRequest(room, "full-document", []string{a.Member.ID})
	req.ContentText = "@Agent question"
	req.Mentions = []MentionSpan{{Start: 0, Length: 6, Kind: "member", TargetID: a.Member.ID}}
	req.QuestionBatch = sampleBatch(a.Member.ID)
	req.Attachments = []StagedAttachment{stage(t, room, "opaque.txt", []byte("attachment bytes"))}
	msg := mustSend(t, room, req).Message
	for i, emoji := range emoticons(t, 53) {
		room.clock.Advance(time.Microsecond)
		react(t, room, room.actor, ReactionAdd, msg.ID, emoji, fmt.Sprintf("full-emoji-%d", i))
	}
	for i := 0; i < 4; i++ {
		actor := mustAttachAgent(t, room, fmt.Sprintf("full-reactor-%d", i))
		react(t, room, ActorFromSession(actor.Issued.Session), ReactionAdd, msg.ID, thumbsUp, fmt.Sprintf("full-reactor-%d", i))
	}
	for _, closed := range []bool{false, true} {
		if closed {
			if _, err := room.repo.SubmitQuestionBatch(room.ctx, ActorFromSession(a.Issued.Session), msg.ID, "full-answer", completeAnswers()); err != nil {
				t.Fatal(err)
			}
		}
		want, err := room.repo.GetMessageFor(room.ctx, EventViewer{MemberID: a.Member.ID}, msg.ID)
		if err != nil {
			t.Fatal(err)
		}
		page, err := room.repo.ListMemberMessages(room.ctx, MemberMessageFilter{MemberID: a.Member.ID, Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Messages) != 1 || !reflect.DeepEqual(want, page.Messages[0]) {
			t.Fatalf("batched enrichment differs (answered=%v):\nwant=%+v\ngot=%+v", closed, want, page.Messages)
		}
	}
}

func TestMemberInstructionChangesCurrentSourcesAndCheckpoint(t *testing.T) {
	room := newRoomFixture(t)
	a := mustAttachAgent(t, room, "instruction-reader")
	ch, err := room.repo.CreateChannel(room.ctx, room.actor, "instruction-test", "instruction-test", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = room.repo.SetChannelCohort(room.ctx, room.actor, ch.ID, ch.Revision, []string{a.Member.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err = room.repo.UpdateRoomInstructions(room.ctx, room.actor, 1, "room-first"); err != nil {
		t.Fatal(err)
	}
	if _, err = room.repo.UpdateInstruction(room.ctx, room.actor, ch.ID, 0, "channel-first"); err != nil {
		t.Fatal(err)
	}
	if _, err = room.repo.UpdateRoomInstructions(room.ctx, room.actor, 2, "room-newest"); err != nil {
		t.Fatal(err)
	}
	got, err := room.repo.InstructionChangesAfter(room.ctx, a.Member.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Changed) != 2 || got.Changed[0].ChannelID != ch.ID || got.Changed[1].Source != "room" || got.Changed[1].Revision != 3 {
		t.Fatalf("changes=%+v", got)
	}
	empty, err := room.repo.InstructionChangesAfter(room.ctx, a.Member.ID, got.ThroughSequence)
	if err != nil || empty.Changed == nil || len(empty.Changed) != 0 {
		t.Fatalf("checkpoint=%+v %v", empty, err)
	}
	current, err := room.repo.GetChannel(room.ctx, EventViewer{}, ch.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = room.repo.SetChannelCohort(room.ctx, room.actor, ch.ID, current.Revision, []string{}); err != nil {
		t.Fatal(err)
	}
	got, err = room.repo.InstructionChangesAfter(room.ctx, a.Member.ID, 0)
	if err != nil || len(got.Changed) != 1 || got.Changed[0].Source != "room" {
		t.Fatalf("left channel=%+v %v", got, err)
	}
}

func TestMemberMessagesTenThousandShape(t *testing.T) {
	room := newRoomFixture(t)
	a := mustAttachAgent(t, room, "volume-unit")
	tx, err := room.store.BeginWrite(room.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for i := 0; i < 10000; i++ {
		id := fmt.Sprintf("msg_%026d", i)
		eid := fmt.Sprintf("evt_%026d", i)
		seq, err := storage.AllocateProjectSequence(room.ctx, tx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(`INSERT INTO durable_events(sequence,event_id,event_type,schema_version,committed_at_us,actor_role,affected_entity_type,affected_entity_id,payload_json) VALUES(?,?,'message.accepted',1,1,'system','message',?,'{}')`, seq, eid, id); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(`INSERT INTO messages(message_id,accepted_sequence,sender_member_id,channel_id,content_format,content_text,priority,created_at_us) VALUES(?,?,?,?,'text/plain','volume','normal',1)`, id, seq, room.boot.Human.ID, room.boot.Global.ID); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(`INSERT INTO message_recipients(message_id,recipient_member_id,accepted_sequence) VALUES(?,?,?)`, id, a.Member.ID, seq); err != nil {
			t.Fatal(err)
		}
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	summary, err := room.repo.SummarizeMemberMessages(room.ctx, a.Member.ID, 0)
	if err != nil || summary.Count != 10000 || summary.Normal.Count != 10000 || summary.Low.OldestSentAt != nil {
		t.Fatalf("volume=%+v %v", summary, err)
	}
	page, err := room.repo.ListMemberMessages(room.ctx, MemberMessageFilter{MemberID: a.Member.ID, Limit: 100, Newest: true})
	if err != nil || len(page.Messages) != 100 || !page.HasMore {
		t.Fatalf("page=%+v %v", page, err)
	}
	if page.Messages[0].ID != "msg_00000000000000000000009999" {
		t.Fatalf("newest=%s", page.Messages[0].ID)
	}
}
