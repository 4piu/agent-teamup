package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/session"
)

func workerviewWorker(t *testing.T, room *roomFixture) (HostRef, Actor, string) {
	t.Helper()
	host, actor := installWorkerHost(t, room)
	created := createTestWorker(t, room, host, "view-worker")
	// Dispatch the create so a host-end test doesn't dismiss an uncreated member.
	if _, err := room.repo.ListPendingHostCommands(room.ctx, actor, host); err != nil {
		t.Fatal(err)
	}
	report := validWorkerReport()
	busy := "busy"
	report.SubState = &busy
	if err := room.repo.PutWorkerReport(room.ctx, actor, host, created.MemberID, report); err != nil {
		t.Fatal(err)
	}
	return host, actor, created.MemberID
}
func workerviewBegin(t *testing.T, room *roomFixture, actor Actor, id string, q ConversationQuery) (*pendingConversationRead, error) {
	t.Helper()
	room.repo.mu.Lock()
	defer room.repo.mu.Unlock()
	return room.repo.beginConversationReadLocked(room.ctx, actor, id, q)
}
func workerviewEventCount(t *testing.T, room *roomFixture) int {
	t.Helper()
	var n int
	if err := room.store.DB().QueryRow(`SELECT count(*) FROM durable_events`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// U-7 covers every clearing transition and all three live projection paths.
func TestWorkerviewActivityLifecycle(t *testing.T) {
	room := newRoomFixture(t)
	host, actor, id := workerviewWorker(t, room)
	observer, _, err := room.repo.RegisterLive(room.ctx, room.operator.Handle)
	if err != nil {
		t.Fatal(err)
	}
	defer room.repo.UnregisterLive(observer)
	_, _ = room.repo.DrainLive(observer)
	text := "Running go test ./..."
	before := workerviewEventCount(t, room)
	var storedBefore string
	if err := room.store.DB().QueryRow(`SELECT detail_json FROM worker_reports WHERE member_id=?`, id).Scan(&storedBefore); err != nil {
		t.Fatal(err)
	}
	if err := room.repo.PutWorkerActivity(room.ctx, actor, host, id, &text); err != nil {
		t.Fatal(err)
	}
	events, err := room.repo.DrainLive(observer)
	if err != nil || len(events) != 1 || events[0].Kind != "live.member" {
		t.Fatalf("publication: %+v %v", events, err)
	}
	activity := events[0].Member.Member.Worker.Activity
	if activity == nil || activity.Text != text || !activity.Since.Equal(room.clock.Now()) {
		t.Fatalf("activity: %+v", activity)
	}
	// Returned data cannot mutate a subsequent snapshot.
	activity.Text = "caller mutation"
	member, err := room.repo.GetMember(room.ctx, id)
	if err != nil || member.Worker.Activity == nil || member.Worker.Activity.Text != text {
		t.Fatalf("get member: %+v %v", member, err)
	}
	members, err := room.repo.ListMembers(room.ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range members {
		if m.ID == id {
			found = m.Worker.Activity != nil && m.Worker.Activity.Text == text
		}
	}
	if !found {
		t.Fatal("list omitted activity")
	}
	snap, err := room.repo.CaptureLive(room.ctx, observer)
	if err != nil {
		t.Fatal(err)
	}
	found = false
	for _, m := range snap.Members {
		if m.MemberID == id {
			found = m.Member.Worker.Activity != nil && m.Member.Worker.Activity.Text == text
		}
	}
	if !found {
		t.Fatal("snapshot omitted activity")
	}
	var storedAfter string
	if err := room.store.DB().QueryRow(`SELECT detail_json FROM worker_reports WHERE member_id=?`, id).Scan(&storedAfter); err != nil {
		t.Fatal(err)
	}
	if before != workerviewEventCount(t, room) || storedBefore != storedAfter {
		t.Fatal("activity changed persistent state")
	}
	idle := validWorkerReport()
	if err := room.repo.PutWorkerReport(room.ctx, actor, host, id, idle); err != nil {
		t.Fatal(err)
	}
	member, _ = room.repo.GetMember(room.ctx, id)
	if member.Worker.Activity != nil {
		t.Fatal("idle report retained activity")
	}
	if err := room.repo.PutWorkerActivity(room.ctx, actor, host, id, &text); err != nil {
		t.Fatal(err)
	}
	busyReport := validWorkerReport()
	busyState := "busy"
	busyReport.SubState = &busyState
	if err := room.repo.PutWorkerReport(room.ctx, actor, host, id, busyReport); err != nil {
		t.Fatal(err)
	}
	if err := room.repo.PutWorkerActivity(room.ctx, actor, host, id, &text); err != nil {
		t.Fatal(err)
	}
	room.repo.mu.Lock()
	room.repo.endWorkerViewHostSessionLocked(host.HostID, "old-session")
	room.repo.mu.Unlock()
	member, _ = room.repo.GetMember(room.ctx, id)
	if member.Worker.Activity == nil {
		t.Fatal("old session cleared replacement activity")
	}
	before = workerviewEventCount(t, room)
	room.repo.mu.Lock()
	room.repo.endWorkerViewHostSessionLocked(host.HostID, actor.SessionID)
	room.repo.mu.Unlock()
	member, _ = room.repo.GetMember(room.ctx, id)
	if member.Worker.Activity != nil {
		t.Fatal("host end retained activity")
	}
	if before != workerviewEventCount(t, room) {
		t.Fatal("host activity clear wrote an event")
	}
	if err := room.repo.PutWorkerActivity(room.ctx, actor, host, id, &text); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.DismissMember(room.ctx, room.actor, DismissRequest{MemberID: id, Confirm: true, ExpectedRevision: member.Revision, IdempotencyKey: "view-dismiss"}); err != nil {
		t.Fatal(err)
	}
	room.repo.live.mu.Lock()
	_, retained := room.repo.live.workerActivities[id]
	room.repo.live.mu.Unlock()
	if retained {
		t.Fatal("removed worker retained activity")
	}
	requireWorkerError(t, room.repo.PutWorkerActivity(room.ctx, actor, host, id, &text), "not_found")
}

func TestWorkerviewActivityOwnershipAndBounds(t *testing.T) {
	room := newRoomFixture(t)
	host, actor, id := workerviewWorker(t, room)
	other, otherActor := installWorkerHost(t, room)
	text := "Writing"
	requireWorkerError(t, room.repo.PutWorkerActivity(room.ctx, otherActor, other, id, &text), "not_found")
	byoc := mustAttachAgent(t, room, "view-byoc")
	requireWorkerError(t, room.repo.PutWorkerActivity(room.ctx, actor, host, byoc.Member.ID, &text), "not_found")
	for _, v := range []string{"", strings.Repeat("a", 121), string([]byte{0xff})} {
		requireWorkerError(t, room.repo.PutWorkerActivity(room.ctx, actor, host, id, &v), "input_invalid")
	}
	text = strings.Repeat("界", 120)
	if err := room.repo.PutWorkerActivity(room.ctx, actor, host, id, &text); err != nil {
		t.Fatal(err)
	}
	if err := room.repo.PutWorkerActivity(room.ctx, actor, host, id, nil); err != nil {
		t.Fatal(err)
	}
	m, _ := room.repo.GetMember(room.ctx, id)
	if m.Worker.Activity != nil {
		t.Fatal("null not cleared")
	}
}

// U-8: access and input order, bounded joining, exactly-once handoff, host
// errors, expiry and session fencing. Timers are controlled, never slept out.
func TestWorkerviewRelayRefusalsJoiningAndAnswers(t *testing.T) {
	scheduler := &fakeLiveScheduler{}
	room := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{AfterFunc: scheduler.AfterFunc}})
	host, hostActor, id := workerviewWorker(t, room)
	for _, actor := range []Actor{{}, {Role: session.RoleAgent}, {Role: session.RoleService}, {Role: session.RoleOperator, SessionID: "missing"}} {
		_, err := workerviewBegin(t, room, actor, "missing", ConversationQuery{Both: true})
		requireWorkerError(t, err, "forbidden")
	}
	_, err := workerviewBegin(t, room, room.actor, "missing", ConversationQuery{Both: true})
	requireWorkerError(t, err, "not_found")
	_, err = workerviewBegin(t, room, room.actor, id, ConversationQuery{Both: true})
	requireWorkerError(t, err, "input_invalid")
	_, err = workerviewBegin(t, room, room.actor, id, ConversationQuery{Before: strings.Repeat("界", 100)})
	requireWorkerError(t, err, "input_invalid")
	before := workerviewEventCount(t, room)
	var pending []*pendingConversationRead
	for i := 0; i < 16; i++ {
		p, err := workerviewBegin(t, room, room.actor, id, ConversationQuery{Before: fmt.Sprintf("c:%d", i)})
		if err != nil {
			t.Fatal(err)
		}
		pending = append(pending, p)
	}
	joined, err := workerviewBegin(t, room, room.actor, id, ConversationQuery{Before: "c:0"})
	if err != nil || joined != pending[0] {
		t.Fatalf("join: %p %v", joined, err)
	}
	_, err = workerviewBegin(t, room, room.actor, id, ConversationQuery{Before: "c:17"})
	requireWorkerError(t, err, "too_many_reads")
	reads, err := room.repo.PollConversationReads(room.ctx, hostActor, host)
	if err != nil || len(reads) != 16 {
		t.Fatalf("poll: %d %v", len(reads), err)
	}
	room.repo.mu.Lock()
	again, _, err := room.repo.takeConversationReadsLocked(room.ctx, hostActor, host)
	room.repo.mu.Unlock()
	if err != nil || len(again) != 0 {
		t.Fatalf("read handed twice: %+v %v", again, err)
	}
	page := ConversationPage{Conversation: "c", Items: []ConversationItem{}, Newer: "c:2"}
	if err := room.repo.AnswerConversationRead(room.ctx, hostActor, host, pending[0].read.ReadID, ConversationAnswer{Page: &page}); err != nil {
		t.Fatal(err)
	}
	<-pending[0].done
	if pending[0].err != nil || !reflect.DeepEqual(pending[0].page, page) {
		t.Fatalf("answer: %+v %v", pending[0].page, pending[0].err)
	}
	requireWorkerError(t, room.repo.AnswerConversationRead(room.ctx, hostActor, host, pending[0].read.ReadID, ConversationAnswer{Page: &page}), "not_found")
	if err := room.repo.AnswerConversationRead(room.ctx, hostActor, host, pending[1].read.ReadID, ConversationAnswer{Error: &ConversationReadError{Code: "conversation_unreadable", Text: "History isn't readable."}}); err != nil {
		t.Fatal(err)
	}
	requireWorkerError(t, pending[1].err, "conversation_unreadable")
	// Expiring a queued timer of an answered read must have no effect.
	pending[0].timer.(*fakeLiveTimer).callback()
	if pending[0].err != nil {
		t.Fatal("answered read expired")
	}
	pending[2].timer.(*fakeLiveTimer).callback()
	requireWorkerError(t, pending[2].err, "host_no_answer")
	requireWorkerError(t, room.repo.AnswerConversationRead(room.ctx, hostActor, host, pending[2].read.ReadID, ConversationAnswer{Page: &page}), "not_found")
	room.repo.mu.Lock()
	room.repo.endWorkerViewHostSessionLocked(host.HostID, hostActor.SessionID)
	room.repo.mu.Unlock()
	for _, p := range pending[3:] {
		requireWorkerError(t, p.err, "host_not_connected")
	}
	if workerviewEventCount(t, room) != before {
		t.Fatal("relay wrote durable events")
	}
	// Input refusal precedes the offline check; an offline host precedes capacity.
	if _, err := room.store.DB().Exec(`UPDATE plugin_service_sessions SET status='revoked',closed_at_us=issued_at_us,close_code='test' WHERE session_id=?`, hostActor.SessionID); err != nil {
		t.Fatal(err)
	}
	_, err = workerviewBegin(t, room, room.actor, id, ConversationQuery{Both: true})
	requireWorkerError(t, err, "input_invalid")
	_, err = workerviewBegin(t, room, room.actor, id, ConversationQuery{})
	requireWorkerError(t, err, "host_not_connected")
}

func TestWorkerviewRelayCancelledCallerAndLongPollWake(t *testing.T) {
	room := newRoomFixture(t)
	host, hostActor, id := workerviewWorker(t, room)
	ctx, cancel := context.WithCancel(room.ctx)
	cancel()
	_, err := room.repo.ReadWorkerConversation(ctx, room.actor, id, ConversationQuery{})
	if err == nil {
		t.Fatal("cancelled context accepted")
	}
	type polled struct {
		reads []ConversationRead
		err   error
	}
	result := make(chan polled, 1)
	pollCtx, stop := context.WithTimeout(room.ctx, 2*time.Second)
	defer stop()
	go func() {
		reads, err := room.repo.PollConversationReads(pollCtx, hostActor, host)
		result <- polled{reads, err}
	}()
	p, err := workerviewBegin(t, room, room.actor, id, ConversationQuery{})
	if err != nil {
		t.Fatal(err)
	}
	got := <-result
	if got.err != nil || len(got.reads) != 1 || got.reads[0].ReadID != p.read.ReadID {
		t.Fatalf("wake: %+v", got)
	}
	other, otherActor := installWorkerHost(t, room)
	page := ConversationPage{Conversation: "c", Items: []ConversationItem{}}
	requireWorkerError(t, room.repo.AnswerConversationRead(room.ctx, otherActor, other, p.read.ReadID, ConversationAnswer{Page: &page}), "not_found")
	if err := room.repo.AnswerConversationRead(room.ctx, hostActor, host, p.read.ReadID, ConversationAnswer{Page: &page}); err != nil {
		t.Fatal(err)
	}
	// JSON includes nullable boundary fields and an actual empty item array.
	raw, _ := json.Marshal(p.page)
	if !strings.Contains(string(raw), `"older":null`) || !strings.Contains(string(raw), `"items":[]`) {
		t.Fatal(string(raw))
	}
}

func TestWorkerviewHostEndHookAndAbsoluteDeadline(t *testing.T) {
	scheduler := &fakeLiveScheduler{}
	room := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{AfterFunc: scheduler.AfterFunc}})
	host, actor, id := workerviewWorker(t, room)
	text := "Writing"
	if err := room.repo.PutWorkerActivity(room.ctx, actor, host, id, &text); err != nil {
		t.Fatal(err)
	}
	pending, err := workerviewBegin(t, room, room.actor, id, ConversationQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if !pending.expiresAt.Equal(room.clock.Now().Add(10 * time.Second)) {
		t.Fatal("deadline isn't ten seconds")
	}
	if err := room.repo.ExpireHostCommands(room.ctx, host.HostID, actor.SessionID); err != nil {
		t.Fatal(err)
	}
	requireWorkerError(t, pending.err, "host_not_connected")
	member, err := room.repo.GetMember(room.ctx, id)
	if err != nil || member.Worker.Activity != nil {
		t.Fatalf("host-end hook retained activity: %+v %v", member, err)
	}
	pending, err = workerviewBegin(t, room, room.actor, id, ConversationQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.PollConversationReads(room.ctx, actor, host); err != nil {
		t.Fatal(err)
	}
	// The expiry callback is deliberately not fired. A late answer must still
	// be refused if it acquires the room lock before the queued callback.
	room.clock.Advance(10 * time.Second)
	page := ConversationPage{Conversation: "c", Items: []ConversationItem{}}
	requireWorkerError(t, room.repo.AnswerConversationRead(room.ctx, actor, host, pending.read.ReadID, ConversationAnswer{Page: &page}), "not_found")
	requireWorkerError(t, pending.err, "host_no_answer")
}

// Alice's final U-7 arms: ignored idle writes and non-person live projection.
func TestWorkerviewActivityFinalRulings(t *testing.T) {
	room := newRoomFixture(t)
	host, actor, id := workerviewWorker(t, room)
	observer, err := room.repo.RegisterExternalLive("service:view-test")
	if err != nil {
		t.Fatal(err)
	}
	defer room.repo.UnregisterLive(observer)
	text := "Writing"
	if err := room.repo.PutWorkerActivity(room.ctx, actor, host, id, &text); err != nil {
		t.Fatal(err)
	}
	events, err := room.repo.DrainLive(observer)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		if event.Member != nil && event.Member.Member.Worker != nil && event.Member.Member.Worker.Activity != nil {
			t.Error("service stream exposed activity")
		}
	}
	snap, err := room.repo.CaptureLive(room.ctx, observer)
	if err != nil {
		t.Fatal(err)
	}
	for _, member := range snap.Members {
		if member.Member.Worker != nil && member.Member.Worker.Activity != nil {
			t.Error("service snapshot exposed activity")
		}
	}
	if err := room.repo.PutWorkerReport(room.ctx, actor, host, id, validWorkerReport()); err != nil {
		t.Fatal(err)
	}
	if err := room.repo.PutWorkerActivity(room.ctx, actor, host, id, &text); err != nil {
		t.Fatal(err)
	}
	member, err := room.repo.GetMember(room.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if member.Worker.Activity != nil {
		t.Error("idle write retained activity")
	}
}

func TestWorkerviewCursorErrorCode(t *testing.T) {
	room := newRoomFixture(t)
	host, actor, id := workerviewWorker(t, room)
	pending, err := workerviewBegin(t, room, room.actor, id, ConversationQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.PollConversationReads(room.ctx, actor, host); err != nil {
		t.Fatal(err)
	}
	var answer ConversationAnswer
	if err := json.Unmarshal([]byte(`{"error":{"code":"input_invalid","text":"host text must not escape"}}`), &answer); err != nil {
		t.Fatal(err)
	}
	if err := room.repo.AnswerConversationRead(room.ctx, actor, host, pending.read.ReadID, answer); err != nil {
		t.Fatal(err)
	}
	requireWorkerError(t, pending.err, "input_invalid")
	var problem *WorkerError
	if !errors.As(pending.err, &problem) || problem.Status != 400 || problem.Message != "cursor is invalid" {
		t.Fatalf("cursor refusal: %+v", pending.err)
	}
}

func TestWorkerviewAgentProjection(t *testing.T) {
	room := newRoomFixture(t)
	host, actor, id := workerviewWorker(t, room)
	agent := mustAttachAgent(t, room, "view-observer")
	observer, _, err := room.repo.RegisterLive(room.ctx, agent.Issued.Handle)
	if err != nil {
		t.Fatal(err)
	}
	defer room.repo.UnregisterLive(observer)
	text := "Writing"
	if err := room.repo.PutWorkerActivity(room.ctx, actor, host, id, &text); err != nil {
		t.Fatal(err)
	}
	events, err := room.repo.DrainLive(observer)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		if event.Member != nil && event.Member.Member.Worker != nil && event.Member.Member.Worker.Activity != nil {
			t.Fatal("agent stream exposed activity")
		}
	}
	snap, err := room.repo.CaptureLive(room.ctx, observer)
	if err != nil {
		t.Fatal(err)
	}
	for _, member := range snap.Members {
		if member.Member.Worker != nil && member.Member.Worker.Activity != nil {
			t.Fatal("agent snapshot exposed activity")
		}
	}
}

func TestWorkerviewRelayEmptyDirections(t *testing.T) {
	room := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{AfterFunc: (&fakeLiveScheduler{}).AfterFunc}})
	host, actor, id := workerviewWorker(t, room)
	queries := []ConversationQuery{{}, {BeforeSet: true}, {AfterSet: true}}
	ids := map[string]bool{}
	for _, query := range queries {
		pending, err := workerviewBegin(t, room, room.actor, id, query)
		if err != nil {
			t.Fatal(err)
		}
		if ids[pending.read.ReadID] {
			t.Fatal("different directions joined")
		}
		ids[pending.read.ReadID] = true
		joined, err := workerviewBegin(t, room, room.actor, id, query)
		if err != nil || joined != pending {
			t.Fatal("identical direction did not join")
		}
	}
	reads, err := room.repo.PollConversationReads(room.ctx, actor, host)
	if err != nil || len(reads) != 3 {
		t.Fatalf("reads: %+v %v", reads, err)
	}
	shapes := map[string]bool{}
	for _, read := range reads {
		encoded, err := json.Marshal(read)
		if err != nil {
			t.Fatal(err)
		}
		var object map[string]any
		if err := json.Unmarshal(encoded, &object); err != nil {
			t.Fatal(err)
		}
		shape := "newest"
		if _, ok := object["before"]; ok {
			shape = "before"
		}
		if _, ok := object["after"]; ok {
			shape = "after"
		}
		if shapes[shape] {
			t.Fatalf("lost empty direction: %s", encoded)
		}
		shapes[shape] = true
	}
}

