//go:build acceptance

package p3storage

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// eventsFor reports, for each wanted resource ID, the sequences of the durable
// frames about it, and the order in which the IDs first arrived. Durable
// frames carry resource IDs, not message text.
func eventsFor(l *ledger, ids []string) (seqs map[string][]int64, order []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	want := map[string]bool{}
	for _, id := range ids {
		want[id] = true
	}
	seqs = map[string][]int64{}
	for _, fr := range l.frames {
		if fr.Event != "durable.event" {
			continue
		}
		var d struct {
			Sequence   int64  `json:"sequence"`
			ResourceID string `json:"resource_id"`
		}
		if json.Unmarshal([]byte(fr.Data), &d) != nil || !want[d.ResourceID] {
			continue
		}
		if len(seqs[d.ResourceID]) == 0 {
			order = append(order, d.ResourceID)
		}
		seqs[d.ResourceID] = append(seqs[d.ResourceID], d.Sequence)
	}
	return seqs, order
}

// sawAll is how many of ids have at least one frame.
func sawAll(l *ledger, ids []string) int {
	seqs, _ := eventsFor(l, ids)
	return len(seqs)
}

// noRepeat fails when any sequence for any of ids was delivered twice.
func noRepeat(t *testing.T, l *ledger, ids []string, who string) {
	t.Helper()
	seqs, _ := eventsFor(l, ids)
	all := map[int64]bool{}
	for id, list := range seqs {
		for _, q := range list {
			if all[q] {
				t.Fatalf("%s: sequence %d (about %s) was delivered twice:\n%s", who, q, id, l.text())
			}
			all[q] = true
		}
	}
}

// D1: the client's network goes away for 20 s while 10 events happen; it
// reconnects with its last cursor and gets exactly those 10, once, in order,
// with no snapshot, then live events (contract A8 D1).
func TestD1DropAndReplay(t *testing.T) {
	f := newFixture(t)
	f.up()
	op := f.sender()
	memberID, conn := f.connectOrFatal("d1", "D1 Agent")
	channel := f.channelID(op)
	cursor := f.through(op)
	p := f.newProxy("d1")
	before := f.openLedgerAt(p.path, conn.Handle, cursor, false)
	p.blackhole(true)
	time.Sleep(20 * time.Second)
	var want []string
	for i := 1; i <= 10; i++ {
		want = append(want, f.post(op, channel, memberID, sprintf("d1-event-%02d", i), nil).ID)
	}
	before.stop()

	back := f.connect("d1", "D1 Agent", nil)
	if back.Handle == "" {
		t.Fatalf("reconnect refused: %d %s", back.Result.Status, back.Result.Body)
	}
	stream := f.openLedger(back.Handle, cursor)
	f.waitFor(30*time.Second, func() bool { return sawAll(stream, want) == len(want) }, "all 10 replayed events within 30 s")
	noRepeat(t, stream, want, "replay")
	_, order := eventsFor(stream, want)
	if strings.Join(order, ",") != strings.Join(want, ",") {
		t.Fatalf("replay order %v, want %v", order, want)
	}
	if stream.count("live.snapshot") != 0 {
		t.Fatalf("a valid cursor must get no snapshot frame:\n%s", stream.text())
	}
	live := f.post(op, channel, memberID, "d1-live-after", nil).ID
	f.waitFor(10*time.Second, func() bool { return sawAll(stream, []string{live}) == 1 }, "the live event after replay")
	noRepeat(t, stream, append(want, live), "after replay")
}

