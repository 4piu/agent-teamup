package localroom

import (
	"errors"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func (f *actorFixture) traced() *[]string {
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

// T-1: an unchanged hold is written again every ten minutes, not before.
func TestDeliveryTraceRepeatsAnUnchangedHoldEveryTenMinutes(t *testing.T) {
	f := newActorFixture(t)
	lines := f.traced()
	f.add("urgent", 40)
	f.pause(true)
	f.pump()
	f.now = f.now.Add(9 * time.Minute)
	f.pump()
	if n := countPrefix(*lines, "held: mail paused"); n != 1 {
		t.Fatalf("written %d times before ten minutes: %q", n, *lines)
	}
	f.now = f.now.Add(2 * time.Minute)
	f.pump()
	if n := countPrefix(*lines, "held: mail paused"); n != 2 {
		t.Fatalf("written %d times after ten minutes: %q", n, *lines)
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
	root := t.TempDir()
	f.room.options.ProjectRoot = root
	line := strings.Repeat("x", 1000)
	for i := 0; i < 1500; i++ {
		f.room.Trace(line)
	}
	dir := filepath.Join(root, ".teamup", "logs", "connectors")
	info, err := os.Stat(filepath.Join(dir, "own.trace"))
	if err != nil || info.Mode().Perm() != 0600 {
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