func TestWorkerviewRelayReviewBoundaries(t *testing.T) {
	scheduler := &fakeLiveScheduler{}
	var delays []time.Duration
	room := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{AfterFunc: func(delay time.Duration, callback func()) LiveTimer {
		delays = append(delays, delay)
		return scheduler.AfterFunc(delay, callback)
	}}})
	host, actor, id := workerviewWorker(t, room)
	delays = nil
	before, err := workerviewBegin(t, room, room.actor, id, ConversationQuery{Before: "same"})
	if err != nil {
		t.Fatal(err)
	}
	after, err := workerviewBegin(t, room, room.actor, id, ConversationQuery{After: "same"})
	if err != nil {
		t.Fatal(err)
	}
	if before == after {
		t.Fatal("before and after with the same cursor joined")
	}
	if !reflect.DeepEqual(delays, []time.Duration{10 * time.Second, 10 * time.Second}) {
		t.Fatalf("read timer delays: %v", delays)
	}
	page := ConversationPage{Conversation: "c", Items: []ConversationItem{}, Newer: "c:1"}
	requireWorkerError(t, room.repo.AnswerConversationRead(room.ctx, actor, host, before.read.ReadID, ConversationAnswer{Page: &page}), "not_found")
	select {
	case <-before.done:
		t.Fatal("unhanded answer completed read")
	default:
	}
	reads, err := room.repo.PollConversationReads(room.ctx, actor, host)
	if err != nil || len(reads) != 2 {
		t.Fatalf("poll after unhanded refusal: %+v %v", reads, err)
	}
	if err := room.repo.AnswerConversationRead(room.ctx, actor, host, before.read.ReadID, ConversationAnswer{Page: &page}); err != nil {
		t.Fatal(err)
	}
}