// D2: the room restarts with three clients connected: two scripted, and the
// real Claude connector driven model-free over stdio. The scripted clients
// reconnect and resume from their cursors; the real connector's next tool call
// after the restart succeeds with no restart of the connector (contract A10 D2).
// Other apps' reconnect is P4 acceptance.
func TestD2RoomRestart(t *testing.T) {
	f := newFixture(t)
	f.up()
	op := f.sender()
	channel := f.channelID(op)
	type client struct {
		subject, name string
		member        string
		cursor        int64
	}
	clients := []*client{{subject: "d2a", name: "D2 A"}, {subject: "d2b", name: "D2 B"}}
	for _, c := range clients {
		var conn connection
		c.member, conn = f.connectOrFatal(c.subject, c.name)
		c.cursor = f.through(op)
		f.openLedger(conn.Handle, c.cursor)
	}
	real := f.startClaude("d2d2d2d2-1111-4222-8333-944455566677")
	real.join("p3-d2")
	if text, isErr := real.inbox(); isErr {
		t.Fatalf("fixture precondition: the real connector cannot read its inbox: %s", text)
	}
	before := f.post(op, channel, clients[0].member, "d2-before-restart", nil).ID
	f.restart()
	op = f.sender()
	ledgers := make([]*ledger, len(clients))
	deadline := time.Now().Add(120 * time.Second)
	for i, c := range clients {
		var conn connection
		for time.Now().Before(deadline) {
			if conn = f.connect(c.subject, c.name, nil); conn.Handle != "" {
				break
			}
			time.Sleep(250 * time.Millisecond)
		}
		if conn.Handle == "" {
			t.Fatalf("%s did not reconnect within 120 s: %d %s", c.name, conn.Result.Status, conn.Result.Body)
		}
		ledgers[i] = f.openLedger(conn.Handle, c.cursor)
	}
	after := f.post(op, channel, clients[0].member, "d2-after-restart", nil).ID
	for i, c := range clients {
		want := []string{before, after}
		f.waitFor(20*time.Second, func() bool { return sawAll(ledgers[i], want) == 2 }, c.name+" receiving the pre-restart and post-restart events")
		noRepeat(t, ledgers[i], want, c.name)
		if ledgers[i].count("live.snapshot") != 0 {
			t.Fatalf("%s resumed from its cursor but was sent a snapshot:\n%s", c.name, ledgers[i].text())
		}
		if got := f.member(op, c.member).Presence; got != "online" {
			t.Fatalf("%s presence %q after reconnect", c.name, got)
		}
	}
	// The shipping connector: its next tool call must succeed, unaided.
	if text, isErr := real.inbox(); isErr {
		t.Fatalf("the real connector's next tool call after the room restart failed (it was not restarted):\n%s\nstderr:\n%s", text, real.log())
	}
}

// durableSeqs lists the sequence of every durable.event frame in arrival order.
func durableSeqs(l *ledger) []int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []int64
	for _, fr := range l.frames {
		if fr.Event != "durable.event" {
			continue
		}
		var d struct {
			Sequence int64 `json:"sequence"`
		}
		if json.Unmarshal([]byte(fr.Data), &d) == nil && d.Sequence > 0 {
			out = append(out, d.Sequence)
		}
	}
	return out
}

