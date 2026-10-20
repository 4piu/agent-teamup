package chat

import (
	"database/sql"
	"testing"
)

// C-23: what a release (resume) announces again. A wake that covered an entry before the Pause may have started a turn
// that failed and read nothing, so ManagedRelease uncovers what is still unread; it leaves everything else alone.

type releaseRoom struct {
	*wakeRoom
	service ManagedServiceActor
}

func newReleaseRoom(t *testing.T) *releaseRoom {
	t.Helper()
	room := newWakeRoom(t)
	return &releaseRoom{wakeRoom: room, service: installManagedServiceFixture(t, room.roomFixture)}
}

func (room *releaseRoom) pause(t *testing.T) {
	t.Helper()
	if _, err := room.repo.ManagedFence(room.ctx, room.service, room.agent.Member.ID, ManagedFenceRequest{OperationToken: "pause-cover"}); err != nil {
		t.Fatal(err)
	}
}

func (room *releaseRoom) release(t *testing.T) ManagedFenceResult {
	t.Helper()
	result, err := room.repo.ManagedRelease(room.ctx, room.service, room.agent.Member.ID, ManagedFenceRequest{ExpectedRevision: 1, OperationToken: "pause-cover"})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func coveredAt(t *testing.T, db *sql.DB, query string, arguments ...any) (int64, bool) {
	t.Helper()
	var at sql.NullInt64
	if err := db.QueryRow(query, arguments...).Scan(&at); err != nil {
		t.Fatal(err)
	}
	return at.Int64, at.Valid
}

func (room *releaseRoom) entryCover(t *testing.T, messageID string) (int64, bool) {
	t.Helper()
	return coveredAt(t, room.store.DB(), `SELECT wake_covered_at_us FROM mailbox_entries WHERE message_id = ? AND recipient_member_id = ?`, messageID, room.agent.Member.ID)
}

// C-23.1: an acknowledged entry stays covered across a release, and only the still-unread one is announced again.
func TestReleaseKeepsAnAcknowledgedEntryCoveredAndAnnouncesOnlyTheUnreadOne(t *testing.T) {
	room := newReleaseRoom(t)
	acknowledged := room.send(t, "covered-then-acknowledged", "normal")
	unread := room.send(t, "covered-and-unread", "normal")
	if got := room.wakes(t); len(got) == 0 {
		t.Fatal("admission did not wake the member")
	}
	actor := ActorFromSession(room.agent.Issued.Session)
	if _, err := room.repo.AcknowledgeInbox(room.ctx, actor, room.agent.Member.ID, []string{acknowledged.Message.ID}); err != nil {
		t.Fatal(err)
	}
	before, coveredBefore := room.entryCover(t, acknowledged.Message.ID)
	if !coveredBefore {
		t.Fatal("the acknowledged entry was never covered")
	}
	if _, covered := room.entryCover(t, unread.Message.ID); !covered {
		t.Fatal("the unread entry was never covered")
	}
	room.pause(t)
	room.release(t)
	after, coveredAfter := room.entryCover(t, acknowledged.Message.ID)
	if !coveredAfter || after != before {
		t.Fatalf("the acknowledged entry's coverage changed across the release: %v -> %v (covered %v)", before, after, coveredAfter)
	}
	wakes := room.wakes(t)
	if len(wakes) != 1 || wakes[0].Reason != WakeReasonReset || wakes[0].UnreadTotal != 1 {
		t.Fatalf("release wakes = %#v, want one reset wake for the single unread entry", wakes)
	}
}

// C-23.2: a covered unread notice is uncovered on release and announced; an acknowledged notice is left unchanged.
func TestReleaseUncoversAnUnreadNoticeAndLeavesAnAcknowledgedOneUnchanged(t *testing.T) {
	room := newReleaseRoom(t)
	for _, name := range []string{"notice-unread", "notice-acknowledged"} {
		other := mustAttachAgent(t, room.roomFixture, name)
		request := basicMessageRequest(room.roomFixture, "to-"+name, []string{other.Member.ID})
		if _, err := room.repo.SendMessage(room.ctx, ActorFromSession(room.agent.Issued.Session), request); err != nil {
			t.Fatal(err)
		}
		if _, err := dismissMember(room.roomFixture, room.roomFixture.actor, other.Member.ID); err != nil {
			t.Fatal(err)
		}
	}
	if got := room.wakes(t); len(got) == 0 {
		t.Fatal("the notices did not wake the member")
	}
	page := room.readInboxFiltered(t, InboxFilter{})
	if len(page.Notices) != 2 {
		t.Fatalf("inbox notices = %#v", page.Notices)
	}
	unreadID, acknowledgedID := page.Notices[0].ID, page.Notices[1].ID
	// A read notice is acknowledged; the other stays unread though a wake covered it.
	if _, err := room.repo.AcknowledgeInbox(room.ctx, ActorFromSession(room.agent.Issued.Session), room.agent.Member.ID, []string{acknowledgedID}); err != nil {
		t.Fatal(err)
	}
	if _, err := room.store.DB().Exec(`UPDATE mailbox_notices SET wake_covered_at_us = 5 WHERE notice_id IN (?, ?)`, unreadID, acknowledgedID); err != nil {
		t.Fatal(err)
	}
	cover := func(id string) (int64, bool) {
		return coveredAt(t, room.store.DB(), `SELECT wake_covered_at_us FROM mailbox_notices WHERE notice_id = ?`, id)
	}
	room.pause(t)
	if _, covered := cover(unreadID); !covered {
		t.Fatal("the fence uncovered a notice")
	}
	room.release(t)
	if room.queryNoticeState(t, unreadID) != "unread" || room.queryNoticeState(t, acknowledgedID) == "unread" {
		t.Fatal("the notices' states changed")
	}
	// The reset wake announced the unread notice and covered it afresh, so its coverage time is new.
	if at, covered := cover(unreadID); !covered || at == 5 {
		t.Fatalf("the unread notice was not uncovered and announced again: %v covered=%v", at, covered)
	}
	if at, covered := cover(acknowledgedID); !covered || at != 5 {
		t.Fatalf("the acknowledged notice's coverage changed: %v covered=%v", at, covered)
	}
	wakes := room.wakes(t)
	if len(wakes) != 1 || wakes[0].Reason != WakeReasonReset || wakes[0].UnreadNotices != 1 {
		t.Fatalf("release wakes = %#v, want one reset wake announcing the single unread notice", wakes)
	}
}

func (room *releaseRoom) queryNoticeState(t *testing.T, id string) string {
	t.Helper()
	var state string
	if err := room.store.DB().QueryRow(`SELECT state FROM mailbox_notices WHERE notice_id = ?`, id).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

// C-23.3: a release and its idempotent replay emit exactly one reset announcement.
func TestReleaseAndItsReplayEmitExactlyOneResetAnnouncement(t *testing.T) {
	room := newReleaseRoom(t)
	room.send(t, "announced-once", "normal")
	room.wakes(t)
	room.pause(t)
	first := room.release(t)
	replay := room.release(t)
	if first.Replayed || !replay.Replayed {
		t.Fatalf("first replayed=%v, replay replayed=%v", first.Replayed, replay.Replayed)
	}
	wakes := room.wakes(t)
	if len(wakes) != 1 || wakes[0].Reason != WakeReasonReset || wakes[0].UnreadTotal != 1 {
		t.Fatalf("release plus replay wakes = %#v, want exactly one reset announcement", wakes)
	}
}
