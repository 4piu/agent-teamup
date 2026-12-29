package chat

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

func TestConversationSendJoinsAndRecordsLateAnswerOnce(t *testing.T) {
	room := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{AfterFunc: (&fakeLiveScheduler{}).AfterFunc}})
	host, hostActor, member := workerviewWorker(t, room)
	events := workerviewEventCount(t, room)
	read := ConversationRead{Op: "send", MemberID: member, SendKey: "send-key", Text: "/status private argument"}
	begin := func(read ConversationRead) (*pendingConversationRead, ConversationAnswer, error) {
		room.repo.mu.Lock()
		defer room.repo.mu.Unlock()
		return room.repo.beginConversationInputLocked(room.ctx, room.actor, read, false)
	}
	pending, _, err := begin(read)
	if err != nil {
		t.Fatal(err)
	}
	joined, _, err := begin(read)
	if err != nil || joined != pending {
		t.Fatalf("pending retry = %p, %v; want %p", joined, err, pending)
	}
	changed := read
	changed.Text = "/status different argument"
	_, _, err = begin(changed)
	requireWorkerError(t, err, "idempotency_conflict")

	reads, err := room.repo.PollConversationReads(room.ctx, hostActor, host)
	if err != nil || len(reads) != 1 || reads[0].Text != read.Text || reads[0].SendKey != read.SendKey {
		t.Fatalf("host poll = %+v, %v", reads, err)
	}
	room.clock.Advance(10 * time.Second)
	room.repo.mu.Lock()
	room.repo.expireConversationReadsLocked()
	room.repo.mu.Unlock()
	<-pending.done
	requireWorkerError(t, pending.err, "host_no_answer")

	// A retry while the lost answer is still outstanding gets the same
	// answer when it arrives on the original request ID.
	retry, _, err := begin(read)
	if err != nil || retry == pending {
		t.Fatalf("retry = %p, %v", retry, err)
	}
	reply := "Model local"
	answer := ConversationAnswer{Sent: &ConversationSendResult{Outcome: "done", Reply: &reply}}
	if err := room.repo.AnswerConversationRead(room.ctx, hostActor, host, reads[0].ReadID, answer); err != nil {
		t.Fatal(err)
	}
	<-retry.done
	if retry.err != nil || !reflect.DeepEqual(retry.answer, answer) {
		t.Fatalf("late answer = %+v, %v", retry.answer, retry.err)
	}
	again, err := room.repo.SendWorkerConversation(room.ctx, room.actor, member, read.SendKey, read.Text, false)
	if err != nil || !reflect.DeepEqual(again, *answer.Sent) {
		t.Fatalf("cached answer = %+v, %v", again, err)
	}
	requireWorkerError(t, room.repo.AnswerConversationRead(room.ctx, hostActor, host, reads[0].ReadID, answer), "not_found")
	var count int
	var role, outcome, raw string
	err = room.store.DB().QueryRow(`SELECT count(*), actor_role, outcome, summary_json FROM activity_records WHERE action=? AND target_type=? AND target_id=?`,
		"worker.conversation_send", "member", member).Scan(&count, &role, &outcome, &raw)
	var summary map[string]any
	if err != nil || count != 1 || role != "operator" || outcome != "done" ||
		json.Unmarshal([]byte(raw), &summary) != nil ||
		!reflect.DeepEqual(summary, map[string]any{"bytes": float64(len(read.Text)), "command": "status"}) {
		t.Fatalf("activity = %d, %q, %q, %s; %v", count, role, outcome, raw, err)
	}
	if workerviewEventCount(t, room) != events {
		t.Fatal("send wrote a room event")
	}
}