// D3: cursor edge cases with events arriving continuously. A missing cursor and
// a cursor beyond W each get exactly one frame live.snapshot data carrying
// cursor_reset:true and cursor:W (id W), never HTTP 400 or 410, and the snapshot is atomic: the first
// durable event after it is exactly W+1, none is at or before W, and no
// sequence repeats (contract A10 D3). A cursor below the floor (made by deleting a
// channel, fact F1) gets the same.
func TestD3CursorEdges(t *testing.T) {
	f := newFixture(t)
	f.up()
	op := f.sender()
	memberID, conn := f.connectOrFatal("d3", "D3 Agent")
	channel := f.channelID(op)
	// A cursor below the floor: deleting a channel raises the floor to the
	// highest sequence of the events it removes (the only way in the product).
	belowFloor := f.through(op)
	var made struct {
		Channel struct {
			ID       string `json:"id"`
			Revision int    `json:"revision"`
		} `json:"channel"`
		ID       string `json:"id"`
		Revision int    `json:"revision"`
	}
	f.do(http.MethodPost, "/v1/channels", op, map[string]any{"name": "d3-floor"}).decode(t, &made)
	floorChannel := made.Channel.ID
	if floorChannel == "" {
		floorChannel = made.ID
	}
	floorMember, _ := f.connectOrFatal("d3-floor", "D3 Floor")
	f.post(op, floorChannel, floorMember, "d3-floor-post", nil)
	id, rev := made.Channel.ID, made.Channel.Revision
	if id == "" {
		id, rev = made.ID, made.Revision
	}
	if id == "" {
		t.Fatal("fixture precondition: channel create returned no id")
	}
	if r := f.do(http.MethodPost, "/v1/channels/"+id+":delete", op, map[string]any{"expected_revision": rev}); r.Status >= 300 {
		t.Fatalf("fixture precondition: channel delete to raise the floor: %d %s", r.Status, r.Body)
	}
	f.socketQuiet()
	// Four sending members, each below its own per-actor limit (one send per
	// 1.2 s, offset so they interleave). A 429 is a pause for the room's
	// retry_after_ms and a retry of the same message; every attempt is logged.
	type actor struct {
		handle string
	}
	actors := []actor{{op}}
	for i := 1; i <= 3; i++ {
		_, c := f.connectOrFatal(sprintf("d3-sender-%d", i), sprintf("D3 Sender %d", i))
		actors = append(actors, actor{c.Handle})
	}
	stop := make(chan struct{})
	var flow sync.WaitGroup
	sends := &sendLog{}
	t.Cleanup(func() { sends.dump(filepath.Join(f.root, "d3-sends.log")) })
	for k, a := range actors {
		flow.Add(1)
		go func(k int, handle string) {
			defer flow.Done()
			select {
			case <-stop:
				return
			case <-time.After(time.Duration(k) * 300 * time.Millisecond):
			}
			for n := 1; ; n++ {
				text := sprintf("d3-flow-%d-%05d", k, n)
				for attempt := 1; ; attempt++ {
					at := time.Now()
					m, status, retry, raw, err := f.postAttempt(handle, channel, memberID, text, nil, "")
					sends.add(k, text, attempt, at, status, m.ID, retry, raw, err)
					if status != http.StatusTooManyRequests {
						break
					}
					select {
					case <-stop:
						return
					case <-time.After(retry + 10*time.Millisecond):
					}
				}
				select {
				case <-stop:
					return
				case <-time.After(1200 * time.Millisecond):
				}
			}
		}(k, a.handle)
	}
	defer func() { close(stop); flow.Wait() }()
	time.Sleep(2 * time.Second)
	for _, edge := range []struct {
		name  string
		after int64
	}{{"missing", -1}, {"beyond W", 1 << 40}, {"below floor", belowFloor}} {
		name, after := edge.name, edge.after
		opened := time.Now()
		stream := f.openLedgerAt(f.socket(), conn.Handle, after, true)
		tag := strings.ReplaceAll(name, " ", "-")
		t.Cleanup(func() { stream.dump(filepath.Join(f.root, "d3-frames-"+tag+".log")) })
		f.waitFor(5*time.Second, func() bool { return stream.frameCount() > 0 }, name+": first frame")
		stream.mu.Lock()
		first := stream.frames[0]
		stream.mu.Unlock()
		var doc struct {
			Reset   bool            `json:"cursor_reset"`
			Cursor  int64           `json:"cursor"`
			Members json.RawMessage `json:"members"`
			Runtime json.RawMessage `json:"runtime"`
		}
		if json.Unmarshal([]byte(first.Data), &doc) != nil || !doc.Reset || len(doc.Members) == 0 || len(doc.Runtime) == 0 || doc.Cursor < 1 {
			t.Fatalf("%s: first frame is not live.snapshot data with cursor_reset:true, cursor:W, members and runtime: event=%s data=%.300s", name, first.Event, first.Data)
		}
		if first.Event != "live.snapshot" || first.ID != sprintf("%d", doc.Cursor) {
			t.Fatalf("%s: snapshot frame is event %q id %q, want live.snapshot with id %d", name, first.Event, first.ID, doc.Cursor)
		}
		// the senders must be active across the snapshot, not merely start after it
		f.waitFor(5*time.Second, func() bool { return !time.Now().Before(first.At.Add(1500 * time.Millisecond)) }, name+": 1.5 s after the snapshot")
		if before := sends.createdIn(opened.Add(-1500*time.Millisecond), first.At); before == 0 {
			t.Fatalf("%s: no send began in the 1.5 s before the snapshot frame (opened %s, frame %s): the senders were not active across the snapshot", name, opened.Format("15:04:05.000000"), first.At.Format("15:04:05.000000"))
		}
		if after := sends.createdIn(first.At, first.At.Add(1500*time.Millisecond)); after == 0 {
			t.Fatalf("%s: no send began in the 1.5 s after the snapshot frame at %s", name, first.At.Format("15:04:05.000000"))
		}
		f.waitFor(40*time.Second, func() bool { return len(durableSeqs(stream)) >= 20 }, name+": 20 live events after the snapshot (40 s budget)")
		seqs := durableSeqs(stream)
		if seqs[0] != doc.Cursor+1 {
			t.Fatalf("%s: snapshot at W=%d but the first live event is %d, want exactly W+1 (sequences %v)", name, doc.Cursor, seqs[0], seqs[:5])
		}
		seen := map[int64]bool{}
		for i, q := range seqs {
			if q <= doc.Cursor || seen[q] || (i > 0 && q <= seqs[i-1]) {
				t.Fatalf("%s: live sequences must be strictly increasing and above W=%d, got %v", name, doc.Cursor, seqs)
			}
			seen[q] = true
		}
		stream.mu.Lock()
		resets := 0
		for _, fr := range stream.frames {
			var d struct {
				Reset bool `json:"cursor_reset"`
			}
			if json.Unmarshal([]byte(fr.Data), &d) == nil && d.Reset {
				resets++
			}
		}
		stream.mu.Unlock()
		if resets != 1 {
			t.Fatalf("%s: %d cursor_reset frames, want exactly one", name, resets)
		}
	}
	close(stop)
	flow.Wait()
	stop = make(chan struct{}) // the deferred close must not panic
	sends.mu.Lock()
	other := append([]string{}, sends.other...)
	sends.mu.Unlock()
	if len(other) > 0 {
		t.Fatalf("%d send attempt(s) failed other than by rate limit (see d3-sends.log): %s", len(other), other[0])
	}
}

