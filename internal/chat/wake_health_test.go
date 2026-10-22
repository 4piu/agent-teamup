package chat

import (
	"errors"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/identity"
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
	err = room.repo.ReportWake(room.ctx, room.agent.Issued.Handle, WakeReportRequest{ReportID: wakeReportID(t), WakeID: wakeID, Stage: "failed", Reason: "native_refused"})
	if !errors.Is(err, ErrSessionFence) && err == nil {
		t.Fatalf("stale report=%v", err)
	}
}
