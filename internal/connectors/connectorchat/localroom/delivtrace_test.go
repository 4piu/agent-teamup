package localroom

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/settings"
)

func (f *actorFixture) traced() *[]string {
	var lines []string
	f.actor.trace = func(s string) {
		if !strings.HasPrefix(s, "record loaded ") && !strings.HasPrefix(s, "record saved ") {
			lines = append(lines, s)
		}
	}
	return &lines
}

func (f *actorFixture) tracedAll() *[]string {
	var lines []string
	f.actor.trace = func(s string) { lines = append(lines, s) }
	return &lines
}

func countPrefix(lines []string, prefix string) int {
	n := 0
	for _, l := range lines {
		if strings.HasPrefix(l, prefix) {
			n++
		}
	}
	return n
}

// T-1: each gate that stops a landing maps to its held reason, named once.
func TestDeliveryTraceNamesEachHoldOnce(t *testing.T) {
	f := newActorFixture(t)
	lines := f.traced()
	f.add("urgent", 40)

	f.pause(true)
	for i := 0; i < 3; i++ {
		f.now = f.now.Add(time.Second)
		f.pump()
	}
	if got := *lines; len(got) != 1 || got[0] != "held: mail paused" {
		t.Fatalf("paused: %q", got)
	}

	f.pause(false)
	f.port.state.Busy = true
	f.now = f.now.Add(time.Second)
	f.pump()
	f.pump()
	if got := *lines; len(got) != 2 || got[1] != "held: app busy" {
		t.Fatalf("busy: %q", got)
	}

	f.port.state.Busy = false
	f.room.mu.Lock()
	f.room.contextSnapshot.Members[0].Membership = "removed"
	f.room.mu.Unlock()
	f.now = f.now.Add(time.Second)
	f.pump()
	if got := *lines; got[len(got)-1] != "held: membership not active" {
		t.Fatalf("membership: %q", got)
	}

	f.room.mu.Lock()
	f.room.contextSnapshot.Members[0].Membership = "active"
	f.room.mu.Unlock()
	f.actor.port = nil
	f.now = f.now.Add(time.Second)
	f.pump()
	if got := *lines; got[len(got)-1] != "held: no link" {
		t.Fatalf("no link: %q", got)
	}

	f.room.closed = true
	f.now = f.now.Add(time.Second)
	f.pump()
	if got := *lines; got[len(got)-1] != "held: room closed" {
		t.Fatalf("closed: %q", got)
	}
}

func TestDeliveryTraceRecordsClientRecordLoadAndSave(t *testing.T) {
	f := newActorFixture(t)
	lines := f.tracedAll()
	f.actor.step(context.Background(), f.clock())
	if !reviewerTraceHasPrefix(*lines, "record loaded rev 0: delivered through 0, instructions through 0") {
		t.Fatalf("load trace = %#v", *lines)
	}
	r := f.actor.record.Clone()
	r.DeliveredThrough = 7
	r.InstructionsThrough = 6
	f.actor.save(context.Background(), r, "")
	if !reviewerTraceHasPrefix(*lines, "record saved rev 1: delivered through 7, instructions through 6") {
		t.Fatalf("save trace = %#v", *lines)
	}
}

// T-1: an unchanged hold is written again every ten minutes, not before.
func TestDeliveryTraceRepeatsAnUnchangedHoldEveryTenMinutes(t *testing.T) {
	f := newActorFixture(t)
	lines := f.traced()
	f.add("urgent", 40)
	f.port.state.Busy = true
	f.pump()
	f.now = f.now.Add(9 * time.Minute)
	f.pump()
	if n := countPrefix(*lines, "held: app busy"); n != 1 {
		t.Fatalf("written %d times before ten minutes: %q", n, *lines)
	}
	f.now = f.now.Add(2 * time.Minute)
	f.pump()
	if n := countPrefix(*lines, "held: app busy"); n != 2 {
		t.Fatalf("written %d times after ten minutes: %q", n, *lines)
	}
}

// T-1: a pause is named once, with or without waiting mail, and again only
// after it clears and returns.
func TestDeliveryTraceNamesAPauseOnce(t *testing.T) {
	for name, withMail := range map[string]bool{"empty": false, "with mail": true} {
		t.Run(name, func(t *testing.T) {
			f := newActorFixture(t)
			lines := f.traced()
			if withMail {
				f.add("urgent", 40)
			}
			f.pause(true)
			f.pump()
			f.now = f.now.Add(25 * time.Minute)
			f.pump()
			f.now = f.now.Add(25 * time.Minute)
			f.pump()
			if got := *lines; len(got) != 1 || got[0] != "held: mail paused" {
				t.Fatalf("one pause: %q", got)
			}
			f.pause(false)
			f.now = f.now.Add(time.Second)
			f.pump()
			f.pause(true)
			f.pump()
			if n := countPrefix(*lines, "held: mail paused"); n != 2 {
				t.Fatalf("after clearing and pausing again: %q", *lines)
			}
		})
	}
}

