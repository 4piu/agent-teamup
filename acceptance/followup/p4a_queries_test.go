//go:build acceptance

package followup

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

type p4Visibility struct {
	f                                          *fixture
	human, operator, humanID, base, x, y, left string
	m, n                                       p4Actor
}

func (f *fixture) p4Channel(h, name string) string {
	r := f.p4JSON("POST", "/v1/channels", h, map[string]any{"name": name})
	p4SetupCheck(f.t, r, 201, "")
	var d struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(r.body, &d)
	if d.ID == "" {
		f.t.Fatalf("P4A_SETUP_FAILURE: fixture channel: %s", r.body)
	}
	return d.ID
}
func (f *fixture) p4Cohort(op, ch string, ids ...string) {
	r := f.p4Request("GET", "/v1/channels/"+ch, op, nil, "")
	p4SetupCheck(f.t, r, 200, "")
	var d struct {
		Revision int `json:"revision"`
	}
	if err := json.Unmarshal(r.body, &d); err != nil || d.Revision < 1 {
		f.t.Fatalf("P4A_SETUP_FAILURE: invalid channel revision: %s", r.body)
	}
	p4SetupCheck(f.t, f.p4JSON("PUT", "/v1/channels/"+ch+"/cohort", op, map[string]any{"expected_revision": d.Revision, "member_ids": ids}), 200, "")
}
func p4VisibleRoom(t *testing.T) *p4Visibility {
	t.Helper()
	f, h := p4Room(t)
	v := &p4Visibility{f: f, human: h, operator: f.operator(), humanID: f.humanID(h), base: f.channelID(h)}
	v.m = f.p4Actor("M")
	v.n = f.p4Actor("N")
	v.x = f.p4Channel(h, "hidden-X")
	v.y = f.p4Channel(h, "visible-Y")
	v.left = f.p4Channel(h, "left-L")
	f.p4Cohort(v.operator, v.x, v.n.id)
	f.p4Cohort(v.operator, v.y, v.m.id, v.n.id)
	f.p4Cohort(v.operator, v.left, v.m.id, v.n.id)
	return v
}
func (v *p4Visibility) emit(prefix string) (visible, hidden []string) {
	f := v.f
	hidden = append(hidden, f.p4Send(v.human, v.x, []string{v.n.id}, prefix+" X", "normal"))
	hidden = append(hidden, f.p4Send(v.human, v.base, []string{v.n.id}, prefix+" private N", "normal"))
	visible = append(visible, f.p4Send(v.human, v.y, []string{v.m.id, v.n.id}, prefix+" Y", "normal"))
	visible = append(visible, f.p4Send(v.human, v.base, []string{v.m.id}, prefix+" private M", "urgent"))
	return
}

