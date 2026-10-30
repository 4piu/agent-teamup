package chat

import (
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/session"
)

func TestCheckSessionLockedSteps(t *testing.T) {
	for _, name := range []string{"valid", "empty", "pending", "missing", "expired", "closed", "role", "member", "no-member", "dismissed", "epoch", "current", "operator", "unattached"} {
		t.Run(name, func(t *testing.T) {
			room := newRoomFixture(t)
			a := mustAttachAgent(t, room, "check")
			actor := ActorFromSession(a.Issued.Session)
			switch name {
			case "empty":
				actor.SessionID = ""
			case "pending":
				room.repo.pendingTerminals[actor.SessionID] = a.Issued.Session
			case "missing":
				actor.SessionID = "ses_00000000000000000000000000"
			case "expired":
				room.clock.Advance(90 * time.Second)
			case "closed":
				room.sessions.Close(a.Issued.Handle)
			case "role":
				actor.Role = "operator"
			case "member":
				actor.MemberID = room.boot.Human.ID
			case "no-member":
				issued, err := room.sessions.Issue(session.IssueRequest{Role: session.RoleAgent, ActingMemberID: "mem_00000000000000000000000004", MemberEpoch: 1})
				if err != nil {
					t.Fatal(err)
				}
				actor = ActorFromSession(issued.Session)
			case "dismissed":
				if _, err := room.store.DB().Exec(`UPDATE members SET status='dismissed',dismissed_at_us=updated_at_us WHERE member_id=?`, a.Member.ID); err != nil {
					t.Fatal(err)
				}
			case "epoch":
				if _, err := room.store.DB().Exec(`UPDATE members SET authority_epoch=authority_epoch+1 WHERE member_id=?`, a.Member.ID); err != nil {
					t.Fatal(err)
				}
			case "current":
				if !room.sessions.ClaimAgent(a.Member.ID, "ses_00000000000000000000000000", a.Issued.Session.ID) {
					t.Fatal("claim")
				}
			case "operator":
				actor = room.actor
			case "unattached":
				issued, err := room.repo.IssueOperatorSession(room.ctx, false)
				if err != nil {
					t.Fatal(err)
				}
				actor = ActorFromSession(issued.Session)
			}
			room.repo.mu.Lock()
			defer room.repo.mu.Unlock()
			tx, err := room.store.DB().BeginTx(room.ctx, &sql.TxOptions{ReadOnly: true})
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			facts, ok, err := room.repo.checkSessionLocked(room.ctx, tx, actor)
			if err != nil {
				t.Fatal(err)
			}
			wantOK := true
			switch name {
			case "empty", "pending", "missing", "expired", "closed", "role", "member":
				wantOK = false
			}
			if ok != wantOK {
				t.Fatalf("ok=%v, want %v", ok, wantOK)
			}
			if !ok {
				return
			}
			if facts.Session.ID != actor.SessionID {
				t.Fatal("wrong session")
			}
			switch name {
			case "unattached", "no-member":
				if facts.Member != nil {
					t.Fatalf("unexpected member %#v", facts.Member)
				}
			case "operator":
				if facts.Member == nil || facts.Member.Kind != MemberHuman || facts.Current || facts.EpochCurrent {
					t.Fatalf("operator facts %#v", facts)
				}
			default:
				if facts.Member == nil || facts.Member.ID != a.Member.ID {
					t.Fatalf("member %#v", facts.Member)
				}
				if facts.Current != (name != "current") || facts.EpochCurrent != (name != "epoch") {
					t.Fatalf("facts %#v", facts)
				}
				if (facts.Member.Membership == MemberDismissed) != (name == "dismissed") {
					t.Fatal("membership fact")
				}
			}
		})
	}
}

