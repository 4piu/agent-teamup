package localroom

import (
	"errors"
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
	if len(first) != 7 {
		t.Fatalf("submits in the hour = %d (%v), want exactly 7", len(first), first)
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

func diagnosticLogs(f *actorFixture) int {
	n := 0
	for _, line := range f.logs {
		if strings.Contains(line, "hasn't confirmed the last mail") {
			n++
		}
	}
	return n
}

// Later hand-overs are spaced from the start of the previous one, not from when
// its outcome arrived: a hand-over that takes 45 s still leaves low_delay_ms
// between starts (R-8).
func TestDeliveryActorSpacingRunsFromTheStartOfTheHandOver(t *testing.T) {
	f := newActorFixture(t)
	setBoundSettings(t, f, 30000, 600000)
	f.port.outcome = DeliveryUncertain
	f.port.route = "r"
	var starts []time.Time
	f.port.onSubmit = func() {
		starts = append(starts, f.advance(0))
		f.advance(45 * time.Second)
	}
	f.add("urgent", 40)
	for end := f.clock().Add(40 * time.Minute); f.clock().Before(end); f.advance(5 * time.Second) {
		f.pump()
	}
	if len(starts) < 4 {
		t.Fatalf("hand-overs = %v", starts)
	}
	if gap := starts[1].Sub(starts[0]); gap < 30*time.Second {
		t.Fatalf("first replay started %v after the first, want at least fetch_interval_ms", gap)
	}
	for i := 2; i < len(starts); i++ {
		if gap := starts[i].Sub(starts[i-1]); gap < 10*time.Minute || gap > 10*time.Minute+10*time.Second {
			t.Fatalf("hand-over %d started %v after the previous start, want low_delay_ms (10m) from that start; starts %v", i, gap, starts)
		}
	}
}

// The unconfirmed text is shown once per batch, however many times it is
// offered again, and again for the next batch that stays unconfirmed (R-6).
func TestDeliveryActorUnconfirmedTextOncePerBatch(t *testing.T) {
	f := newActorFixture(t)
	setBoundSettings(t, f, 30000, 600000)
	f.port.outcome = DeliveryUncertain
	f.port.route = "r"
	f.add("urgent", 40)
	runFor(f, 2*time.Hour, 30*time.Second)
	if f.port.submissions < 12 || diagnosticLogs(f) != 1 || boundLines(f) != 1 {
		t.Fatalf("submissions %d, logged %d times, shown %d times", f.port.submissions, diagnosticLogs(f), boundLines(f))
	}
	f.port.mu.Lock()
	f.port.known = true
	f.port.mu.Unlock()
	runFor(f, time.Minute, 30*time.Second)
	if f.actor.record.Batch != nil || boundLines(f) != 0 {
		t.Fatalf("batch %+v, shown %d times", f.actor.record.Batch, boundLines(f))
	}
	f.port.mu.Lock()
	f.port.known = false
	f.port.mu.Unlock()
	f.add("urgent", 40)
	runFor(f, 20*time.Minute, 30*time.Second)
	if diagnosticLogs(f) != 2 || boundLines(f) != 1 {
		t.Fatalf("second batch: logged %d times, shown %d times", diagnosticLogs(f), boundLines(f))
	}
}

// A "not taken" outcome (a managed app dropped the prompt before take-in) is
// definite: it doesn't count toward the two hand-overs, shows no diagnostic and
// the batch is offered again at the normal spacing, with no low_delay_ms wait.
func TestDeliveryActorNotTakenIsNotUncertain(t *testing.T) {
	f := newActorFixture(t)
	setBoundSettings(t, f, 30000, 600000)
	f.port.outcome = DeliveryNotTaken
	f.port.route = "link"
	f.add("urgent", 40)
	submitted := runFor(f, 10*time.Minute, 30*time.Second)
	if len(submitted) < 15 {
		t.Fatalf("hand-overs in 10 minutes = %d (%v), want one per normal spacing", len(submitted), submitted)
	}
	for i := 1; i < len(submitted); i++ {
		if gap := submitted[i].Sub(submitted[i-1]); gap > time.Minute {
			t.Fatalf("hand-over %d came %v after the previous one, want the normal spacing", i, gap)
		}
	}
	if boundLines(f) != 0 || diagnosticLogs(f) != 0 || f.actor.waiting || f.actor.handed > 1 {
		t.Fatalf("waiting %v, handed %d, diagnostics %v", f.actor.waiting, f.actor.handed, f.room.DeliveryDiagnostics())
	}
	// Then the app takes it: accepted, nothing further.
	f.port.outcome = DeliveryAccepted
	runFor(f, time.Minute, 30*time.Second)
	if f.actor.record.Batch != nil {
		t.Fatalf("batch still in flight: %+v", f.actor.record.Batch)
	}
}

// A drop's reason reaches the log and Recent problems once per drop (connector.md
// §5); the "hasn't confirmed" wait text stays withheld.
func TestDeliveryActorNotTakenReasonIsLoggedOncePerDrop(t *testing.T) {
	f := newActorFixture(t)
	setBoundSettings(t, f, 30000, 600000)
	f.port.outcome = DeliveryNotTaken
	f.port.err = errors.New("Claude needs you.")
	f.port.route = "link"
	f.add("urgent", 40)
	f.pump()
	reasons := func() int {
		n := 0
		for _, line := range f.logs {
			if line == "Claude needs you." {
				n++
			}
		}
		return n
	}
	if reasons() != 1 || f.port.submissions != 1 {
		t.Fatalf("one drop: reason logged %d times in %v, submissions %d", reasons(), f.logs, f.port.submissions)
	}
	if !strings.Contains(strings.Join(f.room.DeliveryDiagnostics(), "\n"), "Claude needs you.") {
		t.Fatalf("diagnostics = %v", f.room.DeliveryDiagnostics())
	}
	runFor(f, 3*time.Minute, 30*time.Second)
	if reasons() != f.port.submissions || diagnosticLogs(f) != 0 || boundLines(f) != 0 {
		t.Fatalf("reason logged %d times for %d drops; wait text logs %d", reasons(), f.port.submissions, diagnosticLogs(f))
	}
}

// Drops mixed with uncertain outcomes: only the uncertain ones count (R-6).
func TestDeliveryActorOnlyUncertainOutcomesCountTowardTheBound(t *testing.T) {
	f := newActorFixture(t)
	setBoundSettings(t, f, 30000, 600000)
	f.port.route = "link"
	f.port.outcome = DeliveryUncertain
	f.add("urgent", 40)
	f.pump()
	f.port.outcome = DeliveryNotTaken
	runFor(f, 5*time.Minute, 30*time.Second)
	if f.actor.waiting || boundLines(f) != 0 {
		t.Fatalf("drops after one uncertain hand-over made the batch wait: waiting %v", f.actor.waiting)
	}
	f.port.outcome = DeliveryUncertain
	runFor(f, 2*time.Minute, 30*time.Second)
	if !f.actor.waiting || boundLines(f) != 1 {
		t.Fatalf("a second uncertain hand-over should start the wait: waiting %v", f.actor.waiting)
	}
}
