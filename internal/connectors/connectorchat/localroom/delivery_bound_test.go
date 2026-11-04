package localroom

import (
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/settings"
)

func setBoundSettings(t *testing.T, f *actorFixture, fetchMS, lowMS int64) {
	t.Helper()
	cfg := settings.Defaults()
	cfg.FetchIntervalMS = fetchMS
	cfg.NormalDelayMS = 1000
	cfg.LowDelayMS = lowMS
	cfg.LandMessageBytes = 512
	snapshot, err := settings.NewSnapshot(cfg)
	if err != nil {
		t.Fatal(err)
	}
	f.room.mu.Lock()
	f.room.session.settings = snapshot
	f.room.mu.Unlock()
}

// runFor ticks the fake clock every tick and returns the clock reading of each
// new Submit.
func runFor(f *actorFixture, span, tick time.Duration) []time.Time {
	var at []time.Time
	seen := f.port.submissions
	for end := f.now.Add(span); f.now.Before(end); f.now = f.now.Add(tick) {
		f.pump()
		for ; seen < f.port.submissions; seen++ {
			at = append(at, f.now)
		}
	}
	return at
}

func boundLines(f *actorFixture) int {
	n := 0
	for _, line := range f.room.DeliveryDiagnostics() {
		if strings.Contains(line, "hasn't confirmed the last mail") {
			n++
		}
	}
	return n
}

func TestDeliveryActorReplayBoundOnOneRoute(t *testing.T) {
	f := newActorFixture(t)
	setBoundSettings(t, f, 30000, 600000)
	f.port.outcome = DeliveryUncertain
	f.port.route = "route-1"
	f.add("urgent", 40)
	first := runFor(f, time.Hour, 30*time.Second)
	if len(first) < 7 || len(first) > 8 {
		t.Fatalf("submits in the hour = %d (%v), want 7 or 8", len(first), first)
	}
	if first[1].Sub(first[0]) != 30*time.Second {
		t.Fatalf("second submit %v after the first, want 30s", first[1].Sub(first[0]))
	}
	for i := 2; i < len(first); i++ {
		if gap := first[i].Sub(first[i-1]); gap < 10*time.Minute {
			t.Fatalf("submit %d came %v after the previous one, want at least 10 minutes", i, gap)
		}
	}
	if boundLines(f) != 1 {
		t.Fatalf("diagnostics = %v, want the unconfirmed text once", f.room.DeliveryDiagnostics())
	}
	if got := f.room.DeliveryDiagnostics(); !strings.Contains(strings.Join(got, "\n"), "unit-app hasn't confirmed the last mail. Teamup offers it again every 10 minutes until unit-app takes it.") {
		t.Fatalf("diagnostics = %v", got)
	}

	f.port.mu.Lock()
	f.port.route = "route-2"
	f.port.mu.Unlock()
	second := runFor(f, 5*time.Minute, 30*time.Second)
	if len(second) != 2 || second[1].Sub(second[0]) != 30*time.Second || second[0].Sub(f.now.Add(-5*time.Minute)) > 30*time.Second {
		t.Fatalf("submits after the route change = %v", second)
	}
}

func TestDeliveryActorRouteChangeLooksUpBeforeHandingOver(t *testing.T) {
	f := newActorFixture(t)
	setBoundSettings(t, f, 30000, 600000)
	f.port.outcome = DeliveryUncertain
	f.port.route = "link-1"
	f.add("urgent", 40)
	f.pump()
	if f.port.submissions != 1 {
		t.Fatalf("submissions = %d", f.port.submissions)
	}
	f.port.mu.Lock()
	f.port.route = "link-2"
	f.port.known = true
	f.port.mu.Unlock()
	f.now = f.now.Add(time.Second)
	f.pump()
	if f.port.submissions != 1 || f.actor.record.Batch != nil || f.actor.record.DeliveredThrough != 1 {
		t.Fatalf("submissions = %d, record = %+v", f.port.submissions, f.actor.record)
	}
}

func TestDeliveryActorWaitingBatchAcceptedByLookup(t *testing.T) {
	f := newActorFixture(t)
	setBoundSettings(t, f, 30000, 600000)
	f.port.outcome = DeliveryUncertain
	f.port.route = "r"
	f.add("urgent", 40)
	runFor(f, 3*time.Minute, 30*time.Second)
	if boundLines(f) != 1 || f.port.submissions != 2 {
		t.Fatalf("submissions = %d, diagnostics = %v", f.port.submissions, f.room.DeliveryDiagnostics())
	}
	f.port.mu.Lock()
	f.port.known = true
	f.port.mu.Unlock()
	runFor(f, time.Minute, 30*time.Second)
	if f.actor.record.Batch != nil || f.port.submissions != 2 || boundLines(f) != 0 {
		t.Fatalf("submissions = %d, record = %+v, diagnostics = %v", f.port.submissions, f.actor.record, f.room.DeliveryDiagnostics())
	}
}
