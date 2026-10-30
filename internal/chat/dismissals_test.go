package chat

import (
	"errors"
	"fmt"
	"github.com/4piu/agent-teamup/internal/session"
	"testing"
)

func dismissRequest(member Member, key string, deleteNative bool) DismissRequest {
	return DismissRequest{MemberID: member.ID, ExpectedRevision: member.Revision, Confirm: true, DeleteNativeSession: deleteNative, IdempotencyKey: key}
}

// C1 §6.1: a fault after any step of the cutoff rolls the whole dismissal back.
func TestDismissalCutoffIsAtomic(t *testing.T) {
	for _, step := range cutoffSteps {
		t.Run(step, func(t *testing.T) {
			room := newRoomFixture(t)
			agent := mustAttachAgent(t, room, "atomic-"+step)
			unread := simplifiedSend(t, room, agent.Member.ID, "atomic-unread-"+step, "normal", "")
			injected := fmt.Errorf("injected fault after %s", step)
			room.repo.cutoffFault = func(at string) error {
				if at == step {
					return injected
				}
				return nil
			}
			if _, err := room.repo.DismissMember(room.ctx, room.actor, dismissRequest(agent.Member, "atomic", false)); !errors.Is(err, injected) {
				t.Fatalf("dismiss = %v", err)
			}
			db := room.store.DB()
			assertCountArgs(t, db, "SELECT count(*) FROM members WHERE member_id = ? AND status = 'active' AND authority_epoch = 1", 1, agent.Member.ID)
			assertCountArgs(t, db, "SELECT count(*) FROM agent_members WHERE member_id = ? AND retired_at_us IS NULL", 1, agent.Member.ID)
			assertSessionStatus(t, room.sessions, agent.Issued.Session.ID, session.StatusActive)
			if room.sessions.CurrentAgent(agent.Member.ID) != agent.Issued.Session.ID {
				t.Fatal("rollback lost current agent")
			}
			assertCountArgs(t, db, "SELECT count(*) FROM channel_cohort_members WHERE member_id = ?", 1, agent.Member.ID)
			assertString(t, db, "SELECT CASE WHEN seen_at_us IS NULL THEN 'unseen' ELSE 'seen' END FROM message_receipts WHERE message_id = ?", "unseen", unread.Message.ID)
			for _, table := range []string{"member_dismissals", "member_control_requests"} {
				assertCount(t, db, "SELECT count(*) FROM "+table, 0)
			}
			if _, err := room.sessions.Authenticate(agent.Issued.Handle); err != nil {
				t.Fatalf("the rolled-back dismissal revoked the session: %v", err)
			}

			// Without the fault the same request commits.
			room.repo.cutoffFault = nil
			if outcome, err := room.repo.DismissMember(room.ctx, room.actor, dismissRequest(agent.Member, "atomic", false)); err != nil || outcome.Result != DismissalDismissed {
				t.Fatalf("dismiss after fault = %#v, %v", outcome, err)
			}
		})
	}
}