// T-1: a step that lands or has no mail writes no hold; the plan is traced.
func TestDeliveryTraceLandingAndIdleWriteNoHold(t *testing.T) {
	f := newActorFixture(t)
	lines := f.traced()
	f.pump()
	f.add("urgent", 40)
	f.pump()
	if f.actor.record.DeliveredThrough != 1 {
		t.Fatal(f.actor.record)
	}
	if n := countPrefix(*lines, "held:"); n != 0 {
		t.Fatalf("holds: %q", *lines)
	}
	if n := countPrefix(*lines, "read 1 messages through 1, batch bat_"); n != 1 {
		t.Fatalf("plan line: %q", *lines)
	}
}

// T-1: a batch in flight and a retry wait are held with their batch.
func TestDeliveryTraceNamesBatchHolds(t *testing.T) {
	f := newActorFixture(t)
	lines := f.traced()
	f.port.outcome = DeliveryRefused
	f.add("urgent", 40)
	f.port.outcome = DeliveryUncertain
	f.pump()
	f.pump()
	var held []string
	for _, l := range *lines {
		if strings.HasPrefix(l, "held: ") {
			held = append(held, l)
		}
	}
	if len(held) == 0 || !strings.HasPrefix(held[0], "held: waiting to retry bat_") || !strings.Contains(held[0], " at 2026-10-29T00:00:") {
		t.Fatalf("held: %q", held)
	}
}

// Interfaces: the trace file is private, rotated at 1 MiB keeping one old file,
// and never in Recent problems (A-4's connector half).
func TestRoomTraceWritesPrivateRotatingFile(t *testing.T) {
	f := newActorFixture(t)
	root := diagnosticProject(t)
	f.room.options.ProjectRoot = root
	line := strings.Repeat("x", 1000)
	for i := 0; i < 1500; i++ {
		f.room.Trace(line)
	}
	dir := filepath.Join(root, ".teamup", "logs", "connectors")
	info, err := os.Stat(filepath.Join(dir, "own.trace"))
	if err != nil || !privateDiagnosticFile(filepath.Join(dir, "own.trace"), info) {
		t.Fatal(err, info)
	}
	if info.Size() > 1<<20 {
		t.Fatalf("current file is %d bytes", info.Size())
	}
	if _, err := os.Stat(filepath.Join(dir, "own.trace.1")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "own.trace.2")); err == nil {
		t.Fatal("more than one old file kept")
	}
	if len(f.room.RecentProblems()) != 0 {
		t.Fatalf("trace reached recent problems: %q", f.room.RecentProblems())
	}
}

// T-5: a trace that can't be written is dropped, with one diagnostic an hour.
func TestRoomTraceFailureIsDroppedWithOneDiagnostic(t *testing.T) {
	f := newActorFixture(t)
	root := t.TempDir()
	f.room.options.ProjectRoot = root
	if err := os.MkdirAll(filepath.Join(root, ".teamup"), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(root, ".teamup"), 0o700) })
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory modes")
	}
	for i := 0; i < 5; i++ {
		f.room.Trace("held: mail paused")
	}
	n := 0
	for _, p := range f.room.RecentProblems() {
		if strings.Contains(p, "Couldn't write the delivery trace: ") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("diagnostics: %q", f.room.RecentProblems())
	}
}

type failingTransport struct{}

func (failingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("connection refused")
}

// T-1: a room that can't be read, or whose session is gone, holds with "room
// not loaded" while mail is known to be waiting. (landingBlock's "no session"
// is behind the same session check and only reachable in a race.)
func TestDeliveryTraceNamesRoomNotLoaded(t *testing.T) {
	for name, lose := range map[string]func(*Room){
		"unreadable": func(r *Room) { r.session.client = &http.Client{Transport: failingTransport{}} },
		"no session": func(r *Room) { r.connected = false },
	} {
		t.Run(name, func(t *testing.T) {
			f := newActorFixture(t)
			lines := f.traced()
			f.add("urgent", 40)
			f.room.mu.Lock()
			lose(f.room)
			f.room.mu.Unlock()
			f.actor.loaded = false
			f.actor.summary.Count = 1
			f.now = f.now.Add(time.Second)
			f.pump()
			if got := *lines; len(got) == 0 || got[len(got)-1] != "held: room not loaded" {
				t.Fatalf("held: %q", got)
			}
		})
	}
}

