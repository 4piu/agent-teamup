package chat

import (
	"database/sql"
	"errors"
	"testing"
	"time"
)

func sessionColumn(t *testing.T, room *roomFixture, query string, args ...any) sql.NullString {
	t.Helper()
	var value sql.NullString
	if err := room.store.DB().QueryRow(query, args...).Scan(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

// AT-71 K1: each room action names the logical session that took it, written
// from the authenticated actor at the two insert sites.
func TestRoomActionSessionsAreWrittenAtBothSites(t *testing.T) {
	room := newRoomFixture(t)
	worker := mustAttachAgent(t, room, "room-actions-writer")
	workerActor := ActorFromSession(worker.Issued.Session)
	sent, err := room.repo.SendMessage(room.ctx, workerActor, basicMessageRequest(room, "agent-sent", []string{room.boot.Human.ID}))
	if err != nil {
		t.Fatal(err)
	}
	if got := sessionColumn(t, room, `SELECT sender_session_id FROM messages WHERE message_id=?`, sent.Message.ID); got.String != worker.Issued.Session.ID {
		t.Fatalf("agent message session = %v, want %s", got, worker.Issued.Session.ID)
	}
	received := mustSend(t, room, basicMessageRequest(room, "operator-sent", []string{worker.Member.ID}))
	if got := sessionColumn(t, room, `SELECT sender_session_id FROM messages WHERE message_id=?`, received.Message.ID); got.String != room.actor.SessionID {
		t.Fatalf("operator message session = %v, want %s", got, room.actor.SessionID)
	}
	if got := sessionColumn(t, room, `SELECT acknowledged_by_session_id FROM mailbox_entries WHERE message_id=? AND recipient_member_id=?`,
		received.Message.ID, worker.Member.ID); got.Valid {
		t.Fatalf("unread entry already names an acknowledging session: %v", got)
	}
	if _, err := room.repo.AcknowledgeInbox(room.ctx, workerActor, worker.Member.ID, []string{received.Message.ID}); err != nil {
		t.Fatal(err)
	}
	if got := sessionColumn(t, room, `SELECT acknowledged_by_session_id FROM mailbox_entries WHERE message_id=? AND recipient_member_id=?`,
		received.Message.ID, worker.Member.ID); got.String != worker.Issued.Session.ID {
		t.Fatalf("acknowledging session = %v, want %s", got, worker.Issued.Session.ID)
	}
}

func TestRoomActionsPageBothListsWithinTheWindow(t *testing.T) {
	room := newRoomFixture(t)
	worker := mustAttachAgent(t, room, "room-actions-worker")
	workerActor := ActorFromSession(worker.Issued.Session)
	start := room.clock.Now().UnixMicro()
	var sentIDs []string
	for _, key := range []string{"s1", "s2", "s3"} {
		room.clock.Advance(time.Second)
		result, err := room.repo.SendMessage(room.ctx, workerActor, basicMessageRequest(room, key, []string{room.boot.Human.ID}))
		if err != nil {
			t.Fatal(err)
		}
		sentIDs = append(sentIDs, result.Message.ID)
	}
	var ackIDs []string
	for _, key := range []string{"r1", "r2"} {
		room.clock.Advance(time.Second)
		ackIDs = append(ackIDs, mustSend(t, room, basicMessageRequest(room, key, []string{worker.Member.ID})).Message.ID)
	}
	room.clock.Advance(time.Second)
	if _, err := room.repo.AcknowledgeInbox(room.ctx, workerActor, worker.Member.ID, ackIDs); err != nil {
		t.Fatal(err)
	}
	end := room.clock.Now().UnixMicro()

	first, err := room.repo.ListRoomActions(room.ctx, room.actor, RoomActionsQuery{MemberID: worker.Member.ID, FromUS: start, ToUS: end, Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Sent) != 2 || first.Sent[0].MessageID != sentIDs[0] || first.Sent[1].MessageID != sentIDs[1] ||
		len(first.Acknowledged) != 2 || !first.HasMore || first.NextCursor == "" {
		t.Fatalf("first page = %+v", first)
	}
	for _, item := range first.Sent {
		if item.SessionID == nil || *item.SessionID != worker.Issued.Session.ID {
			t.Fatalf("sent session = %v", item.SessionID)
		}
	}
	for _, item := range first.Acknowledged {
		if item.SessionID == nil || *item.SessionID != worker.Issued.Session.ID {
			t.Fatalf("acknowledged session = %v", item.SessionID)
		}
	}
	second, err := room.repo.ListRoomActions(room.ctx, room.actor, RoomActionsQuery{MemberID: worker.Member.ID, FromUS: start, ToUS: end, Limit: 2, Cursor: first.NextCursor})
	if err != nil || len(second.Sent) != 1 || second.Sent[0].MessageID != sentIDs[2] || len(second.Acknowledged) != 0 || second.HasMore || second.NextCursor != "" {
		t.Fatalf("second page = %+v, %v", second, err)
	}

	// The window is inclusive and bounds both lists: before the
	// acknowledgment, only the sent messages appear.
	window, err := room.repo.ListRoomActions(room.ctx, room.actor, RoomActionsQuery{MemberID: worker.Member.ID, FromUS: start, ToUS: end - int64(time.Second/time.Microsecond)})
	if err != nil || len(window.Sent) != 3 || len(window.Acknowledged) != 0 {
		t.Fatalf("window = %+v, %v", window, err)
	}
	// A row written before sessions were recorded has no session.
	if _, err := room.store.DB().Exec(`UPDATE messages SET sender_session_id=NULL WHERE message_id=?`, sentIDs[0]); err != nil {
		t.Fatal(err)
	}
	legacy, err := room.repo.ListRoomActions(room.ctx, room.actor, RoomActionsQuery{MemberID: worker.Member.ID, FromUS: start, ToUS: end})
	if err != nil || len(legacy.Sent) != 3 || legacy.Sent[0].SessionID != nil {
		t.Fatalf("legacy row = %+v, %v", legacy, err)
	}
}

func TestRoomActionsAreForOperatorsAndCoordinatorsOnly(t *testing.T) {
	room := newRoomFixture(t)
	worker := mustAttachAgent(t, room, "room-actions-target")
	coordinator := mustAttachAgent(t, room, "room-actions-coordinator")
	query := RoomActionsQuery{MemberID: worker.Member.ID, FromUS: 0, ToUS: room.clock.Now().UnixMicro()}
	if _, err := room.repo.ListRoomActions(room.ctx, ActorFromSession(worker.Issued.Session), query); !errors.Is(err, ErrForbidden) {
		t.Fatalf("plain agent = %v", err)
	}
	if _, err := room.repo.ListRoomActions(room.ctx, ActorFromSession(coordinator.Issued.Session), query); !errors.Is(err, ErrForbidden) {
		t.Fatalf("worker-profile agent before promotion = %v", err)
	}
	if _, err := room.repo.SetAgentProfile(room.ctx, room.actor, coordinator.Member.ID, coordinator.Member.Revision, ProfileCoordinator); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.ListRoomActions(room.ctx, ActorFromSession(coordinator.Issued.Session), query); err != nil {
		t.Fatalf("coordinator = %v", err)
	}
	for name, bad := range map[string]RoomActionsQuery{
		"reversed window": {MemberID: worker.Member.ID, FromUS: 10, ToUS: 5},
		"negative start":  {MemberID: worker.Member.ID, FromUS: -1, ToUS: 5},
		"limit":           {MemberID: worker.Member.ID, ToUS: 5, Limit: maxHistoryLimit + 1},
		"cursor":          {MemberID: worker.Member.ID, ToUS: 5, Cursor: "ra1.x.0."},
		"member":          {MemberID: "not-a-member", ToUS: 5},
	} {
		if _, err := room.repo.ListRoomActions(room.ctx, room.actor, bad); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("%s = %v", name, err)
		}
	}
	if _, err := room.repo.ListRoomActions(room.ctx, room.actor, RoomActionsQuery{MemberID: "mem_00000000000000000000000000", ToUS: 5}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown member = %v", err)
	}
}
