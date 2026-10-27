//go:build acceptance

package p3storage

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// markerIndexes returns, per marker, how many durable frames mention it.
func markerCounts(l *ledger, markers []string) map[string]int {
	l.mu.Lock()
	defer l.mu.Unlock()
	counts := map[string]int{}
	for _, fr := range l.frames {
		if fr.Event != "durable.event" {
			continue
		}
		for _, m := range markers {
			if strings.Contains(fr.Data, m) {
				counts[m]++
			}
		}
	}
	return counts
}

// order returns the markers in the order their first frame arrived.
func markerOrder(l *ledger, markers []string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	seen := map[string]bool{}
	var out []string
	for _, fr := range l.frames {
		if fr.Event != "durable.event" {
			continue
		}
		for _, m := range markers {
			if !seen[m] && strings.Contains(fr.Data, m) {
				seen[m] = true
				out = append(out, m)
			}
		}
	}
	return out
}

func markers(prefix string, n int) []string {
	var out []string
	for i := 1; i <= n; i++ {
		out = append(out, sprintf("%s-%02d", prefix, i))
	}
	return out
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
	want := markers("d1-event", 10)
	for _, m := range want {
		f.post(op, channel, memberID, m, nil)
	}
	before.stop()

	back := f.connect("d1", "D1 Agent", nil)
	if back.Handle == "" {
		t.Fatalf("reconnect refused: %d %s", back.Result.Status, back.Result.Body)
	}
	stream := f.openLedger(back.Handle, cursor)
	f.waitFor(30*time.Second, func() bool {
		c := markerCounts(stream, want)
		return len(c) == len(want)
	}, "all 10 replayed events within 30 s")
	counts := markerCounts(stream, want)
	for _, m := range want {
		if counts[m] != 1 {
			t.Fatalf("event %s delivered %d times, want once:\n%s", m, counts[m], stream.text())
		}
	}
	if got := markerOrder(stream, want); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("replay order %v, want %v", got, want)
	}
	if stream.count("live.snapshot") != 0 {
		t.Fatalf("a valid cursor must get no snapshot frame:\n%s", stream.text())
	}
	f.post(op, channel, memberID, "d1-live-after", nil)
	f.waitFor(10*time.Second, func() bool { return markerCounts(stream, []string{"d1-live-after"})["d1-live-after"] == 1 }, "the live event after replay, once")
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
	f.post(op, channel, clients[0].member, "d2-before-restart", nil)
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
	f.post(op, channel, clients[0].member, "d2-after-restart", nil)
	for i, c := range clients {
		want := []string{"d2-before-restart", "d2-after-restart"}
		f.waitFor(20*time.Second, func() bool { return len(markerCounts(ledgers[i], want)) == 2 }, c.name+" receiving the pre-restart and post-restart events")
		for m, n := range markerCounts(ledgers[i], want) {
			if n != 1 {
				t.Fatalf("%s got %s %d times, want once", c.name, m, n)
			}
		}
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
	stop := make(chan struct{})
	var flow sync.WaitGroup
	var flowErr []error
	flow.Add(1)
	go func() {
		defer flow.Done()
		for i := 1; ; i++ {
			select {
			case <-stop:
				return
			case <-time.After(40 * time.Millisecond):
				if _, err := f.postErr(op, channel, memberID, sprintf("d3-flow-%05d", i), nil); err != nil {
					flowErr = append(flowErr, err)
				}
			}
		}
	}()
	defer func() { close(stop); flow.Wait() }()
	time.Sleep(500 * time.Millisecond)
	for name, after := range map[string]int64{"missing": -1, "beyond W": 1 << 40, "below floor": belowFloor} {
		stream := f.openLedgerAt(f.socket(), conn.Handle, after, true)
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
		f.waitFor(10*time.Second, func() bool { return len(durableSeqs(stream)) >= 20 }, name+": 20 live events after the snapshot")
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
	if len(flowErr) > 0 {
		t.Fatalf("sends failed while the streams were opened: %v", flowErr[0])
	}
}

// D4: with the room gone, a real connector retries at 250 ms, doubling, capped
// at 10 s. A listener on the room's socket path records every attempt.
func TestD4ReconnectBackoff(t *testing.T) {
	f := newFixture(t)
	f.up()
	host := f.startClaude("d4d4d4d4-1111-4222-8333-944455566677")
	host.join("p3-d4")
	socket := f.socket()
	f.down()
	_ = os.Remove(socket)
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("fixture precondition: listen on the room's socket path: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close(); _ = os.Remove(socket) })
	var mu sync.Mutex
	var attempts []time.Time
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			attempts = append(attempts, time.Now())
			mu.Unlock()
			_ = c.Close()
		}
	}()
	time.Sleep(55 * time.Second)
	mu.Lock()
	stamps := append([]time.Time{}, attempts...)
	mu.Unlock()
	var gaps []time.Duration
	for i := 1; i < len(stamps); i++ {
		gaps = append(gaps, stamps[i].Sub(stamps[i-1]))
	}
	t.Logf("attempt gaps (ms): %v", gapsMS(gaps))
	if len(gaps) < 8 {
		t.Fatalf("only %d reconnect attempts in 55 s (gaps %v), want at least 9", len(stamps), gapsMS(gaps))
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

// backoffViolation checks gaps between consecutive failed attempts: none under
// 200 ms; from the first gap on each is about double the one before until
// about 10 s; then they stay about 10 s. Empty means the series is valid.
func backoffViolation(gaps []time.Duration) string {
	capped := false
	for i, g := range gaps {
		if g < 200*time.Millisecond {
			return sprintf("gap %d is %s, a tight loop", i+1, g)
		}
		if g > 11500*time.Millisecond {
			return sprintf("gap %d is %s, above the 10 s cap", i+1, g)
		}
		if capped {
			if g < 8500*time.Millisecond {
				return sprintf("gap %d is %s after reaching the cap", i+1, g)
			}
			continue
		}
		if g >= 8500*time.Millisecond {
			capped = true
			continue
		}
		if i > 0 {
			ratio := float64(g) / float64(gaps[i-1])
			if ratio < 1.6 || ratio > 2.5 {
				return sprintf("gap %d is %s after %s, not about double", i+1, g, gaps[i-1])
			}
		} else if g > 1200*time.Millisecond {
			return sprintf("first gap %s is too long for a 250 ms start", g)
		}
	}
	if !capped {
		return "the series never reached the 10 s cap"
	}
	return ""
}

var _ = http.StatusOK