// D4: with the room gone, a real connector retries at 250 ms, doubling, capped
// at 10 s. A listener on the room's socket path records every attempt.
func TestD4ReconnectBackoff(t *testing.T) {
	f := newFixture(t)
	f.up()
	// The heartbeat (timeout/3) must fall outside the 55 s window: 600 000 ms
	// makes it 200 s (A12). The setting is applied before the connector starts.
	f.setConnectionTimeout(f.sender(), 600000)
	host := f.startClaude("d4d4d4d4-1111-4222-8333-944455566677")
	host.join("p3-d4")
	socket := f.socket()
	var mu sync.Mutex
	var dials []time.Time
	var ln net.Listener
	bound := make(chan struct{})
	// The recorder starts before the room stops and binds the socket path the
	// moment the room lets go of it, so the first dials are not missed.
	go func() {
		defer close(bound)
		for {
			if l, err := net.Listen("unix", socket); err == nil {
				ln = l
				return
			}
			time.Sleep(2 * time.Millisecond)
		}
	}()
	stopBegan := time.Now()
	f.down()
	stopDone := time.Now()
	select {
	case <-bound:
	case <-time.After(10 * time.Second):
		t.Fatalf("fixture precondition: could not bind the room's socket path %s after the room stopped", socket)
	}
	boundAt := time.Now()
	t.Cleanup(func() { _ = ln.Close(); _ = os.Remove(socket) })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			dials = append(dials, time.Now())
			mu.Unlock()
			_ = c.Close()
		}
	}()
	time.Sleep(55 * time.Second)
	mu.Lock()
	cutoff := time.Now()
	mu.Unlock()
	time.Sleep(time.Second) // grace: let an attempt that straddles the cutoff finish
	mu.Lock()
	stamps := append([]time.Time{}, dials...)
	mu.Unlock()
	t.Logf("room stop began %s, finished %s; recorder bound %s; observation cutoff %s; dials recorded until %s", stopBegan.Format("15:04:05.000000"), stopDone.Format("15:04:05.000000"), boundAt.Format("15:04:05.000000"), cutoff.Format("15:04:05.000000"), time.Now().Format("15:04:05.000000"))
	attempts, boundary, err := groupAttempts(stamps, cutoff)
	if boundary != "" {
		t.Logf("observation boundary: %s", boundary)
	}
	if err != nil {
		t.Fatalf("%v; dial offsets (ms from the first): %v", err, offsetsMS(stamps))
	}
	var gaps []time.Duration
	for i := 1; i < len(attempts); i++ {
		gaps = append(gaps, attempts[i].Sub(attempts[i-1]))
	}
	t.Logf("%d dials, %d attempts; attempt gaps (ms): %v; raw dial offsets (ms): %v", len(stamps), len(attempts), gapsMS(gaps), offsetsMS(stamps))
	if len(gaps) < 8 {
		t.Fatalf("only %d reconnect attempts in 55 s (gaps %v), want at least 9", len(attempts), gapsMS(gaps))
	}
	if reason := backoffViolation(gaps); reason != "" {
		t.Fatalf("%s; gaps (ms) %v", reason, gapsMS(gaps))
	}
}