func TestSessionCallersKeepRefusalOrder(t *testing.T) {
	for _, name := range []string{"valid", "expired", "current", "epoch", "dismissed", "missing-member", "worker", "operator-only", "operator", "unattached", "pending", "operator-agent", "agent-human"} {
		t.Run(name, func(t *testing.T) {
			room := newRoomFixture(t)
			a := mustAttachAgent(t, room, "caller")
			if _, err := room.store.DB().Exec(`UPDATE agent_members SET profile='coordinator' WHERE member_id=?`, a.Member.ID); err != nil {
				t.Fatal(err)
			}
			actor := ActorFromSession(a.Issued.Session)
			snapshot := a.Issued.Session
			var sendErr, adminErr, presenceErr error
			credential := a.Issued.Handle
			operatorOnly := name == "operator-only"
			switch name {
			case "expired":
				room.clock.Advance(90 * time.Second)
				sendErr = ErrForbidden
				adminErr = ErrForbidden
				presenceErr = ErrSessionFence
			case "current":
				room.sessions.ClaimAgent(a.Member.ID, "ses_00000000000000000000000000", snapshot.ID)
				sendErr = ErrSessionFence
				adminErr = ErrForbidden
				presenceErr = ErrSessionFence
			case "epoch":
				if _, err := room.store.DB().Exec(`UPDATE members SET authority_epoch=2 WHERE member_id=?`, a.Member.ID); err != nil {
					t.Fatal(err)
				}
				sendErr = ErrMemberDismissed
				adminErr = ErrMemberDismissed
				presenceErr = ErrSessionFence
			case "dismissed":
				if _, err := room.store.DB().Exec(`UPDATE members SET status='dismissed',dismissed_at_us=updated_at_us WHERE member_id=?`, a.Member.ID); err != nil {
					t.Fatal(err)
				}
				sendErr = ErrForbidden
				adminErr = ErrForbidden
				presenceErr = ErrSessionFence
			case "pending":
				room.repo.pendingTerminals[snapshot.ID] = snapshot
				sendErr, adminErr, presenceErr = ErrForbidden, ErrForbidden, ErrSessionFence
			case "worker":
				if _, err := room.store.DB().Exec(`UPDATE agent_members SET profile='worker' WHERE member_id=?`, a.Member.ID); err != nil {
					t.Fatal(err)
				}
				adminErr = ErrForbidden
			case "operator-only":
				adminErr = ErrForbidden
			case "missing-member", "operator-agent", "agent-human":
				role, member, epoch := session.RoleAgent, "mem_00000000000000000000000004", int64(1)
				switch name {
				case "missing-member":
					sendErr, adminErr, presenceErr = ErrForbidden, ErrForbidden, ErrSessionFence
				case "operator-agent":
					role, member, epoch = session.RoleOperator, a.Member.ID, 0
					sendErr = ErrForbidden
				case "agent-human":
					member = room.boot.Human.ID
					sendErr, adminErr = ErrSessionFence, ErrForbidden
				}
				issued, err := room.sessions.Issue(session.IssueRequest{Role: role, ActingMemberID: member, MemberEpoch: epoch})
				if err != nil {
					t.Fatal(err)
				}
				if role == session.RoleAgent {
					room.sessions.ClaimAgent(member, issued.Session.ID, "")
				}
				actor, snapshot, credential = ActorFromSession(issued.Session), issued.Session, issued.Handle
			case "operator":
				actor = room.actor
				snapshot, credential = room.operator.Session, room.operator.Handle
			case "unattached":
				issued, err := room.repo.IssueOperatorSession(room.ctx, false)
				if err != nil {
					t.Fatal(err)
				}
				actor = ActorFromSession(issued.Session)
				snapshot, credential = issued.Session, issued.Handle
				sendErr = ErrForbidden
			}
			room.repo.mu.Lock()
			tx, err := room.store.DB().BeginTx(room.ctx, &sql.TxOptions{ReadOnly: true})
			if err != nil {
				t.Fatal(err)
			}
			_, err = room.repo.authorizeMessageSender(room.ctx, tx, actor)
			if !errors.Is(err, sendErr) {
				t.Fatalf("send=%v want %v", err, sendErr)
			}
			if err = room.repo.authorizeRoomAdmin(room.ctx, tx, actor, operatorOnly); !errors.Is(err, adminErr) {
				t.Fatalf("admin=%v want %v", err, adminErr)
			}
			tx.Rollback()
			if err = room.repo.validateDurableSessionLocked(room.ctx, snapshot); !errors.Is(err, presenceErr) {
				t.Fatalf("presence=%v want %v", err, presenceErr)
			}
			room.repo.mu.Unlock()
			_, err = room.repo.Heartbeat(room.ctx, credential)
			wantRenew := presenceErr
			if name == "expired" {
				wantRenew = session.ErrSessionExpired
			}
			if !errors.Is(err, wantRenew) {
				t.Fatalf("renew=%v want %v", err, wantRenew)
			}
			if errors.Is(wantRenew, ErrSessionFence) {
				assertSessionStatus(t, room.sessions, snapshot.ID, session.StatusRevoked)
			}
		})
	}
}

