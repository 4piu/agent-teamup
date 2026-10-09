package chat

import (
	"database/sql"
	"errors"
	"testing"
)

func pinOf(attachment AgentAttachment) *PinnedMember {
	return &PinnedMember{MemberID: attachment.Member.ID, AuthorityEpoch: attachment.Member.AuthorityEpoch}
}

// The C1 barrier: M1 loses contact, is dismissed, J2 admits M2 for the same
// subject, and M1's delayed reconnect is refused before any lease.
func TestPinnedReconnectNeverAttachesTheReplacement(t *testing.T) {
	room := newRoomFixture(t)
	first := mustAttachAgent(t, room, "barrier")
	pin := pinOf(first)
	if pin.AuthorityEpoch != 1 {
		t.Fatalf("attach epoch = %d", pin.AuthorityEpoch)
	}
	if _, err := room.repo.CloseSession(room.ctx, first.Issued.Handle); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.DismissMember(room.ctx, room.actor, first.Member.ID); err != nil {
		t.Fatal(err)
	}
	enableDismissedRejoin(t, room)
	replacement := mustRejoinAgent(t, room, "barrier", "j2")
	if replacement.Member.ID == first.Member.ID {
		t.Fatal("rejoin revived M1")
	}
	sessionsBefore := queryCount(t, room.store.DB(), "SELECT count(*) FROM logical_sessions")

	delayed := testAgentRequest("barrier")
	delayed.PinnedMember = pin
	if _, err := room.repo.ReattachAgentSession(room.ctx, delayed); !errors.Is(err, ErrMemberDismissed) {
		t.Fatalf("M1's delayed reconnect = %v", err)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM logical_sessions", sessionsBefore)

	// J1 replay names M1, never M2.
	if replay := mustEnroll(t, room, testJoin("barrier", "fixture-join")); replay.Outcome != JoinDismissed || replay.Member.ID != first.Member.ID {
		t.Fatalf("J1 replay = %#v", replay)
	}
	// M2's own pin reconnects M2.
	if _, err := room.repo.CloseSession(room.ctx, replacement.Issued.Handle); err != nil {
		t.Fatal(err)
	}
	own := testAgentRequest("barrier")
	own.PinnedMember = pinOf(replacement)
	if again, err := room.repo.ReattachAgentSession(room.ctx, own); err != nil || again.Member.ID != replacement.Member.ID {
		t.Fatalf("M2 pinned reconnect = %#v, %v", again.Member, err)
	}
}

func TestPinnedReconnectValidatesTheExactIncarnation(t *testing.T) {
	room := newRoomFixture(t)
	attached := mustAttachAgent(t, room, "pinned")
	other := mustAttachAgent(t, room, "other")
	for _, handle := range []AgentAttachment{attached, other} {
		if _, err := room.repo.CloseSession(room.ctx, handle.Issued.Handle); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name string
		pin  PinnedMember
		want error
	}{
		{"stale epoch", PinnedMember{attached.Member.ID, 2}, ErrMemberDismissed},
		{"unknown member", PinnedMember{"mem_00000000000000000000000009", 1}, ErrMemberDismissed},
		{"another conversation's member", PinnedMember{other.Member.ID, 1}, ErrInvalidRequest},
		{"the human", PinnedMember{room.boot.Human.ID, 1}, ErrInvalidRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := testAgentRequest("pinned")
			pin := tc.pin
			request.PinnedMember = &pin
			before := queryCount(t, room.store.DB(), "SELECT count(*) FROM logical_sessions")
			if _, err := room.repo.ReattachAgentSession(room.ctx, request); !errors.Is(err, tc.want) {
				t.Fatalf("reattach = %v, want %v", err, tc.want)
			}
			assertCount(t, room.store.DB(), "SELECT count(*) FROM logical_sessions", before)
		})
	}
	request := testAgentRequest("pinned")
	request.PinnedMember = pinOf(attached)
	if again, err := room.repo.ReattachAgentSession(room.ctx, request); err != nil || again.Member.ID != attached.Member.ID {
		t.Fatalf("exact pin = %#v, %v", again.Member, err)
	}
}

// Every session-authorizing site compares the session's recorded epoch with
// the member's current one. Dismissal also revokes the session, so the stale
// epoch is forced here on an otherwise valid row to exercise each check alone.
func TestStaleEpochIsRejectedAtEverySessionSite(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "stale")
	promoted, err := room.repo.SetAgentProfile(room.ctx, room.actor, agent.Member.ID, agent.Member.Revision, ProfileCoordinator)
	if err != nil || promoted.Profile != ProfileCoordinator {
		t.Fatalf("promote = %#v, %v", promoted, err)
	}
	snapshot := agent.Issued.Session
	actor := ActorFromSession(snapshot)

	inTx := func(check func(*sql.Tx) error) error {
		return room.repo.withWrite(room.ctx, check)
	}
	sites := []struct {
		name  string
		check func() error
		stale error // nil: any rejection
	}{
		{"delivery agent", func() error {
			return inTx(func(tx *sql.Tx) error { return room.repo.authorizeDeliveryAgentTx(room.ctx, tx, snapshot) })
		}, nil},
		{"message sender", func() error {
			return inTx(func(tx *sql.Tx) error { _, err := room.repo.authorizeMessageSender(room.ctx, tx, actor); return err })
		}, ErrMemberDismissed},
		{"redelivery actor", func() error {
			return inTx(func(tx *sql.Tx) error {
				_, err := room.repo.authorizeRedeliveryActorTx(room.ctx, tx, actor)
				return err
			})
		}, ErrMemberDismissed},
		{"room admin", func() error {
			return inTx(func(tx *sql.Tx) error { return room.repo.authorizeRoomAdmin(room.ctx, tx, actor, false) })
		}, ErrMemberDismissed},
		{"durable session", func() error { return room.repo.validateDurableSessionLocked(room.ctx, snapshot) }, ErrSessionFence},
		{"live presence", func() error {
			online, err := room.repo.onlineMemberIDsLocked(room.ctx, room.store.DB())
			if err != nil {
				return err
			}
			if !online[agent.Member.ID] {
				return ErrSessionFence
			}
			return nil
		}, ErrSessionFence},
	}
	for _, site := range sites {
		if err := site.check(); err != nil {
			t.Fatalf("%s rejected a current session: %v", site.name, err)
		}
	}
	if _, err := room.store.DB().Exec("UPDATE members SET authority_epoch = authority_epoch + 1 WHERE member_id = ?", agent.Member.ID); err != nil {
		t.Fatal(err)
	}
	for _, site := range sites {
		err := site.check()
		if err == nil || site.stale != nil && !errors.Is(err, site.stale) {
			t.Errorf("%s with a stale epoch = %v, want %v", site.name, err, site.stale)
		}
	}
	// Heartbeat renews only a current-epoch session.
	if _, err := room.repo.Heartbeat(room.ctx, agent.Issued.Handle); err == nil {
		t.Error("heartbeat renewed a stale-epoch session")
	}
}