func gapsMS(gaps []time.Duration) []int {
	out := make([]int, len(gaps))
	for i, g := range gaps {
		out[i] = int(g / time.Millisecond)
	}
	return out
}

// dialsPerAttempt is source-backed (developer fact, base 15ac914f): while the
// room socket is down, one reconnect-loop pass makes two failed dials, the
// event stream and then the bootstrap, before the backoff sleep.
const dialsPerAttempt = 2

// groupAttempts turns raw dial times into attempt times. The observation ends
// at cutoff but dials keep being recorded for a grace second, so an attempt that
// straddled the cutoff is seen complete. Dials are grouped by the fixed count
// only: every group whose first dial is at or before the cutoff must be two
// dials less than 100 ms apart, with a gap of at least 100 ms to the next group;
// anything else fails. Groups that start after the cutoff are not part of the
// observation and are dropped. A counted group whose second dial fell after the
// cutoff is reported as straddling it.
func groupAttempts(stamps []time.Time, cutoff time.Time) (attempts []time.Time, boundary string, err error) {
	for i := 0; i < len(stamps); i += dialsPerAttempt {
		if stamps[i].After(cutoff) {
			break
		}
		if i+1 >= len(stamps) {
			return nil, "", fmt.Errorf("an incomplete group of 1 dial at dial %d, %s before the cutoff, still alone after the grace second", i+1, cutoff.Sub(stamps[i]))
		}
		if d := stamps[i+1].Sub(stamps[i]); d > 100*time.Millisecond {
			return nil, "", fmt.Errorf("dials %d and %d are %s apart: not one attempt of %d dials", i+1, i+2, d, dialsPerAttempt)
		}
		if i+2 < len(stamps) {
			if d := stamps[i+2].Sub(stamps[i+1]); d < 100*time.Millisecond {
				return nil, "", fmt.Errorf("dials %d and %d are %s apart: a group larger than %d dials", i+2, i+3, d, dialsPerAttempt)
			}
		}
		if stamps[i+1].After(cutoff) {
			boundary = fmt.Sprintf("attempt at dials %d-%d straddled the cutoff %s (dials %s and %s), completed during the grace second",
				i+1, i+2, cutoff.Format("15:04:05.000000"), stamps[i].Format("15:04:05.000000"), stamps[i+1].Format("15:04:05.000000"))
		}
		attempts = append(attempts, stamps[i])
	}
	return attempts, boundary, nil
}

func offsetsMS(stamps []time.Time) []int {
	out := make([]int, len(stamps))
	for i, s := range stamps {
		out[i] = int(s.Sub(stamps[0]) / time.Millisecond)
	}
	return out
}

// backoffViolation checks the gaps between consecutive attempts: 250 ms,
// doubling, capped at 10 000 ms, each within 10 percent (contract D7, A11).
func backoffViolation(gaps []time.Duration) string {
	want := 250 * time.Millisecond
	for i, g := range gaps {
		lo, hi := want-want/10, want+want/10
		if g < lo || g > hi {
			return sprintf("gap %d is %s, want %s (+-10%%)", i+1, g, want)
		}
		if want *= 2; want > 10*time.Second {
			want = 10 * time.Second
		}
	}
	return ""
}

var _ = http.StatusOK
