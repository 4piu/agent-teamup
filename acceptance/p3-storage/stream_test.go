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

// D2: the room restarts with three clients connected. Each reconnects by
// itself logic (a scripted client) and resumes from its cursor (contract A8 D2).
func TestD2RoomRestart(t *testing.T) {
	f := newFixture(t)
	f.up()
	op := f.sender()
	channel := f.channelID(op)
	type client struct {
		subject, name string
		member        string
		handle        string
		cursor        int64
	}
	clients := []*client{{subject: "d2a", name: "D2 A"}, {subject: "d2b", name: "D2 B"}, {subject: "d2c", name: "D2 C"}}
	for _, c := range clients {
		var conn connection
		c.member, conn = f.connectOrFatal(c.subject, c.name)
		c.handle = conn.Handle
		c.cursor = f.through(op)
		f.openLedger(conn.Handle, c.cursor)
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
}

// D3: cursor edge cases. A missing cursor and a cursor beyond W each get one
// cursor_reset frame carrying cursor W and the live snapshot, then live events,
// never HTTP 400 or 410. A cursor below the floor cannot be made yet (blocker
// F1 in the handoff); it is not coded.
func TestD3CursorEdges(t *testing.T) {
	f := newFixture(t)
	f.up()
	op := f.sender()
	memberID, conn := f.connectOrFatal("d3", "D3 Agent")
	channel := f.channelID(op)
	f.post(op, channel, memberID, "d3-warmup", nil)
	for name, after := range map[string]int64{"missing": -1, "beyond W": 1 << 40} {
		low := f.through(op)
		stream := f.openLedgerAt(f.socket(), conn.Handle, after, true)
		f.waitFor(5*time.Second, func() bool { return stream.frameCount() > 0 }, name+": first frame")
		stream.mu.Lock()
		first := stream.frames[0]
		stream.mu.Unlock()
		var doc struct {
			Reset  bool  `json:"cursor_reset"`
			Cursor int64 `json:"cursor"`
		}
		if json.Unmarshal([]byte(first.Data), &doc) != nil || !doc.Reset {
			t.Fatalf("%s: first frame is not a cursor_reset snapshot: event=%s data=%.300s", name, first.Event, first.Data)
		}
		high := f.through(op)
		if doc.Cursor < low || doc.Cursor > high {
			t.Fatalf("%s: cursor %d outside the room's sequence [%d, %d] at that time", name, doc.Cursor, low, high)
		}
		marker := "d3-live-" + strings.ReplaceAll(name, " ", "-")
		f.post(op, channel, memberID, marker, nil)
		f.waitFor(10*time.Second, func() bool { return markerCounts(stream, []string{marker})[marker] == 1 }, name+": the live event after the snapshot, once")
		resets := 0
		stream.mu.Lock()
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
			t.Fatalf("%s: %d cursor_reset frames, want exactly one:\n%s", name, resets, stream.text())
		}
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
