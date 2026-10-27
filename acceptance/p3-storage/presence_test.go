//go:build acceptance

package p3storage

import (
	"net/http"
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
	var want []string
	for _, text := range []string{"e2-missed-1", "e2-missed-2", "e2-missed-3"} {
		want = append(want, f.post(op, channel, memberID, text, nil).ID)
	}
	via.stop()
	back := f.connect("e2", "E2 Agent", nil)
	if back.Handle == "" {
		t.Fatalf("reconnect refused: %d %s", back.Result.Status, back.Result.Body)
	}
	stream := f.openLedger(back.Handle, cursor)
	f.waitFor(10*time.Second, func() bool { return sawAll(stream, want) == 3 }, "the 3 missed events replayed")
	noRepeat(t, stream, want, "replay after the loss")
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
	if r := f.do(http.MethodDelete, "/v1/session", human, nil); r.Status >= 300 {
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

// F1: events never wake a model. The stand-in is the real Claude connector
// driven model-free: its native-socket intake is what would start a turn. One
// urgent message is the positive control with a barrier (the intake receives
// exactly one within 10 s); a control that misses is a precondition failure.
// Then presence, status, settings and reaction events must add nothing for
// 30 s (contract A8 F1; A11).
func TestF1EventsNeverWake(t *testing.T) {
	f := newFixture(t)
	f.up()
	op := f.sender()
	host := f.startClaude("f1f1f1f1-1111-4222-8333-944455566677")
	host.join("p3-f1")
	var memberID string
	for _, m := range f.members(op) {
		if m.Kind == "agent" {
			memberID = m.ID
		}
	}
	channel := f.channelID(op)
	control, err := f.postPriority(op, channel, memberID, "f1 positive control", nil, "urgent")
	if err != nil {
		t.Fatalf("fixture precondition: %v", err)
	}
	select {
	case <-host.wakes:
	case <-time.After(10 * time.Second):
		t.Fatal("PRECONDITION NOT MET (not a product verdict): the urgent control message did not reach the connector's native intake within 10 s")
	}
	select {
	case extra := <-host.wakes:
		t.Fatalf("PRECONDITION NOT MET: the control produced a second intake message: %.200s", extra)
	case <-time.After(2 * time.Second):
	}
	// presence: another scripted agent comes and goes
	_, other := f.connectOrFatal("f1b", "F1 Other")
	f.do(http.MethodDelete, "/v1/session", other.Handle, nil)
	// status
	for _, state := range []string{"busy", "away", "available"} {
		f.do(http.MethodPut, "/v1/session/human-status", op, map[string]any{"state": state, "automatic": false})
	}
	// settings (a key every build knows)
	for _, v := range []int{300, 310} {
		var doc struct {
			Revision string `json:"revision"`
		}
		f.do(http.MethodGet, "/v1/config", op, nil).decode(t, &doc)
		if r := f.do(http.MethodPut, "/v1/config/settings", op, map[string]any{"expected_revision": doc.Revision, "values": map[string]any{"excerpt_bytes": v}}); r.Status != http.StatusOK {
			t.Fatalf("fixture precondition: settings write: %d %s", r.Status, r.Body)
		}
	}
	// reaction
	if r := f.do(http.MethodPost, "/v1/messages/"+control.ID+"/reactions", op, map[string]any{"emoji": "\U0001F44D"}); r.Status >= 300 {
		t.Fatalf("fixture precondition: react: %d %s", r.Status, r.Body)
	}
	select {
	case extra := <-host.wakes:
		t.Fatalf("an event started a turn (intake received a message) within 30 s: %.300s", extra)
	case <-time.After(30 * time.Second):
	}
}