// After the cutoff every old-incarnation effect fails.
func TestDismissalCutsOffEveryOldEffect(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "cutoff")
	created, err := room.repo.CreateChannel(room.ctx, room.actor, "archived-key", "archived", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := room.store.DB().Exec("INSERT INTO channel_cohort_members(channel_id, member_id, added_at_us) VALUES(?, ?, 1)", created.Channel.ID, agent.Member.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.ArchiveChannel(room.ctx, room.actor, created.Channel.ID, created.Channel.Revision); err != nil {
		t.Fatal(err)
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM channel_cohort_members WHERE member_id = ?", 2, agent.Member.ID)
	outcome, err := room.repo.DismissMember(room.ctx, room.actor, dismissRequest(agent.Member, "cutoff", false))
	if err != nil || outcome.Member.AuthorityEpoch != 2 {
		t.Fatalf("dismiss = %#v, %v", outcome, err)
	}
	if _, err := room.repo.Heartbeat(room.ctx, agent.Issued.Handle); err == nil {
		t.Error("heartbeat after dismissal")
	}
	actor := ActorFromSession(agent.Issued.Session)
	if _, err := room.repo.SendMessage(room.ctx, actor, SendMessageRequest{IdempotencyKey: "after", ChannelID: room.boot.Global.ID, ContentFormat: "text/plain", ContentText: "hi"}); err == nil {
		t.Error("send after dismissal")
	}
	if _, err := room.repo.ReattachAgentSession(room.ctx, testAgentRequest("cutoff")); !errors.Is(err, ErrMemberDismissed) {
		t.Errorf("attach after dismissal = %v", err)
	}

	// Cohorts of archived channels are removed too (Q3).
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM channel_cohort_members WHERE member_id = ?", 0, agent.Member.ID)
}

// C1 §6.3 and §6.5b: replay before the revision check, conflicts, options.
func TestDismissalReplayIsExactAndOptionsAreNotUpgraded(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "replay")
	first, err := room.repo.DismissMember(room.ctx, room.actor, dismissRequest(agent.Member, "k1", false))
	if err != nil || first.Replayed {
		t.Fatal(err)
	}
	// The exact retry carries the now-stale revision and returns the record.
	retry, err := room.repo.DismissMember(room.ctx, room.actor, dismissRequest(agent.Member, "k1", false))
	if err != nil || !retry.Replayed || string(retry.Response) != string(first.Response) {
		t.Fatalf("retry = %#v, %v", retry, err)
	}
	if _, err := room.repo.DismissMember(room.ctx, room.actor, dismissRequest(agent.Member, "k1", true)); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("conflicting retry = %v", err)
	}
	current, err := room.repo.GetMember(room.ctx, agent.Member.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, deleteNative := range []bool{true, false} {
		_, err = room.repo.DismissMember(room.ctx, room.actor, dismissRequest(current, fmt.Sprintf("new-%t", deleteNative), deleteNative))
		requireWorkerError(t, err, "member_removed")
	}
	if again, err := room.repo.DismissMember(room.ctx, room.actor, dismissRequest(agent.Member, "k1", false)); err != nil || string(again.Response) != string(first.Response) {
		t.Fatalf("original replay after later requests = %#v, %v", again, err)
	}
	assertCountArgs(t, room.store.DB(), "SELECT authority_epoch FROM members WHERE member_id = ?", 2, agent.Member.ID)
	assertCount(t, room.store.DB(), "SELECT count(*) FROM member_dismissals", 1)
}

// C1 §6.8: an unconfirmed or stale request has no effect.
func TestDismissalNeedsConfirmationAndTheCurrentRevision(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "confirm")
	unconfirmed := dismissRequest(agent.Member, "c1", false)
	unconfirmed.Confirm = false
	if _, err := room.repo.DismissMember(room.ctx, room.actor, unconfirmed); !errors.Is(err, ErrConfirmationRequired) {
		t.Fatalf("unconfirmed = %v", err)
	}
	stale := dismissRequest(agent.Member, "c2", false)
	stale.ExpectedRevision++
	if _, err := room.repo.DismissMember(room.ctx, room.actor, stale); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("stale = %v", err)
	}
	if _, err := room.repo.DismissMember(room.ctx, room.actor, dismissRequest(room.boot.Human, "c3", false)); !errors.Is(err, ErrForbidden) {
		t.Fatalf("human target = %v", err)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM member_dismissals", 0)
	assertCount(t, room.store.DB(), "SELECT count(*) FROM member_control_requests", 0)
}

// C1 §6.7 and Q4: leave returns its response once; a managed leave owes a
// remove for its exact binding; leave then dismiss gives one record.
func TestLeaveIsFinalAndOnce(t *testing.T) {
	room := newRoomFixture(t)
	managed := mustAttachAgent(t, room, "leaver")
	actor := ActorFromSession(managed.Issued.Session)
	left, err := room.repo.LeaveRoom(room.ctx, actor, "leave-1")
	if err != nil || left.Result != DismissalDismissed || left.Cleanup != CleanupNone || left.Member.AuthorityEpoch != 2 {
		t.Fatalf("leave = %#v, %v", left, err)
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM member_dismissals WHERE dismissal_id = ? AND kind = 'leave' AND revision_confirmed IS NULL", 1, left.DismissalID)
	// The session is revoked in the same commit: the next call fails.
	if _, err := room.repo.LeaveRoom(room.ctx, actor, "leave-1"); err == nil {
		t.Fatal("a second leave call succeeded")
	}
	// A later admin dismissal finds the one record and advances nothing.
	current, err := room.repo.GetMember(room.ctx, managed.Member.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = room.repo.DismissMember(room.ctx, room.actor, dismissRequest(current, "after-leave", false))
	requireWorkerError(t, err, "member_removed")
	assertCountArgs(t, room.store.DB(), "SELECT authority_epoch FROM members WHERE member_id = ?", 2, managed.Member.ID)
	if _, err := room.repo.LeaveRoom(room.ctx, room.actor, "operator-leave"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("operator leave = %v", err)
	}
}