// T-1: a batch the app is working on, and one handed over on another route,
// are held with their batch and route.
func TestDeliveryTraceNamesBatchInFlightAndOtherRoute(t *testing.T) {
	f := newActorFixture(t)
	lines := f.traced()
	f.add("urgent", 40)
	f.actor.summary.Count = 1
	f.actor.record.Batch = &connectorchat.LandingBatch{ID: "bat_one"}
	f.actor.nativeActive = true
	f.actor.submitStartedAt = f.now
	f.actor.batchRoute = f.port.RouteID()
	f.actor.holdBatch(f.room.ctx, f.now)
	if got := *lines; len(got) != 1 || got[0] != "held: batch in flight bat_one since 2026-10-29T00:00:00.000Z" {
		t.Fatalf("in flight: %q", got)
	}
	f.actor.batchRoute = "route_old"
	f.port.route = "route_new"
	f.actor.holdBatch(f.room.ctx, f.now)
	if got := *lines; got[len(got)-1] != "held: batch for another route route_old" {
		t.Fatalf("other route: %q", got)
	}
}

// T-1: the policy gates are named: a priority switched off, and a delay that
// has not yet elapsed.
func TestDeliveryTraceNamesPolicyHolds(t *testing.T) {
	f := newActorFixture(t)
	lines := f.traced()
	f.add("normal", 40)
	f.pump()
	if got := *lines; len(got) != 1 || got[0] != "held: waiting for the normal delay until 2026-10-29T00:00:01.000Z" {
		t.Fatalf("delay: %q", got)
	}

	g := newActorFixture(t)
	lines = g.traced()
	cfg := settings.Defaults()
	cfg.LowDelayMS = -1
	snapshot, err := settings.NewSnapshot(cfg)
	if err != nil {
		t.Fatal(err)
	}
	g.room.mu.Lock()
	g.room.session.settings = snapshot
	g.room.mu.Unlock()
	g.add("low", 40)
	g.pump()
	if got := *lines; len(got) != 1 || got[0] != "held: nothing due: low mail off" {
		t.Fatalf("off: %q", got)
	}
}

// T-1: a record save waiting to retry, a failed read and the one-step skip are
// named.
func TestDeliveryTraceNamesSaveReadAndSkipHolds(t *testing.T) {
	f := newActorFixture(t)
	lines := f.traced()
	f.add("normal", 40)
	f.pump()
	*lines = nil
	f.actor.heldKey = ""
	f.actor.skipPlan = true
	f.actor.step(f.room.ctx, f.now)
	if got := *lines; got[len(got)-1] != "held: not the current session" {
		t.Fatalf("skip: %q", got)
	}

	pending := f.actor.record.Clone()
	f.actor.pending = &pending
	f.actor.retryAt = f.now.Add(5 * time.Second)
	f.actor.nextCheck = f.now.Add(time.Hour)
	f.actor.step(f.room.ctx, f.now)
	if got := *lines; got[len(got)-1] != "held: saving the delivery record, retry at 2026-10-29T00:00:05.000Z" {
		t.Fatalf("saving: %q", got)
	}

	f.actor.pending = nil
	f.actor.dirty = true
	f.room.mu.Lock()
	f.room.session.client = &http.Client{Transport: failingTransport{}}
	f.room.mu.Unlock()
	f.actor.step(f.room.ctx, f.now)
	if got := *lines; !strings.HasPrefix(got[len(got)-1], "held: couldn't read waiting mail: ") {
		t.Fatalf("read: %q", got)
	}
}

// T-1: the session gates of a landing name "no session" (a room that is not
// connected) and "not the current session" (an actor on an older generation).
func TestDeliveryTraceNamesSessionGates(t *testing.T) {
	f := newActorFixture(t)
	f.add("normal", 40)
	f.pump()
	f.room.mu.Lock()
	f.room.connected = false
	f.room.mu.Unlock()
	if got := f.actor.landingBlock(); got != "no session" {
		t.Fatalf("landingBlock = %q", got)
	}

	g := newActorFixture(t)
	g.add("normal", 40)
	g.pump()
	g.actor.record.Batch = &connectorchat.LandingBatch{ID: "bat_one"}
	g.actor.generation = 99
	if got := g.actor.native(g.room.ctx, false, connectorchat.Prompt{Text: "x"}); got != "not the current session" {
		t.Fatalf("native = %q", got)
	}
}

// T-1 with BIGDELETE M-1: paused mail reads nothing, yet its hold is named
// even though no summary has been read.
func TestDeliveryTraceNamesPausedHoldWithoutReadingMail(t *testing.T) {
	f := newActorFixture(t)
	lines := f.traced()
	f.pause(true)
	f.add("urgent", 40)
	f.pump()
	f.now = f.now.Add(time.Second)
	f.pump()
	if got := *lines; len(got) != 1 || got[0] != "held: mail paused" {
		t.Fatalf("held: %q", got)
	}
	if f.actor.summary.Count != 0 {
		t.Fatalf("paused mail was read: %+v", f.actor.summary)
	}
}
