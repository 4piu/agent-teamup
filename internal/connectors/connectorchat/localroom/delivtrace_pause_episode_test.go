package localroom

import (
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"testing"
	"time"
)

// Reading a message explicitly is allowed during a pause. A transient record
// save failure must not start a new pause episode after that save recovers.
func TestReviewerPauseSurvivesRecordSaveFailure(t *testing.T) {
	f := newActorFixture(t)
	lines := f.traced()
	f.pause(true)
	f.pump()
	f.add("normal", 40)
	f.backend.mu.Lock()
	m := f.backend.messages[0]
	f.backend.allowedSeen[m.ID] = true
	f.backend.saveStatus = 503
	f.backend.mu.Unlock()
	f.actor.handle(f.room.ctx, deliveryEvent{kind: "read", items: []connectorchat.ReadAheadItem{{ID: m.ID, Sequence: m.AcceptedSequence}}})
	f.pump()
	f.backend.mu.Lock()
	f.backend.saveStatus = 0
	f.backend.mu.Unlock()
	f.now = f.now.Add(time.Second)
	f.pump()
	if !connectorchat.MailPaused(f.room) {
		t.Fatal("fixture unexpectedly cleared pause")
	}
	f.backend.mu.Lock()
	summaries, messages := f.backend.summaryReads, f.backend.messageReads
	f.backend.mu.Unlock()
	if summaries != 0 || messages != 0 {
		t.Fatalf("paused mail reads: summaries=%d messages=%d", summaries, messages)
	}
	if n := countPrefix(*lines, "held: mail paused"); n != 1 {
		t.Fatalf("continuous pause named %d times after record-save recovery: %q", n, *lines)
	}
}
