package chat

import (
	"errors"
	"fmt"
	"github.com/4piu/agent-teamup/internal/settings"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestSendAcknowledgesAtomically(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "send-ack")
	incoming := mustSend(t, room, basicMessageRequest(room, "incoming", []string{room.boot.Human.ID}))
	request := basicMessageRequest(room, "reply", []string{agent.Member.ID})
	request.AcknowledgeIDs = []string{incoming.Message.ID, incoming.Message.ID}
	result, err := room.repo.SendMessage(room.ctx, room.actor, request)
	if err != nil {
		t.Fatal(err)
	}
	assertString(t, room.store.DB(), "SELECT state FROM mailbox_entries WHERE message_id=? AND recipient_member_id=?", EntryAcknowledged, incoming.Message.ID, room.boot.Human.ID)
	assertString(t, room.store.DB(), "SELECT acknowledged_by_session_id FROM mailbox_entries WHERE message_id=? AND recipient_member_id=?", room.actor.SessionID, incoming.Message.ID, room.boot.Human.ID)
	room.clock.Advance(time.Second)
	replay, err := room.repo.SendMessage(room.ctx, room.actor, request)
	if err != nil || !replay.Replayed || !reflect.DeepEqual(replay.Message, result.Message) || !reflect.DeepEqual(replay.Acknowledgments, result.Acknowledgments) || len(result.Acknowledgments) != 1 || result.Acknowledgments[0].State != EntryAcknowledged {
		t.Fatalf("replay = %+v, %v", replay, err)
	}
	request.AcknowledgeIDs = nil
	if _, err := room.repo.SendMessage(room.ctx, room.actor, request); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("changed acknowledgments = %v", err)
	}
}