// Durable SSE names describe the envelope; the JSON names the room event.
func p4Event(fr frame, event string) (string, bool) {
	if fr.Event != "durable.event" {
		return "", false
	}
	var d struct {
		Type       string `json:"event_type"`
		ResourceID string `json:"resource_id"`
	}
	if json.Unmarshal([]byte(fr.Data), &d) != nil || d.Type != event {
		return "", false
	}
	return d.ResourceID, true
}
func p4Contains(l *ledger, event, id string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, fr := range l.frames {
		if resource, ok := p4Event(fr, event); ok && resource == id {
			return true
		}
	}
	return false
}
func p4Count(l *ledger, event string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, fr := range l.frames {
		if _, ok := p4Event(fr, event); ok {
			n++
		}
	}
	return n
}
func (f *fixture) p4PositiveControl(l *ledger, ids []string) {
	f.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		ready := true
		for _, id := range ids {
			ready = ready && p4Contains(l, "message.accepted", id)
		}
		if ready {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	f.t.Fatalf("P4A_SETUP_FAILURE: positive control did not establish stream events: %s", l.text())
}
func (f *fixture) p4StreamAssert(l *ledger, visible, hidden []string) {
	f.t.Helper()
	f.waitFor(5*time.Second, func() bool {
		for _, id := range visible {
			if !p4Contains(l, "message.accepted", id) {
				return false
			}
		}
		return true
	}, "P4A_PRODUCT_FAILURE: visible stream messages")
	for _, id := range hidden {
		if p4Contains(l, "message.accepted", id) {
			f.t.Fatalf("P4A_PRODUCT_FAILURE: invisible message %s leaked: %s", id, l.text())
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	var prior int64
	for _, fr := range l.frames {
		if fr.ID == "" {
			continue
		}
		n, err := strconv.ParseInt(fr.ID, 10, 64)
		if err != nil {
			f.t.Fatalf("P4A_PRODUCT_FAILURE: invalid durable sequence %q", fr.ID)
		}
		if n <= prior {
			f.t.Fatalf("P4A_PRODUCT_FAILURE: nonascending stream: %d <= %d", n, prior)
		}
		prior = n
	}
}
func (v *p4Visibility) seen(a p4Actor, ids ...string) {
	p4SetupCheck(v.f.t, v.f.p4JSON("POST", "/v1/members/"+a.id+"/inbox:seen", a.handle, map[string]any{"ids": ids}), 200, "")
}
func TestP4aC28FilteredReplayAndLive(t *testing.T) {
	v := p4VisibleRoom(t)
	f := v.f
	cursor := f.through(v.human)
	// P4 A34: channel membership, not addressing, determines SSE visibility.
	// Keep emit's addressed-query fixture unchanged for C-28b summaries.
	emitStream := func(phase string) (visible, hidden []string) {
		visible, hidden = v.emit(phase)
		visible = append(visible, hidden[1]) // N-only mail in M's global channel.
		hidden = hidden[:1]                  // X excludes M from its cohort.
		return
	}
	visible, hidden := emitStream("replay")
	// N receives both X and the unaddressed-to-M global message.
	control := f.openLedger(v.n.handle, cursor)
	f.p4PositiveControl(control, append([]string{visible[0]}, hidden...))
	replay := f.openLedger(v.m.handle, cursor)
	f.p4StreamAssert(replay, visible, hidden)
	live := f.openLedger(v.m.handle, f.through(v.human))
	lv, lh := emitStream("live")
	f.p4StreamAssert(live, lv, lh)
	v.seen(v.n, hidden...)
	v.seen(v.n, visible[0])
	v.seen(v.m, visible[:2]...)
	v.seen(v.n, visible[2], lv[2])
	f.waitFor(5*time.Second, func() bool { return p4Contains(live, "message.read_state.updated", visible[0]) }, "visible Seen")
	f.waitFor(5*time.Second, func() bool {
		return p4Contains(live, "message.read_state.updated", visible[2]) && p4Contains(live, "message.read_state.updated", lv[2])
	}, "P4A_PRODUCT_FAILURE: A34 unaddressed channel Seen")
	for _, id := range hidden {
		if p4Contains(live, "message.read_state.updated", id) {
			t.Fatalf("P4A_PRODUCT_FAILURE: invisible Seen leaked: %s", live.text())
		}
	}
	roster := f.p4Actor("roster-new")
	f.waitFor(5*time.Second, func() bool { return strings.Contains(live.text(), roster.id) }, "global roster")
	// Excluded instruction events precede a visible-message barrier.
	f.p4Instruction(v.operator, "/v1/channels/"+v.x+"/instructions", "hidden X before join")
	bID := f.p4Send(v.human, v.base, []string{v.m.id}, "instruction barrier", "normal")
	f.p4StreamAssert(live, []string{bID}, nil)
	if p4Contains(live, "channel.instructions.updated", v.x) {
		t.Fatalf("P4A_PRODUCT_FAILURE: hidden X instruction leaked: %s", live.text())
	}
	f.p4Cohort(v.operator, v.x, v.n.id, v.m.id)
	newID := f.p4Send(v.human, v.x, []string{v.m.id, v.n.id}, "joined X", "low")
	f.p4StreamAssert(live, []string{newID}, hidden)
	joinedReplay := f.openLedger(v.m.handle, cursor)
	// P4 A35: current membership also reveals pre-join channel history.
	joinedVisible := append(append(append([]string{}, visible...), lv...), newID)
	joinedVisible = append(joinedVisible, hidden...)
	joinedVisible = append(joinedVisible, lh...)
	f.p4StreamAssert(joinedReplay, joinedVisible, nil)
	f.waitFor(5*time.Second, func() bool {
		return p4Contains(joinedReplay, "message.read_state.updated", hidden[0])
	}, "P4A_PRODUCT_FAILURE: A35 pre-join Seen visible after joining")
	// Instructions and member-targeted config have their own event checks below.
	for _, ch := range []string{v.x, v.y} {
		f.p4Instruction(v.operator, "/v1/channels/"+ch+"/instructions", "visible instructions")
	}
	f.p4Instruction(v.operator, "/v1/room/instructions", "room instructions")
	f.waitFor(5*time.Second, func() bool {
		return p4Contains(live, "channel.instructions.updated", v.y) && p4Count(live, "room.instructions.updated") > 0
	}, "visible instruction events")
	f.p4Config(v.m.id, 2000)
	f.waitFor(5*time.Second, func() bool { return p4Count(live, "config.changed") > 0 }, "addressed config.changed")
	roomBefore := p4Count(live, "config.changed")
	f.must("config", "set", "low_delay_ms", "1234")
	f.waitFor(5*time.Second, func() bool { return p4Count(live, "config.changed") > roomBefore }, "room-wide config.changed")
	before := p4Count(live, "config.changed")
	f.p4Config(v.n.id, 3000)
	// A later visible message is a stream barrier after the other-target event.
	barrier := f.p4Send(v.human, v.base, []string{v.m.id}, "config barrier", "normal")
	f.p4StreamAssert(live, []string{barrier}, nil)
	if p4Count(live, "config.changed") != before {
		t.Fatalf("P4A_PRODUCT_FAILURE: other member config leaked: %s", live.text())
	}
	// A35: leaving hides X's history again on a fresh replay of the old cursor.
	f.p4Cohort(v.operator, v.x, v.n.id)
	leftBarrier := f.p4Send(v.human, v.base, []string{v.m.id}, "left X replay barrier", "normal")
	leftReplay := f.openLedger(v.m.handle, cursor)
	f.p4PositiveControl(leftReplay, []string{leftBarrier})
	leftHidden := append(append(append([]string{}, hidden...), lh...), newID)
	leftVisible := append(append(append([]string{}, visible...), lv...), leftBarrier)
	f.p4StreamAssert(leftReplay, leftVisible, leftHidden)
	for _, id := range leftHidden {
		if p4Contains(leftReplay, "message.read_state.updated", id) {
			t.Fatalf("P4A_PRODUCT_FAILURE: A35 Seen visible after leaving X: %s", leftReplay.text())
		}
	}
}
func (f *fixture) p4InstructionRevision(op, path string) int {
	f.t.Helper()
	r := f.p4Request("GET", path, op, nil, "")
	var d struct {
		Revision int `json:"revision"`
	}
	if r.status == 404 && strings.HasPrefix(path, "/v1/channels/") {
		// Absent channel instruction is normal. Verify the refusal, then initialize
		// through the same revision-zero PUT as TestInstructionEmptyTextHTTPUpdate.
		p4SetupCheck(f.t, r, 404, "not_found")
	} else {
		p4SetupCheck(f.t, r, 200, "")
		if err := json.Unmarshal(r.body, &d); err != nil {
			f.t.Fatalf("P4A_SETUP_FAILURE: instruction decode: %v", err)
		}
	}
	return d.Revision
}
func (f *fixture) p4Instruction(op, path, text string) {
	f.t.Helper()
	revision := f.p4InstructionRevision(op, path)
	p4SetupCheck(f.t, f.p4JSON("PUT", path, op, map[string]any{"expected_revision": revision, "text": text}), 200, "")
}
func (f *fixture) p4Config(member string, delay int) {
	dir := filepath.Join(f.teamup(), "config", "members")
	if err := os.MkdirAll(dir, 0700); err != nil {
		f.t.Fatal(err)
	}
	b := []byte(fmt.Sprintf(`{"format_version":2,"normal_delay_ms":%d}`, delay))
	if err := os.WriteFile(filepath.Join(dir, member+".json"), b, 0600); err != nil {
		f.t.Fatal(err)
	}
	// Reload requires an empty body, not a JSON object.
	r := f.p4JSON("POST", "/v1/config:reload", f.operator(), nil)
	p4SetupCheck(f.t, r, 200, "")
	var result struct {
		Outcome string `json:"outcome"`
	}
	if json.Unmarshal(r.body, &result) != nil || result.Outcome != "applied" {
		f.t.Fatalf("P4A_SETUP_FAILURE: override reload was not applied: %s", r.body)
	}
}

type p4Document struct {
	ID        string          `json:"id"`
	Sequence  int64           `json:"accepted_sequence"`
	SentAt    string          `json:"created_at"`
	ReadState json.RawMessage `json:"read_state"`
}
type p4Page struct {
	Messages []p4Document `json:"messages"`
	HasMore  bool         `json:"has_more"`
}
type p4Priority struct {
	Count  int     `json:"count"`
	Oldest *string `json:"oldest_sent_at"`
}
type p4Summary struct {
	Through      int64      `json:"through_sequence"`
	Count        int        `json:"count"`
	Urgent       p4Priority `json:"urgent"`
	Normal       p4Priority `json:"normal"`
	Low          p4Priority `json:"low"`
	Instructions struct {
		Through int64 `json:"through_sequence"`
		Changed []struct {
			Source   string `json:"source"`
			Channel  string `json:"channel_id"`
			Name     string `json:"name"`
			Revision int    `json:"revision"`
		} `json:"changed"`
	} `json:"instructions"`
}

func (f *fixture) p4Summary(a p4Actor, after int64) (p4Summary, []byte) {
	r := f.p4Request("GET", a.messages()+fmt.Sprintf(":summary?after_sequence=0&instructions_after=%d", after), a.handle, nil, "")
	p4Check(f.t, r, 200, "")
	var d p4Summary
	if err := json.Unmarshal(r.body, &d); err != nil {
		f.t.Fatal(err)
	}
	for _, p := range []string{"urgent", "normal", "low"} {
		var shape map[string]json.RawMessage
		_ = json.Unmarshal(r.body, &shape)
		if len(shape[p]) == 0 {
			f.t.Fatalf("missing priority %s: %s", p, r.body)
		}
	}
	return d, r.body
}
func (f *fixture) p4Page(a p4Actor, after int64, order string, limit int) p4Page {
	r := f.p4Request("GET", a.messages()+fmt.Sprintf("?after_sequence=%d&limit=%d", after, limit)+func() string {
		if order != "" {
			return "&order=" + order
		}
		return ""
	}(), a.handle, nil, "")
	p4Check(f.t, r, 200, "")
	var d p4Page
	if err := json.Unmarshal(r.body, &d); err != nil {
		f.t.Fatal(err)
	}
	return d
}
func p4IDs(p p4Page) []string {
	ids := []string{}
	for _, m := range p.Messages {
		ids = append(ids, m.ID)
	}
	return ids
}
func TestP4aC28bSummaryVisibility(t *testing.T) {
	v := p4VisibleRoom(t)
	f := v.f
	visible, _ := v.emit("summary")
	left := f.p4Send(v.human, v.left, []string{v.m.id}, "left channel", "low")
	_ = left
	f.p4Cohort(v.operator, v.left, v.n.id)
	f.p4Send(v.m.handle, v.base, []string{v.m.id}, "own message", "urgent")
	s, _ := f.p4Summary(v.m, 0)
	if s.Count != 2 || s.Normal.Count != 1 || s.Urgent.Count != 1 || s.Low.Count != 0 || s.Low.Oldest != nil {
		t.Fatalf("visibility/empty priorities: %+v", s)
	}
	page := f.p4Page(v.m, 0, "newest", 100)
	if !reflect.DeepEqual(p4IDs(page), []string{visible[1], visible[0]}) {
		t.Fatalf("visibility/order: %+v", page)
	}
	if s.Through != page.Messages[0].Sequence || s.Normal.Oldest == nil || *s.Normal.Oldest != page.Messages[1].SentAt || s.Urgent.Oldest == nil || *s.Urgent.Oldest != page.Messages[0].SentAt {
		t.Fatalf("summary count/min/max differs from messages: %+v %+v", s, page)
	}
	v.seen(v.n, visible[0])
	v.seen(v.m, visible...)
	after, _ := f.p4Summary(v.m, 0)
	if !reflect.DeepEqual(s, after) {
		t.Fatalf("receipts changed summary: before=%+v after=%+v", s, after)
	}
	read := f.p4Page(v.m, 0, "newest", 100)
	if !reflect.DeepEqual(p4IDs(page), p4IDs(read)) || page.HasMore != read.HasMore {
		t.Fatal("receipts changed selection")
	}
	if bytesEqualJSON(page.Messages[0].ReadState, read.Messages[0].ReadState) {
		t.Fatal("positive read_state enrichment did not change after Seen")
	}
	for _, a := range []p4Actor{v.n} {
		p4Check(t, f.p4Request("GET", a.messages()+":summary?after_sequence=0", v.m.handle, nil, ""), 404, "not_found")
	}
	old := v.m
	v.m = f.p4Reconnect(v.m)
	p4Check(t, f.p4Request("GET", old.messages()+":summary?after_sequence=0", old.handle, nil, ""), 401, "replaced")
}
func bytesEqualJSON(a, b json.RawMessage) bool {
	var x, y any
	_ = json.Unmarshal(a, &x)
	_ = json.Unmarshal(b, &y)
	return reflect.DeepEqual(x, y)
}
func TestP4aC28bInstructionSummary(t *testing.T) {
	v := p4VisibleRoom(t)
	f := v.f
	roomStart := f.p4InstructionRevision(v.operator, "/v1/room/instructions")
	yStart := f.p4InstructionRevision(v.operator, "/v1/channels/"+v.y+"/instructions")
	start := f.through(v.human)
	f.p4Instruction(v.operator, "/v1/room/instructions", "room first")
	f.p4Instruction(v.operator, "/v1/channels/"+v.y+"/instructions", "Y first")
	f.p4Instruction(v.operator, "/v1/channels/"+v.x+"/instructions", "X hidden")
	f.p4Instruction(v.operator, "/v1/channels/"+v.left+"/instructions", "L old")
	f.p4Cohort(v.operator, v.left, v.n.id)
	f.p4Instruction(v.operator, "/v1/room/instructions", "room newest")
	s, _ := f.p4Summary(v.m, start)
	c := s.Instructions.Changed
	if len(c) != 2 || c[0].Source != "channel" || c[0].Channel != v.y || c[0].Name != "visible-Y" || c[0].Revision != yStart+1 || c[1].Source != "room" || c[1].Revision != roomStart+2 {
		t.Fatalf("expected current-Y then latest room only: %+v", s.Instructions)
	}
	s, _ = f.p4Summary(v.m, f.through(v.human))
	if s.Instructions.Changed == nil || len(s.Instructions.Changed) != 0 {
		t.Fatalf("newest cursor requires changed:[]: %+v", s.Instructions)
	}
}
func TestP4aRoomOrderAndReceipts(t *testing.T) {
	f, h := p4Room(t)
	a := f.p4Actor("order")
	ch := f.channelID(h)
	ids := []string{}
	for i := 0; i < 3; i++ {
		ids = append(ids, f.p4Send(h, ch, []string{a.id}, fmt.Sprintf("order %d", i), "normal"))
	}
	p := f.p4Page(a, 0, "newest", 2)
	if !p.HasMore || !reflect.DeepEqual(p4IDs(p), []string{ids[2], ids[1]}) {
		t.Fatalf("newest+limit+has_more: %+v", p)
	}
	after := f.p4Page(a, p.Messages[1].Sequence, "", 100)
	if after.HasMore || !reflect.DeepEqual(p4IDs(after), []string{ids[2]}) {
		t.Fatalf("after_sequence must be exclusive: %+v", after)
	}
	asc := f.p4Page(a, 0, "", 100)
	if asc.HasMore || !reflect.DeepEqual(p4IDs(asc), ids) {
		t.Fatalf("ascending order/has_more: %+v", asc)
	}
	s, _ := f.p4Summary(a, 0)
	p4Check(t, f.p4JSON("POST", "/v1/members/"+a.id+"/inbox:seen", a.handle, map[string]any{"ids": ids}), 200, "")
	again := f.p4Page(a, 0, "newest", 2)
	s2, _ := f.p4Summary(a, 0)
	if !reflect.DeepEqual(p4IDs(p), p4IDs(again)) || p.HasMore != again.HasMore || !reflect.DeepEqual(s, s2) {
		t.Fatal("Seen changed order/selection/has_more/summary")
	}
}
func TestP4aC28bFixedSizeAndC33Budget(t *testing.T) {
	// The API-populated dataset is a prerequisite, separate from the final
	// measured summary query. Leave cleanup time before either driver cap.
	const populationBudget = 240 * time.Second
	if deadline, ok := t.Deadline(); ok && time.Until(deadline) < populationBudget+30*time.Second {
		t.Fatal("P4A_SETUP_FAILURE: C33 requires -test.timeout=300s (driver outer cap 315s) for API population and cleanup")
	}
	f, h := p4Room(t)
	a := f.p4Actor("volume")
	ch := f.channelID(h)
	// Both sessions are prerequisites. Keep renewal synchronous with setup,
	// outside every summary measurement, without a background test goroutine.
	const renewEvery = 20 * time.Second
	var nextRenew time.Time
	renewActors := func(force bool) {
		if !force && time.Now().Before(nextRenew) {
			return
		}
		for _, actor := range []struct{ name, handle string }{{"human sender", h}, {"agent reader", a.handle}} {
			r := f.p4JSON("POST", "/v1/session:heartbeat", actor.handle, nil)
			p4SetupCheck(t, r, 200, "")
			expires, err := time.Parse(time.RFC3339Nano, r.header.Get("Teamup-Session-Expires-At"))
			if err != nil || !expires.After(time.Now().Add(renewEvery)) {
				t.Fatalf("P4A_SETUP_FAILURE: C33 %s heartbeat has no valid lease beyond next renewal", actor.name)
			}
			t.Logf("C33 renewed %s until %s", actor.name, expires.Format(time.RFC3339Nano))
		}
		nextRenew = time.Now().Add(renewEvery)
	}
	var small []byte
	populationStart := time.Now()
	renewActors(true)
	for i := 1; i <= 10000; i++ {
		if time.Since(populationStart) >= populationBudget {
			t.Fatalf("P4A_SETUP_FAILURE: C33 API population exceeded %s after %d of 10000 rows; summary budget not measured", populationBudget, i-1)
		}
		renewActors(false)
		f.p4Send(h, ch, []string{a.id}, fmt.Sprintf("volume-%d", i), "normal")
		if i == 3 {
			renewActors(true)
			_, small = f.p4Summary(a, 0)
		}
		if i == 3000 {
			renewActors(true)
			_, large := f.p4Summary(a, 0)
			if len(regexp.MustCompile(`:[0-9]+`).ReplaceAll(large, []byte(":0"))) != len(regexp.MustCompile(`:[0-9]+`).ReplaceAll(small, []byte(":0"))) {
				t.Fatalf("summary grows with history: 3=%d 3000=%d", len(small), len(large))
			}
		}
	}
	t.Logf("C33 API population rows=10000 elapsed=%s", time.Since(populationStart))
	renewActors(true)
	start := time.Now()
	s, _ := f.p4Summary(a, 0)
	elapsed := time.Since(start)
	t.Logf("C33 room summary rows=10000 elapsed=%s", elapsed)
	if s.Count != 10000 || elapsed >= 200*time.Millisecond {
		t.Fatalf("C33 count/budget: count=%d elapsed=%s", s.Count, elapsed)
	}
}