func TestCheckSessionLockedDatabaseError(t *testing.T) {
	room := newRoomFixture(t)
	a := mustAttachAgent(t, room, "db-error")
	tx, err := room.store.DB().BeginTx(room.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	room.repo.mu.Lock()
	defer room.repo.mu.Unlock()
	if _, ok, err := room.repo.checkSessionLocked(room.ctx, tx, ActorFromSession(a.Issued.Session)); ok || !errors.Is(err, sql.ErrTxDone) {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
}

func TestRenewalLastSeenThrottleAndWriteFailure(t *testing.T) {
	room := newRoomFixture(t)
	a := mustAttachAgent(t, room, "last-seen")
	read := func() int64 {
		t.Helper()
		var value int64
		if err := room.store.DB().QueryRow(`SELECT last_online_at_us FROM members WHERE member_id=?`, a.Member.ID).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	renew := func() session.Session {
		t.Helper()
		snapshot, err := room.repo.Heartbeat(room.ctx, a.Issued.Handle)
		if err != nil {
			t.Fatal(err)
		}
		return snapshot
	}
	first := renew()
	initial := read()
	if initial != room.clock.Now().UnixMicro() {
		t.Fatalf("first renewal last-seen=%d", initial)
	}
	// Exactly the recommendation is still throttled: the predicate is strict <.
	room.clock.Advance(room.sessions.HeartbeatRecommendation())
	renew()
	if got := read(); got != initial {
		t.Fatalf("boundary write=%d want %d", got, initial)
	}
	room.clock.Advance(time.Microsecond)
	renew()
	updated := read()
	if updated != room.clock.Now().UnixMicro() {
		t.Fatalf("old timestamp not advanced: %d", updated)
	}
	if _, err := room.store.DB().Exec(`CREATE TRIGGER fail_renewal_last_seen BEFORE UPDATE OF last_online_at_us ON members BEGIN SELECT RAISE(FAIL,'fixture last-seen write'); END`); err != nil {
		t.Fatal(err)
	}
	room.clock.Advance(room.sessions.HeartbeatRecommendation() + time.Microsecond)
	renewed := renew()
	if !renewed.ExpiresAt.After(first.ExpiresAt) {
		t.Fatal("lease did not advance")
	}
	if got := read(); got != updated {
		t.Fatalf("failed write changed last-seen=%d", got)
	}
	if _, err := room.repo.LookupSession(room.ctx, a.Issued.Handle); err != nil {
		t.Fatalf("last-seen failure ended session: %v", err)
	}
	if _, err := room.store.DB().Exec(`DROP TRIGGER fail_renewal_last_seen`); err != nil {
		t.Fatal(err)
	}
	renew()
	if got := read(); got != room.clock.Now().UnixMicro() {
		t.Fatalf("retry not recorded: %d", got)
	}
}