func TestSendAcknowledgmentReplayPreservesOriginalResults(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "original-ack-results")
	first := mustSend(t, room, basicMessageRequest(room, "first", []string{room.boot.Human.ID}))
	second := mustSend(t, room, basicMessageRequest(room, "second", []string{room.boot.Human.ID}))
	foreign := mustSend(t, room, basicMessageRequest(room, "foreign", []string{agent.Member.ID}))
	request := basicMessageRequest(room, "reply-original", []string{agent.Member.ID})
	request.AcknowledgeIDs = []string{second.Message.ID, first.Message.ID, second.Message.ID, foreign.Message.ID}
	result, err := room.repo.SendMessage(room.ctx, room.actor, request)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Acknowledgments) != 3 || result.Acknowledgments[0].ID != second.Message.ID || result.Acknowledgments[1].ID != first.Message.ID || result.Acknowledgments[2].State != AckNotFound {
		t.Fatalf("ack outcomes = %+v", result.Acknowledgments)
	}
	if _, err := room.repo.AcknowledgeInbox(room.ctx, ActorFromSession(agent.Issued.Session), agent.Member.ID, []string{result.Message.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := room.store.DB().Exec(`INSERT INTO message_recipients(message_id,recipient_member_id,accepted_sequence) VALUES(?,?,?)`, foreign.Message.ID, room.boot.Human.ID, foreign.Message.AcceptedSequence); err != nil {
		t.Fatal(err)
	}
	if _, err := room.store.DB().Exec(`INSERT INTO mailbox_entries(message_id,recipient_member_id,channel_id,sequence,priority,state) VALUES(?,?,?,?,?,'unread')`, foreign.Message.ID, room.boot.Human.ID, foreign.Message.ChannelID, foreign.Message.AcceptedSequence, foreign.Message.Priority); err != nil {
		t.Fatal(err)
	}
	replay, err := room.repo.SendMessage(room.ctx, room.actor, request)
	if err != nil || !replay.Replayed || !reflect.DeepEqual(replay.Message, result.Message) || !reflect.DeepEqual(replay.Acknowledgments, result.Acknowledgments) {
		t.Fatalf("original receipt = %+v, %v", replay, err)
	}
	assertString(t, room.store.DB(), "SELECT state FROM mailbox_entries WHERE message_id=? AND recipient_member_id=?", EntryUnread, foreign.Message.ID, room.boot.Human.ID)
}

func TestSendAcknowledgmentClosedOutcomeAcceptsSend(t *testing.T) {
	room := newRoomFixture(t)
	incoming := mustSend(t, room, basicMessageRequest(room, "closed-ack", []string{room.boot.Human.ID}))
	if _, err := room.store.DB().Exec(`UPDATE mailbox_entries SET state='closed',closed_reason='channel_deleted',closed_at_us=? WHERE message_id=?`, room.clock.Now().UnixMicro(), incoming.Message.ID); err != nil {
		t.Fatal(err)
	}
	request := basicMessageRequest(room, "reply-closed", []string{room.boot.Human.ID})
	request.AcknowledgeIDs = []string{incoming.Message.ID}
	result, err := room.repo.SendMessage(room.ctx, room.actor, request)
	if err != nil || len(result.Acknowledgments) != 1 || result.Acknowledgments[0].State != EntryClosed || result.Acknowledgments[0].ClosedReason != "channel_deleted" {
		t.Fatalf("closed ack receipt = %+v, %v", result, err)
	}
}

func TestSendAcknowledgesOnlySendersMailbox(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "ack-sender")
	incoming := mustSend(t, room, basicMessageRequest(room, "incoming", []string{agent.Member.ID, room.boot.Human.ID}))
	request := basicMessageRequest(room, "agent-reply", []string{room.boot.Human.ID})
	request.AcknowledgeIDs = []string{incoming.Message.ID, "msg_" + strings.Repeat("0", 26)}
	actor := ActorFromSession(agent.Issued.Session)
	if _, err := room.repo.SendMessage(room.ctx, actor, request); err != nil {
		t.Fatal(err)
	}
	assertString(t, room.store.DB(), "SELECT state FROM mailbox_entries WHERE message_id=? AND recipient_member_id=?", EntryAcknowledged, incoming.Message.ID, agent.Member.ID)
	assertString(t, room.store.DB(), "SELECT state FROM mailbox_entries WHERE message_id=? AND recipient_member_id=?", EntryUnread, incoming.Message.ID, room.boot.Human.ID)
	assertString(t, room.store.DB(), "SELECT acknowledged_by_session_id FROM mailbox_entries WHERE message_id=? AND recipient_member_id=?", actor.SessionID, incoming.Message.ID, agent.Member.ID)
}

func TestSendAcknowledgesPrivateNotice(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "notice-recipient")
	mustSend(t, room, basicMessageRequest(room, "to-dismissed", []string{agent.Member.ID}))
	if _, err := dismissMember(room, room.actor, agent.Member.ID); err != nil {
		t.Fatal(err)
	}
	inbox, err := room.repo.ListInbox(room.ctx, room.boot.Human.ID, InboxFilter{})
	if err != nil || len(inbox.Notices) != 1 {
		t.Fatalf("private notices = %+v, %v", inbox, err)
	}
	request := basicMessageRequest(room, "notice-handled", []string{room.boot.Human.ID})
	request.AcknowledgeIDs = []string{inbox.Notices[0].ID}
	if _, err := room.repo.SendMessage(room.ctx, room.actor, request); err != nil {
		t.Fatal(err)
	}
	assertString(t, room.store.DB(), "SELECT state FROM mailbox_notices WHERE notice_id=?", EntryAcknowledged, inbox.Notices[0].ID)
}

