//go:build acceptance

package p3storage

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// E2: silent loss. The connection's network is cut right after a heartbeat;
// with connection_timeout_ms 10 000 the member shows offline 10-14 s later and
// not before, last_online_at is the loss time, and a reconnect replays what was
// missed (contract A8 E2; C-6).
func TestE2SilentLoss(t *testing.T) {
	f := newFixture(t)
	f.up()
	op := f.sender()
	f.setConnectionTimeout(op, 10000)
	memberID, conn := f.connectOrFatal("e2", "E2 Agent")
	channel := f.channelID(op)
	cursor := f.through(op)
	p := f.newProxy("e2")
	via := f.openLedgerAt(p.path, conn.Handle, cursor, false)
	// A heartbeat through the proxy, then the network goes away.
	hb := func() int {
		return f.doVia(p.path, http.MethodPost, "/v1/session:heartbeat", conn.Handle)
	}
	hbSent := time.Now()
	if s := hb(); s >= 400 {
		t.Fatalf("fixture precondition: heartbeat refused: %d", s)
	}
	if got := f.member(op, memberID).Presence; got != "online" {
		t.Fatalf("fixture precondition: presence %q before the loss, want online", got)
	}
	p.blackhole(true)
	lost := time.Now()
	var offlineAt time.Time
	for time.Since(lost) < 20*time.Second {
		if f.member(op, memberID).Presence == "offline" {
			offlineAt = time.Now()
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if offlineAt.IsZero() {
		t.Fatalf("still online %s after the loss", time.Since(lost))
	}
	// A10: never offline earlier than 10 000 ms after the last heartbeat sent.
	if d := offlineAt.Sub(hbSent); d < 10*time.Second || d > 14*time.Second {
		t.Fatalf("offline %s after the last heartbeat was sent, want 10-14 s and never before 10 s", d)
	}
	m := f.member(op, memberID)
	if m.LastOnline == nil {
		t.Fatal("offline member has no last_online_at")
	}
	seen, err := time.Parse(time.RFC3339Nano, *m.LastOnline)
	if err != nil || seen.Before(lost.Add(-4*time.Second)) || seen.After(offlineAt.Add(time.Second)) {
		t.Fatalf("last_online_at %v (%v) is not the loss time %v (within one heartbeat)", *m.LastOnline, err, lost)
	}
	for _, text := range []string{"e2-missed-1", "e2-missed-2", "e2-missed-3"} {
		f.post(op, channel, memberID, text, nil)
	}
	via.stop()
	back := f.connect("e2", "E2 Agent", nil)
	if back.Handle == "" {
		t.Fatalf("reconnect refused: %d %s", back.Result.Status, back.Result.Body)
	}
	stream := f.openLedger(back.Handle, cursor)
	want := []string{"e2-missed-1", "e2-missed-2", "e2-missed-3"}
	f.waitFor(10*time.Second, func() bool { return len(markerCounts(stream, want)) == 3 }, "the 3 missed events replayed")
	f.waitFor(10*time.Second, func() bool { return f.member(op, memberID).Presence == "online" }, "online after reconnect")
}

func (f *fixture) doVia(socket, method, path, handle string) int {
	f.t.Helper()
	transport := f.transport(socket)
	defer transport.CloseIdleConnections()
	req, _ := http.NewRequest(method, "http://teamup.local"+path, nil)
	req.Header.Set("Authorization", "TeamupSession "+handle)
	req.Header.Set("Idempotency-Key", sprintf("p3-v-%d", time.Now().UnixNano()))
	resp, err := (&http.Client{Transport: transport, Timeout: actionTimeout}).Do(req)
	if err != nil {
		f.t.Fatalf("%s %s via proxy: %v", method, path, err)
	}
	defer resp.Body.Close()
	return resp.StatusCode
}

// E4: presence and the person's status are separate. Busy stays busy while
// offline, and returning online restores busy (contract A8 E4).
func TestE4PresenceAndStatusSeparate(t *testing.T) {
	f := newFixture(t)
	f.up()
	human := f.sender()
	var who memberView
	for _, m := range f.members(human) {
		if m.Kind == "human" {
			who = m
		}
	}
	if who.ID == "" {
		t.Fatal("fixture precondition: no human member")
	}
	if r := f.do(http.MethodPut, "/v1/session/human-status", human, map[string]any{"state": "busy", "automatic": false}); r.Status >= 300 {
		t.Fatalf("fixture precondition: set busy: %d %s", r.Status, r.Body)
	}
	if got := f.member(human, who.ID); got.Presence != "online" || got.HumanStatus == nil || got.HumanStatus.State != "busy" {
		t.Fatalf("before leaving: presence %q status %+v, want online and busy", got.Presence, got.HumanStatus)
	}
	if r := f.do(http.MethodPost, "/v1/session:leave", human, nil); r.Status >= 300 {
		t.Fatalf("fixture precondition: leave: %d %s", r.Status, r.Body)
	}
	other := f.operator()
	f.waitFor(15*time.Second, func() bool { return f.member(other, who.ID).Presence == "offline" }, "the person showing offline")
	if got := f.member(other, who.ID); got.HumanStatus == nil || got.HumanStatus.State != "busy" {
		t.Fatalf("going offline changed the status: %+v, want busy", got.HumanStatus)
	}
	back := f.sender()
	f.waitFor(10*time.Second, func() bool { return f.member(back, who.ID).Presence == "online" }, "the person online again")
	if got := f.member(back, who.ID); got.HumanStatus == nil || got.HumanStatus.State != "busy" {
		t.Fatalf("coming back online lost the status: %+v, want busy", got.HumanStatus)
	}
}

// F1: events never wake a model. The stand-in is a scripted agent whose
// stream counts mailbox.wake frames, the frame that starts a turn. First one
// message must start a turn; then presence, status, settings and reaction
// events must start none for 30 s (contract A8 F1; C-9).
func TestF1EventsNeverWake(t *testing.T) {
	f := newFixture(t)
	f.up()
	op := f.sender()
	memberID, conn := f.connectOrFatal("f1", "F1 Agent")
	channel := f.channelID(op)
	stream := f.openLedger(conn.Handle, f.through(op))
	control := f.post(op, channel, memberID, "f1 positive control", nil)
	f.waitFor(10*time.Second, func() bool { return stream.count("mailbox.wake") >= 1 }, "the positive control: one message starting one turn")
	if n := stream.count("mailbox.wake"); n != 1 {
		t.Fatalf("positive control started %d turns, want exactly 1", n)
	}
	// The stand-in handles the mail so no wake retry is owed.
	if r := f.do(http.MethodPost, "/v1/members/"+memberID+"/inbox:acknowledge", conn.Handle, map[string]any{"ids": []string{control.ID}}); r.Status >= 300 {
		t.Fatalf("fixture precondition: acknowledge the control: %d %s", r.Status, r.Body)
	}
	base := stream.count("mailbox.wake")

	// presence: another scripted agent comes and goes
	_, other := f.connectOrFatal("f1b", "F1 Other")
	f.do(http.MethodPost, "/v1/session:leave", other.Handle, nil)
	// status
	for _, state := range []string{"busy", "away", "available"} {
		f.do(http.MethodPut, "/v1/session/human-status", op, map[string]any{"state": state, "automatic": false})
	}
	// settings
	f.setConnectionTimeout(op, 20000)
	f.setConnectionTimeout(op, 30000)
	// reaction
	if r := f.do(http.MethodPost, "/v1/messages/"+control.ID+"/reactions", op, map[string]any{"emoji": "👍"}); r.Status >= 300 {
		t.Fatalf("fixture precondition: react: %d %s", r.Status, r.Body)
	}
	time.Sleep(30 * time.Second)
	if n := stream.count("mailbox.wake"); n != base {
		t.Fatalf("events started %d new turn(s) within 30 s, want none:\n%s", n-base, stream.text())
	}
	if !strings.Contains(stream.text(), "durable.event") {
		t.Fatalf("the stand-in received no events at all, so the check proved nothing:\n%s", stream.text())
	}
}
