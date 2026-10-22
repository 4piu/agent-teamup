package chat

import (
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/session"
)

func wakeReportID(t *testing.T) string {
	t.Helper()
	id, err := identity.Generate("wrp")
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestWakeTerminalBeforeReceivedOpensOneDurableIncidentAndDeduplicatesNotice(t *testing.T) {
	room := newWakeRoom(t)
	member, sessionID := room.agent.Member.ID, room.agent.Issued.Session.ID
	room.repo.mu.Lock()
	wakeID, err := room.repo.prepareWakeCorrelationLocked(room.ctx, member, sessionID, WakeNormal)
	room.repo.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	report := WakeReportRequest{ReportID: wakeReportID(t), WakeID: wakeID, Stage: "failed", Reason: "native_refused"}
	if err = room.repo.ReportWake(room.ctx, room.agent.Issued.Handle, report); err != nil {
		t.Fatal(err)
	}
	repeated := report
	repeated.ReportID = wakeReportID(t)
	if err = room.repo.ReportWake(room.ctx, room.agent.Issued.Handle, repeated); err != nil {
		t.Fatal(err)
	}
	if err = room.repo.ReportWake(room.ctx, room.agent.Issued.Handle, report); err != nil {
		t.Fatal(err)
	}
	got, err := room.repo.GetMember(room.ctx, member)
	if err != nil || got.WakeHealth == nil || got.WakeHealth.State != "failed" {
		t.Fatalf("health=%#v err=%v", got.WakeHealth, err)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM mailbox_notices WHERE kind='wake_health'", 1)
	conflict := report
	conflict.ReportID = wakeReportID(t)
	conflict.Stage = "uncertain"
	conflict.Reason = "native_result_unknown"
	if err = room.repo.ReportWake(room.ctx, room.agent.Issued.Handle, conflict); !errors.Is(err, ErrWakeReportConflict) {
		t.Fatalf("conflicting terminal=%v", err)
	}
}

func TestWakeIncidentClearsOnSucceededHandoffAndForegroundRead(t *testing.T) {
	for _, clear := range []string{"succeeded", "read"} {
		t.Run(clear, func(t *testing.T) {
			room := newWakeRoom(t)
			member, sessionID := room.agent.Member.ID, room.agent.Issued.Session.ID
			room.repo.mu.Lock()
			failedWake, err := room.repo.prepareWakeCorrelationLocked(room.ctx, member, sessionID, WakeNormal)
			room.repo.mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			if err = room.repo.ReportWake(room.ctx, room.agent.Issued.Handle, WakeReportRequest{ReportID: wakeReportID(t), WakeID: failedWake, Stage: "failed", Reason: "native_refused"}); err != nil {
				t.Fatal(err)
			}
			if clear == "succeeded" {
				room.repo.mu.Lock()
				successWake, prepareErr := room.repo.prepareWakeCorrelationLocked(room.ctx, member, sessionID, WakeNormal)
				room.repo.mu.Unlock()
				if prepareErr != nil {
					t.Fatal(prepareErr)
				}
				if err = room.repo.ReportWake(room.ctx, room.agent.Issued.Handle, WakeReportRequest{ReportID: wakeReportID(t), WakeID: successWake, Stage: "succeeded", Reason: "native_accepted"}); err != nil {
					t.Fatal(err)
				}
			} else if err = room.repo.NoteInboxRead(room.ctx, member, sessionID, nil, nil); err != nil {
				t.Fatal(err)
			}
			got, getErr := room.repo.GetMember(room.ctx, member)
			if getErr != nil || got.WakeHealth != nil {
				t.Fatalf("health=%#v err=%v", got.WakeHealth, getErr)
			}
		})
	}
}

func TestPassiveInboxReadDoesNotClearWakeIncident(t *testing.T) {
	room := newWakeRoom(t)
	member, sessionID := room.agent.Member.ID, room.agent.Issued.Session.ID
	room.repo.mu.Lock()
	wakeID, err := room.repo.prepareWakeCorrelationLocked(room.ctx, member, sessionID, WakeNormal)
	room.repo.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if err = room.repo.ReportWake(room.ctx, room.agent.Issued.Handle, WakeReportRequest{ReportID: wakeReportID(t), WakeID: wakeID, Stage: "failed", Reason: "native_refused"}); err != nil {
		t.Fatal(err)
	}
	if err = room.repo.NoteInboxRead(room.ctx, member, sessionID, nil, nil, false); err != nil {
		t.Fatal(err)
	}
	got, err := room.repo.GetMember(room.ctx, member)
	if err != nil || got.WakeHealth == nil {
		t.Fatalf("passive read cleared health=%#v err=%v", got.WakeHealth, err)
	}
}

func TestWakeIncidentAndSingleNoticeSurviveRepositoryRestart(t *testing.T) {
	room := newWakeRoom(t)
	member, sessionID := room.agent.Member.ID, room.agent.Issued.Session.ID
	room.repo.mu.Lock()
	wakeID, err := room.repo.prepareWakeCorrelationLocked(room.ctx, member, sessionID, WakeNormal)
	room.repo.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if err = room.repo.ReportWake(room.ctx, room.agent.Issued.Handle, WakeReportRequest{ReportID: wakeReportID(t), WakeID: wakeID, Stage: "failed", Reason: "native_refused"}); err != nil {
		t.Fatal(err)
	}
	restarted, err := New(room.ctx, room.store, room.sessions, Config{Clock: room.clock})
	if err != nil {
		t.Fatal(err)
	}
	got, err := restarted.GetMember(room.ctx, member)
	if err != nil || got.WakeHealth == nil || got.WakeHealth.State != "failed" {
		t.Fatalf("health=%#v err=%v", got.WakeHealth, err)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM mailbox_notices WHERE kind='wake_health'", 1)
}

func TestWakeLeaseDeadlineIsNotPostponedByContinuousHints(t *testing.T) {
	room := newWakeRoom(t)
	room.repo.wakeLeaseAfter = room.scheduler.AfterFunc
	member, sessionID := room.agent.Member.ID, room.agent.Issued.Session.ID
	room.repo.mu.Lock()
	first, err := room.repo.prepareWakeCorrelationLocked(room.ctx, member, sessionID, WakeNormal)
	room.repo.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	room.repo.armWakeCorrelationLocked(room.ctx, member, sessionID, WakeNormal, first)
	room.scheduler.advance(5 * time.Second)
	room.repo.mu.Lock()
	later, err := room.repo.prepareWakeCorrelationLocked(room.ctx, member, sessionID, WakeNormal)
	room.repo.mu.Unlock()
	if err != nil || later != first {
		t.Fatalf("later=%q first=%q err=%v", later, first, err)
	}
	room.repo.armWakeCorrelationLocked(room.ctx, member, sessionID, WakeNormal, later)
	room.scheduler.advance(5 * time.Second)
	got, err := room.repo.GetMember(room.ctx, member)
	if err != nil || got.WakeHealth == nil || got.WakeHealth.State != "stalled" {
		t.Fatalf("health=%#v err=%v", got.WakeHealth, err)
	}
}

func TestStaleSessionCannotChangeWakeHealth(t *testing.T) {
	room := newWakeRoom(t)
	member, sessionID := room.agent.Member.ID, room.agent.Issued.Session.ID
	room.repo.mu.Lock()
	wakeID, err := room.repo.prepareWakeCorrelationLocked(room.ctx, member, sessionID, WakeNormal)
	room.repo.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = room.repo.DetachCurrentSession(room.ctx, room.actor, member, room.agent.Member.Revision); err != nil {
		t.Fatal(err)
	}
	replacement := mustAttachAgent(t, room.roomFixture, "wake-agent")
	err = room.repo.ReportWake(room.ctx, replacement.Issued.Handle, WakeReportRequest{ReportID: wakeReportID(t), WakeID: wakeID, Stage: "failed", Reason: "native_refused"})
	if !errors.Is(err, ErrSessionFence) {
		t.Fatalf("stale report=%v", err)
	}
	got, getErr := room.repo.GetMember(room.ctx, member)
	if getErr != nil || got.WakeHealth != nil {
		t.Fatalf("stale report changed health=%#v err=%v", got.WakeHealth, getErr)
	}
}

func TestAuthenticatedNonCurrentSessionCannotReportItsOwnWake(t *testing.T) {
	room := newWakeRoom(t)
	member, sessionID := room.agent.Member.ID, room.agent.Issued.Session.ID
	room.repo.mu.Lock()
	wakeID, err := room.repo.prepareWakeCorrelationLocked(room.ctx, member, sessionID, WakeNormal)
	room.repo.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	replacement, err := room.sessions.Issue(session.IssueRequest{Role: session.RoleAgent, ActingMemberID: member, MemberEpoch: room.agent.Member.AuthorityEpoch})
	if err != nil {
		t.Fatal(err)
	}
	err = room.repo.withWrite(room.ctx, func(tx *sql.Tx) error {
		if err := insertLogicalSession(room.ctx, tx, replacement.Session, "test", "1"); err != nil {
			return err
		}
		_, err := tx.ExecContext(room.ctx, `UPDATE agent_members SET current_session_id=? WHERE member_id=?`, replacement.Session.ID, member)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	err = room.repo.ReportWake(room.ctx, room.agent.Issued.Handle, WakeReportRequest{ReportID: wakeReportID(t), WakeID: wakeID, Stage: "failed", Reason: "native_refused"})
	if !errors.Is(err, ErrSessionFence) {
		t.Fatalf("authenticated non-current report=%v", err)
	}
	got, getErr := room.repo.GetMember(room.ctx, member)
	if getErr != nil || got.WakeHealth != nil {
		t.Fatalf("authenticated non-current report changed health=%#v err=%v", got.WakeHealth, getErr)
	}
}

func TestWakeReceivedCoversOnlyHintsArmedNoLaterThanIt(t *testing.T) {
	room := newWakeRoom(t)
	room.repo.wakeLeaseAfter = room.scheduler.AfterFunc
	member, sessionID := room.agent.Member.ID, room.agent.Issued.Session.ID
	room.repo.mu.Lock()
	normal, err := room.repo.prepareWakeCorrelationLocked(room.ctx, member, sessionID, WakeNormal)
	room.repo.armWakeCorrelationLocked(room.ctx, member, sessionID, WakeNormal, normal)
	room.repo.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	room.scheduler.advance(2 * time.Second)
	room.repo.mu.Lock()
	priority, err := room.repo.prepareWakeCorrelationLocked(room.ctx, member, sessionID, WakePriority)
	room.repo.armWakeCorrelationLocked(room.ctx, member, sessionID, WakePriority, priority)
	room.repo.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if err = room.repo.ReportWake(room.ctx, room.agent.Issued.Handle, WakeReportRequest{ReportID: wakeReportID(t), WakeID: normal, Stage: "received", Reason: "native_accepted"}); err != nil {
		t.Fatal(err)
	}
	room.scheduler.advance(10 * time.Second)
	got, err := room.repo.GetMember(room.ctx, member)
	if err != nil || got.WakeHealth == nil || got.WakeHealth.State != "stalled" {
		t.Fatalf("health=%#v err=%v", got.WakeHealth, err)
	}
}

func TestPriorityReceivedDoesNotCoverEarlierNormalHint(t *testing.T) {
	room := newWakeRoom(t)
	room.repo.wakeLeaseAfter = room.scheduler.AfterFunc
	member, sessionID := room.agent.Member.ID, room.agent.Issued.Session.ID
	room.repo.mu.Lock()
	normal, err := room.repo.prepareWakeCorrelationLocked(room.ctx, member, sessionID, WakeNormal)
	room.repo.armWakeCorrelationLocked(room.ctx, member, sessionID, WakeNormal, normal)
	room.repo.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	room.scheduler.advance(2 * time.Second)
	room.repo.mu.Lock()
	priority, err := room.repo.prepareWakeCorrelationLocked(room.ctx, member, sessionID, WakePriority)
	room.repo.armWakeCorrelationLocked(room.ctx, member, sessionID, WakePriority, priority)
	room.repo.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if err = room.repo.ReportWake(room.ctx, room.agent.Issued.Handle, WakeReportRequest{ReportID: wakeReportID(t), WakeID: priority, Stage: "received", Reason: "native_accepted"}); err != nil {
		t.Fatal(err)
	}
	room.scheduler.advance(8 * time.Second)
	got, err := room.repo.GetMember(room.ctx, member)
	if err != nil || got.WakeHealth == nil || got.WakeHealth.State != "stalled" {
		t.Fatalf("health=%#v err=%v", got.WakeHealth, err)
	}
}

func TestWakeHintAfterReceivedGetsFreshCorrelationAndLease(t *testing.T) {
	room := newWakeRoom(t)
	room.repo.wakeLeaseAfter = room.scheduler.AfterFunc
	member, sessionID := room.agent.Member.ID, room.agent.Issued.Session.ID
	room.repo.mu.Lock()
	first, err := room.repo.prepareWakeCorrelationLocked(room.ctx, member, sessionID, WakeNormal)
	room.repo.armWakeCorrelationLocked(room.ctx, member, sessionID, WakeNormal, first)
	room.repo.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if err = room.repo.ReportWake(room.ctx, room.agent.Issued.Handle, WakeReportRequest{ReportID: wakeReportID(t), WakeID: first, Stage: "received", Reason: "native_accepted"}); err != nil {
		t.Fatal(err)
	}
	room.repo.mu.Lock()
	second, err := room.repo.prepareWakeCorrelationLocked(room.ctx, member, sessionID, WakeNormal)
	room.repo.armWakeCorrelationLocked(room.ctx, member, sessionID, WakeNormal, second)
	room.repo.mu.Unlock()
	if err != nil || second == first {
		t.Fatalf("first=%s second=%s err=%v", first, second, err)
	}
	room.scheduler.advance(10 * time.Second)
	got, err := room.repo.GetMember(room.ctx, member)
	if err != nil || got.WakeHealth == nil || got.WakeHealth.State != "stalled" {
		t.Fatalf("health=%#v err=%v", got.WakeHealth, err)
	}
}

func TestWakeTerminalForReceivedHintSurvivesNewHintOfSameKind(t *testing.T) {
	room := newWakeRoom(t)
	member, sessionID := room.agent.Member.ID, room.agent.Issued.Session.ID
	room.repo.mu.Lock()
	failed, _ := room.repo.prepareWakeCorrelationLocked(room.ctx, member, sessionID, WakePriority)
	first, _ := room.repo.prepareWakeCorrelationLocked(room.ctx, member, sessionID, WakeNormal)
	room.repo.mu.Unlock()
	if err := room.repo.ReportWake(room.ctx, room.agent.Issued.Handle, WakeReportRequest{ReportID: wakeReportID(t), WakeID: failed, Stage: "failed", Reason: "native_refused"}); err != nil {
		t.Fatal(err)
	}
	if err := room.repo.ReportWake(room.ctx, room.agent.Issued.Handle, WakeReportRequest{ReportID: wakeReportID(t), WakeID: first, Stage: "received", Reason: "native_accepted"}); err != nil {
		t.Fatal(err)
	}
	room.repo.mu.Lock()
	second, err := room.repo.prepareWakeCorrelationLocked(room.ctx, member, sessionID, WakeNormal)
	room.repo.mu.Unlock()
	if err != nil || second == first {
		t.Fatalf("first=%s second=%s err=%v", first, second, err)
	}
	if err = room.repo.ReportWake(room.ctx, room.agent.Issued.Handle, WakeReportRequest{ReportID: wakeReportID(t), WakeID: first, Stage: "succeeded", Reason: "native_accepted"}); err != nil {
		t.Fatal(err)
	}
	got, err := room.repo.GetMember(room.ctx, member)
	if err != nil || got.WakeHealth != nil {
		t.Fatalf("health=%#v err=%v", got.WakeHealth, err)
	}
}

func TestWakeLeaseFromReplacedSessionCannotOpenIncident(t *testing.T) {
	room := newWakeRoom(t)
	room.repo.wakeLeaseAfter = room.scheduler.AfterFunc
	member, sessionID := room.agent.Member.ID, room.agent.Issued.Session.ID
	room.repo.mu.Lock()
	wakeID, err := room.repo.prepareWakeCorrelationLocked(room.ctx, member, sessionID, WakeNormal)
	room.repo.armWakeCorrelationLocked(room.ctx, member, sessionID, WakeNormal, wakeID)
	room.repo.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = room.repo.DetachCurrentSession(room.ctx, room.actor, member, room.agent.Member.Revision); err != nil {
		t.Fatal(err)
	}
	_ = mustAttachAgent(t, room.roomFixture, "wake-agent")
	room.scheduler.advance(10 * time.Second)
	got, err := room.repo.GetMember(room.ctx, member)
	if err != nil || got.WakeHealth != nil {
		t.Fatalf("health=%#v err=%v", got.WakeHealth, err)
	}
}