func TestRefusedSendAcknowledgesNothing(t *testing.T) {
	for _, failure := range []string{"invalid recipient", "ack write failure"} {
		t.Run(failure, func(t *testing.T) {
			room := newRoomFixture(t)
			incoming := mustSend(t, room, basicMessageRequest(room, "incoming", []string{room.boot.Human.ID}))
			request := basicMessageRequest(room, "reply", []string{room.boot.Human.ID})
			request.AcknowledgeIDs = []string{incoming.Message.ID}
			if failure == "invalid recipient" {
				request.RecipientIDs = []string{"mem_" + strings.Repeat("0", 26)}
			} else if _, err := room.store.DB().Exec(`CREATE TRIGGER fail_send_ack BEFORE UPDATE OF state ON mailbox_entries WHEN NEW.state='acknowledged' BEGIN SELECT RAISE(ABORT, 'ack failed'); END`); err != nil {
				t.Fatal(err)
			}
			if _, err := room.repo.SendMessage(room.ctx, room.actor, request); err == nil {
				t.Fatal("send unexpectedly accepted")
			}
			assertString(t, room.store.DB(), "SELECT state FROM mailbox_entries WHERE message_id=? AND recipient_member_id=?", EntryUnread, incoming.Message.ID, room.boot.Human.ID)
			assertCount(t, room.store.DB(), "SELECT count(*) FROM messages", 1)
		})
	}
}

func TestSendAcknowledgeValidation(t *testing.T) {
	room := newRoomFixture(t)
	for _, ids := range [][]string{{}, {"invalid"}, make([]string, maxHistoryLimit+1)} {
		request := basicMessageRequest(room, "invalid-ack", []string{room.boot.Human.ID})
		request.AcknowledgeIDs = ids
		if _, err := room.repo.SendMessage(room.ctx, room.actor, request); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("invalid ack IDs accepted: %v", err)
		}
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM messages", 0)
}

func TestSendAcknowledgmentsBudgetRefusalIsAtomic(t *testing.T) {
	room := newRoomFixture(t)
	incoming := mustSend(t, room, basicMessageRequest(room, "budget-incoming", []string{room.boot.Human.ID}))
	request := basicMessageRequest(room, "large-ack-receipt", []string{room.boot.Human.ID})
	request.AcknowledgeIDs = []string{incoming.Message.ID}
	for i := 0; i < 99; i++ {
		request.AcknowledgeIDs = append(request.AcknowledgeIDs, fmt.Sprintf("msg_%025d0", i))
	}
	room.repo.settings.UpdateForTest(func(s *settings.Settings) { s.MaxToolResultBytes = 4000 })
	_, err := room.repo.SendMessage(room.ctx, room.actor, request)
	var tooLarge *ErrMessageTooLarge
	if !errors.As(err, &tooLarge) || tooLarge.Setting != "max_tool_result_bytes" {
		t.Fatalf("ack receipt budget = %v", err)
	}
	assertString(t, room.store.DB(), "SELECT state FROM mailbox_entries WHERE message_id=? AND recipient_member_id=?", EntryUnread, incoming.Message.ID, room.boot.Human.ID)
	assertCount(t, room.store.DB(), "SELECT count(*) FROM messages", 1)
	assertCount(t, room.store.DB(), "SELECT count(*) FROM message_send_receipts", 0)
}

func TestCoordinatorDismissalAuthority(t *testing.T) {
	room := newRoomFixture(t)
	coordinator := mustAttachAgent(t, room, "dismiss-coordinator")
	worker := mustAttachAgent(t, room, "dismiss-worker")
	target := mustAttachAgent(t, room, "dismiss-target")
	if _, err := room.repo.SetAgentProfile(room.ctx, room.actor, coordinator.Member.ID, coordinator.Member.Revision, ProfileCoordinator); err != nil {
		t.Fatal(err)
	}
	if _, err := dismissMember(room, ActorFromSession(worker.Issued.Session), target.Member.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("worker dismissal = %v", err)
	}
	if _, err := dismissMember(room, ActorFromSession(coordinator.Issued.Session), room.boot.Human.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("human dismissal = %v", err)
	}
	if _, err := dismissMember(room, ActorFromSession(coordinator.Issued.Session), target.Member.ID); err != nil {
		t.Fatal(err)
	}
}
