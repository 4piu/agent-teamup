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

type liveVisibility struct {
	f                                          *fixture
	human, operator, humanID, base, x, y, left string
	m, n                                       liveActor
}

func (f *fixture) liveChannel(h, name string) string {
	r := f.liveJSON("POST", "/v1/channels", h, map[string]any{"name": name})
	liveSetupCheck(f.t, r, 201, "")
	var d struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(r.body, &d)
	if d.ID == "" {
		f.t.Fatalf("SETUP_FAILURE: fixture channel: %s", r.body)
	}
	return d.ID
}
func (f *fixture) liveCohort(op, ch string, ids ...string) {
	r := f.liveRequest("GET", "/v1/channels/"+ch, op, nil, "")
	liveSetupCheck(f.t, r, 200, "")
	var d struct {
		Revision int `json:"revision"`
	}
	if err := json.Unmarshal(r.body, &d); err != nil || d.Revision < 1 {
		f.t.Fatalf("SETUP_FAILURE: invalid channel revision: %s", r.body)
	}
	liveSetupCheck(f.t, f.liveJSON("PUT", "/v1/channels/"+ch+"/cohort", op, map[string]any{"expected_revision": d.Revision, "member_ids": ids}), 200, "")
}
func liveVisibleRoom(t *testing.T) *liveVisibility {
	t.Helper()
	f, h := liveRoom(t)
	v := &liveVisibility{f: f, human: h, operator: f.operator(), humanID: f.humanID(h), base: f.channelID(h)}
	v.m = f.liveActor("M")
	v.n = f.liveActor("N")
	v.x = f.liveChannel(h, "hidden-X")
	v.y = f.liveChannel(h, "visible-Y")
	v.left = f.liveChannel(h, "left-L")
	f.liveCohort(v.operator, v.x, v.n.id)
	f.liveCohort(v.operator, v.y, v.m.id, v.n.id)
	f.liveCohort(v.operator, v.left, v.m.id, v.n.id)
	return v
}
func (v *liveVisibility) emit(prefix string) (visible, hidden []string) {
	f := v.f
	hidden = append(hidden, f.liveSend(v.human, v.x, []string{v.n.id}, prefix+" X", "normal"))
	hidden = append(hidden, f.liveSend(v.human, v.base, []string{v.n.id}, prefix+" private N", "normal"))
	visible = append(visible, f.liveSend(v.human, v.y, []string{v.m.id, v.n.id}, prefix+" Y", "normal"))
	visible = append(visible, f.liveSend(v.human, v.base, []string{v.m.id}, prefix+" private M", "urgent"))
	return
}

// Durable SSE names describe the envelope; the JSON names the room event.
func liveEvent(fr frame, event string) (string, bool) {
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
func liveContains(l *ledger, event, id string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, fr := range l.frames {
		if resource, ok := liveEvent(fr, event); ok && resource == id {
			return true
		}
	}
	return false
}
func liveCount(l *ledger, event string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, fr := range l.frames {
		if _, ok := liveEvent(fr, event); ok {
			n++
		}
	}
	return n
}
func (f *fixture) livePositiveControl(l *ledger, ids []string) {
	f.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		ready := true
		for _, id := range ids {
			ready = ready && liveContains(l, "message.accepted", id)
		}
		if ready {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	f.t.Fatalf("SETUP_FAILURE: positive control did not establish stream events: %s", l.text())
}
func (f *fixture) liveStreamAssert(l *ledger, visible, hidden []string) {
	f.t.Helper()
	f.waitFor(5*time.Second, func() bool {
		for _, id := range visible {
			if !liveContains(l, "message.accepted", id) {
				return false
			}
		}
		return true
	}, "PRODUCT_FAILURE: visible stream messages")
	for _, id := range hidden {
		if liveContains(l, "message.accepted", id) {
			f.t.Fatalf("PRODUCT_FAILURE: invisible message %s leaked: %s", id, l.text())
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
			f.t.Fatalf("PRODUCT_FAILURE: invalid durable sequence %q", fr.ID)
		}
		if n <= prior {
			f.t.Fatalf("PRODUCT_FAILURE: nonascending stream: %d <= %d", n, prior)
		}
		prior = n
	}
}
func (v *liveVisibility) seen(a liveActor, ids ...string) {
	liveSetupCheck(v.f.t, v.f.liveJSON("POST", "/v1/members/"+a.id+"/inbox:seen", a.handle, map[string]any{"ids": ids}), 200, "")
}
func TestFilteredReplayAndLive(t *testing.T) {
	v := liveVisibleRoom(t)
	f := v.f
	cursor := f.through(v.human)
	// Channel membership, not addressing, determines SSE visibility.
	// Keep emit's addressed-query fixture unchanged for summaries.
	emitStream := func(phase string) (visible, hidden []string) {
		visible, hidden = v.emit(phase)
		visible = append(visible, hidden[1]) // N-only mail in M's global channel.
		hidden = hidden[:1]                  // X excludes M from its cohort.
		return
	}
	visible, hidden := emitStream("replay")
	// N receives both X and the unaddressed-to-M global message.
	control := f.openLedger(v.n.handle, cursor)
	f.livePositiveControl(control, append([]string{visible[0]}, hidden...))
	replay := f.openLedger(v.m.handle, cursor)
	f.liveStreamAssert(replay, visible, hidden)
	live := f.openLedger(v.m.handle, f.through(v.human))
	lv, lh := emitStream("live")
	f.liveStreamAssert(live, lv, lh)
	v.seen(v.n, hidden...)
	v.seen(v.n, visible[0])
	v.seen(v.m, visible[:2]...)
	v.seen(v.n, visible[2], lv[2])
	f.waitFor(5*time.Second, func() bool { return liveContains(live, "message.read_state.updated", visible[0]) }, "visible Seen")
	f.waitFor(5*time.Second, func() bool {
		return liveContains(live, "message.read_state.updated", visible[2]) && liveContains(live, "message.read_state.updated", lv[2])
	}, "PRODUCT_FAILURE: unaddressed channel Seen")
	for _, id := range hidden {
		if liveContains(live, "message.read_state.updated", id) {
			t.Fatalf("PRODUCT_FAILURE: invisible Seen leaked: %s", live.text())
		}
	}
	roster := f.liveActor("roster-new")
	f.waitFor(5*time.Second, func() bool { return strings.Contains(live.text(), roster.id) }, "global roster")
	// Excluded instruction events precede a visible-message barrier.
	f.liveInstruction(v.operator, "/v1/channels/"+v.x+"/instructions", "hidden X before join")
	bID := f.liveSend(v.human, v.base, []string{v.m.id}, "instruction barrier", "normal")
	f.liveStreamAssert(live, []string{bID}, nil)
	if liveContains(live, "channel.instructions.updated", v.x) {
		t.Fatalf("PRODUCT_FAILURE: hidden X instruction leaked: %s", live.text())
	}
	f.liveCohort(v.operator, v.x, v.n.id, v.m.id)
	newID := f.liveSend(v.human, v.x, []string{v.m.id, v.n.id}, "joined X", "low")
	f.liveStreamAssert(live, []string{newID}, hidden)
	joinedReplay := f.openLedger(v.m.handle, cursor)
	// Current membership also reveals pre-join channel history.
	joinedVisible := append(append(append([]string{}, visible...), lv...), newID)
	joinedVisible = append(joinedVisible, hidden...)
	joinedVisible = append(joinedVisible, lh...)
	f.liveStreamAssert(joinedReplay, joinedVisible, nil)
	f.waitFor(5*time.Second, func() bool {
		return liveContains(joinedReplay, "message.read_state.updated", hidden[0])
	}, "PRODUCT_FAILURE: pre-join Seen visible after joining")
	// Instructions and member-targeted config have their own event checks below.
	for _, ch := range []string{v.x, v.y} {
		f.liveInstruction(v.operator, "/v1/channels/"+ch+"/instructions", "visible instructions")
	}
	f.liveInstruction(v.operator, "/v1/room/instructions", "room instructions")
	f.waitFor(5*time.Second, func() bool {
		return liveContains(live, "channel.instructions.updated", v.y) && liveCount(live, "room.instructions.updated") > 0
	}, "visible instruction events")
	f.liveConfig(v.m.id, 2000)
	f.waitFor(5*time.Second, func() bool { return liveCount(live, "config.changed") > 0 }, "addressed config.changed")
	roomBefore := liveCount(live, "config.changed")
	f.must("config", "set", "low_delay_ms", "1234")
	f.waitFor(5*time.Second, func() bool { return liveCount(live, "config.changed") > roomBefore }, "room-wide config.changed")
	before := liveCount(live, "config.changed")
	f.liveConfig(v.n.id, 3000)
	// A later visible message is a stream barrier after the other-target event.
	barrier := f.liveSend(v.human, v.base, []string{v.m.id}, "config barrier", "normal")
	f.liveStreamAssert(live, []string{barrier}, nil)
	if liveCount(live, "config.changed") != before {
		t.Fatalf("PRODUCT_FAILURE: other member config leaked: %s", live.text())
	}
	// Leaving hides X's history again on a fresh replay of the old cursor.
	f.liveCohort(v.operator, v.x, v.n.id)
	leftBarrier := f.liveSend(v.human, v.base, []string{v.m.id}, "left X replay barrier", "normal")
	leftReplay := f.openLedger(v.m.handle, cursor)
	f.livePositiveControl(leftReplay, []string{leftBarrier})
	leftHidden := append(append(append([]string{}, hidden...), lh...), newID)
	leftVisible := append(append(append([]string{}, visible...), lv...), leftBarrier)
	f.liveStreamAssert(leftReplay, leftVisible, leftHidden)
	for _, id := range leftHidden {
		if liveContains(leftReplay, "message.read_state.updated", id) {
			t.Fatalf("PRODUCT_FAILURE: Seen visible after leaving X: %s", leftReplay.text())
		}
	}
}
func (f *fixture) liveInstructionRevision(op, path string) int {
	f.t.Helper()
	r := f.liveRequest("GET", path, op, nil, "")
	var d struct {
		Revision int `json:"revision"`
	}
	if r.status == 404 && strings.HasPrefix(path, "/v1/channels/") {
		// Absent channel instruction is normal. Verify the refusal, then initialize
		// through the same revision-zero PUT as TestInstructionEmptyTextHTTPUpdate.
		liveSetupCheck(f.t, r, 404, "not_found")
	} else {
		liveSetupCheck(f.t, r, 200, "")
		if err := json.Unmarshal(r.body, &d); err != nil {
			f.t.Fatalf("SETUP_FAILURE: instruction decode: %v", err)
		}
	}
	return d.Revision
}
func (f *fixture) liveInstruction(op, path, text string) {
	f.t.Helper()
	revision := f.liveInstructionRevision(op, path)
	liveSetupCheck(f.t, f.liveJSON("PUT", path, op, map[string]any{"expected_revision": revision, "text": text}), 200, "")
}
func (f *fixture) liveConfig(member string, delay int) {
	dir := filepath.Join(f.teamup(), "config", "members")
	if err := os.MkdirAll(dir, 0700); err != nil {
		f.t.Fatal(err)
	}
	b := []byte(fmt.Sprintf(`{"format_version":2,"normal_delay_ms":%d}`, delay))
	if err := os.WriteFile(filepath.Join(dir, member+".json"), b, 0600); err != nil {
		f.t.Fatal(err)
	}
	// Reload requires an empty body, not a JSON object.
	r := f.liveJSON("POST", "/v1/config:reload", f.operator(), nil)
	liveSetupCheck(f.t, r, 200, "")
	var result struct {
		Outcome string `json:"outcome"`
	}
	if json.Unmarshal(r.body, &result) != nil || result.Outcome != "applied" {
		f.t.Fatalf("SETUP_FAILURE: override reload was not applied: %s", r.body)
	}
}

type liveDocument struct {
	ID        string          `json:"id"`
	Sequence  int64           `json:"accepted_sequence"`
	SentAt    string          `json:"created_at"`
	ReadState json.RawMessage `json:"read_state"`
}
type livePage struct {
	Messages []liveDocument `json:"messages"`
	HasMore  bool         `json:"has_more"`
}
type livePriority struct {
	Count  int     `json:"count"`
	Oldest *string `json:"oldest_sent_at"`
}
type liveSummary struct {
	Through      int64      `json:"through_sequence"`
	Count        int        `json:"count"`
	Urgent       livePriority `json:"urgent"`
	Normal       livePriority `json:"normal"`
	Low          livePriority `json:"low"`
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

func (f *fixture) liveSummary(a liveActor, after int64) (liveSummary, []byte) {
	r := f.liveRequest("GET", a.messages()+fmt.Sprintf(":summary?after_sequence=0&instructions_after=%d", after), a.handle, nil, "")
	liveCheck(f.t, r, 200, "")
	var d liveSummary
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
func (f *fixture) livePage(a liveActor, after int64, order string, limit int) livePage {
	r := f.liveRequest("GET", a.messages()+fmt.Sprintf("?after_sequence=%d&limit=%d", after, limit)+func() string {
		if order != "" {
			return "&order=" + order
		}
		return ""
	}(), a.handle, nil, "")
	liveCheck(f.t, r, 200, "")
	var d livePage
	if err := json.Unmarshal(r.body, &d); err != nil {
		f.t.Fatal(err)
	}
	return d
}
func liveIDs(p livePage) []string {
	ids := []string{}
	for _, m := range p.Messages {
		ids = append(ids, m.ID)
	}
	return ids
}
func TestSummaryVisibility(t *testing.T) {
	v := liveVisibleRoom(t)
	f := v.f
	visible, _ := v.emit("summary")
	left := f.liveSend(v.human, v.left, []string{v.m.id}, "left channel", "low")
	_ = left
	f.liveCohort(v.operator, v.left, v.n.id)
	f.liveSend(v.m.handle, v.base, []string{v.m.id}, "own message", "urgent")
	s, _ := f.liveSummary(v.m, 0)
	if s.Count != 2 || s.Normal.Count != 1 || s.Urgent.Count != 1 || s.Low.Count != 0 || s.Low.Oldest != nil {
		t.Fatalf("visibility/empty priorities: %+v", s)
	}
	page := f.livePage(v.m, 0, "newest", 100)
	if !reflect.DeepEqual(liveIDs(page), []string{visible[1], visible[0]}) {
		t.Fatalf("visibility/order: %+v", page)
	}
	if s.Through != page.Messages[0].Sequence || s.Normal.Oldest == nil || *s.Normal.Oldest != page.Messages[1].SentAt || s.Urgent.Oldest == nil || *s.Urgent.Oldest != page.Messages[0].SentAt {
		t.Fatalf("summary count/min/max differs from messages: %+v %+v", s, page)
	}
	v.seen(v.n, visible[0])
	v.seen(v.m, visible...)
	after, _ := f.liveSummary(v.m, 0)
	if !reflect.DeepEqual(s, after) {
		t.Fatalf("receipts changed summary: before=%+v after=%+v", s, after)
	}
	read := f.livePage(v.m, 0, "newest", 100)
	if !reflect.DeepEqual(liveIDs(page), liveIDs(read)) || page.HasMore != read.HasMore {
		t.Fatal("receipts changed selection")
	}
	if bytesEqualJSON(page.Messages[0].ReadState, read.Messages[0].ReadState) {
		t.Fatal("positive read_state enrichment did not change after Seen")
	}
	for _, a := range []liveActor{v.n} {
		liveCheck(t, f.liveRequest("GET", a.messages()+":summary?after_sequence=0", v.m.handle, nil, ""), 404, "not_found")
	}
	old := v.m
	v.m = f.liveReconnect(v.m)
	liveCheck(t, f.liveRequest("GET", old.messages()+":summary?after_sequence=0", old.handle, nil, ""), 401, "replaced")
}
func bytesEqualJSON(a, b json.RawMessage) bool {
	var x, y any
	_ = json.Unmarshal(a, &x)
	_ = json.Unmarshal(b, &y)
	return reflect.DeepEqual(x, y)
}
func TestInstructionSummary(t *testing.T) {
	v := liveVisibleRoom(t)
	f := v.f
	roomStart := f.liveInstructionRevision(v.operator, "/v1/room/instructions")
	yStart := f.liveInstructionRevision(v.operator, "/v1/channels/"+v.y+"/instructions")
	start := f.through(v.human)
	f.liveInstruction(v.operator, "/v1/room/instructions", "room first")
	f.liveInstruction(v.operator, "/v1/channels/"+v.y+"/instructions", "Y first")
	f.liveInstruction(v.operator, "/v1/channels/"+v.x+"/instructions", "X hidden")
	f.liveInstruction(v.operator, "/v1/channels/"+v.left+"/instructions", "L old")
	f.liveCohort(v.operator, v.left, v.n.id)
	f.liveInstruction(v.operator, "/v1/room/instructions", "room newest")
	s, _ := f.liveSummary(v.m, start)
	c := s.Instructions.Changed
	if len(c) != 2 || c[0].Source != "channel" || c[0].Channel != v.y || c[0].Name != "visible-Y" || c[0].Revision != yStart+1 || c[1].Source != "room" || c[1].Revision != roomStart+2 {
		t.Fatalf("expected current-Y then latest room only: %+v", s.Instructions)
	}
	s, _ = f.liveSummary(v.m, f.through(v.human))
	if s.Instructions.Changed == nil || len(s.Instructions.Changed) != 0 {
		t.Fatalf("newest cursor requires changed:[]: %+v", s.Instructions)
	}
}
func TestRoomOrderAndReceipts(t *testing.T) {
	f, h := liveRoom(t)
	a := f.liveActor("order")
	ch := f.channelID(h)
	ids := []string{}
	for i := 0; i < 3; i++ {
		ids = append(ids, f.liveSend(h, ch, []string{a.id}, fmt.Sprintf("order %d", i), "normal"))
	}
	p := f.livePage(a, 0, "newest", 2)
	if !p.HasMore || !reflect.DeepEqual(liveIDs(p), []string{ids[2], ids[1]}) {
		t.Fatalf("newest+limit+has_more: %+v", p)
	}
	after := f.livePage(a, p.Messages[1].Sequence, "", 100)
	if after.HasMore || !reflect.DeepEqual(liveIDs(after), []string{ids[2]}) {
		t.Fatalf("after_sequence must be exclusive: %+v", after)
	}
	asc := f.livePage(a, 0, "", 100)
	if asc.HasMore || !reflect.DeepEqual(liveIDs(asc), ids) {
		t.Fatalf("ascending order/has_more: %+v", asc)
	}
	s, _ := f.liveSummary(a, 0)
	liveCheck(t, f.liveJSON("POST", "/v1/members/"+a.id+"/inbox:seen", a.handle, map[string]any{"ids": ids}), 200, "")
	again := f.livePage(a, 0, "newest", 2)
	s2, _ := f.liveSummary(a, 0)
	if !reflect.DeepEqual(liveIDs(p), liveIDs(again)) || p.HasMore != again.HasMore || !reflect.DeepEqual(s, s2) {
		t.Fatal("Seen changed order/selection/has_more/summary")
	}
}
func TestMessageSummarySizeAndReplayBudget(t *testing.T) {
	// The API-populated dataset is a prerequisite, separate from the final
	// measured summary query. Leave cleanup time before either driver cap.
	const populationBudget = 240 * time.Second
	if deadline, ok := t.Deadline(); ok && time.Until(deadline) < populationBudget+30*time.Second {
		t.Fatal("SETUP_FAILURE: the room summary scale check requires -test.timeout=300s (driver outer cap 315s) for API population and cleanup")
	}
	f, h := liveRoom(t)
	a := f.liveActor("volume")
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
			r := f.liveJSON("POST", "/v1/session:heartbeat", actor.handle, nil)
			liveSetupCheck(t, r, 200, "")
			expires, err := time.Parse(time.RFC3339Nano, r.header.Get("Teamup-Session-Expires-At"))
			if err != nil || !expires.After(time.Now().Add(renewEvery)) {
				t.Fatalf("SETUP_FAILURE: room summary scale: %s heartbeat has no valid lease beyond next renewal", actor.name)
			}
			t.Logf("room summary scale: renewed %s until %s", actor.name, expires.Format(time.RFC3339Nano))
		}
		nextRenew = time.Now().Add(renewEvery)
	}
	var small []byte
	populationStart := time.Now()
	renewActors(true)
	for i := 1; i <= 10000; i++ {
		if time.Since(populationStart) >= populationBudget {
			t.Fatalf("SETUP_FAILURE: room summary scale: API population exceeded %s after %d of 10000 rows; summary budget not measured", populationBudget, i-1)
		}
		renewActors(false)
		f.liveSend(h, ch, []string{a.id}, fmt.Sprintf("volume-%d", i), "normal")
		if i == 3 {
			renewActors(true)
			_, small = f.liveSummary(a, 0)
		}
		if i == 3000 {
			renewActors(true)
			_, large := f.liveSummary(a, 0)
			if len(regexp.MustCompile(`:[0-9]+`).ReplaceAll(large, []byte(":0"))) != len(regexp.MustCompile(`:[0-9]+`).ReplaceAll(small, []byte(":0"))) {
				t.Fatalf("summary grows with history: 3=%d 3000=%d", len(small), len(large))
			}
		}
	}
	t.Logf("room summary scale: API population rows=10000 elapsed=%s", time.Since(populationStart))
	renewActors(true)
	start := time.Now()
	s, _ := f.liveSummary(a, 0)
	elapsed := time.Since(start)
	t.Logf("room summary scale: room summary rows=10000 elapsed=%s", elapsed)
	if s.Count != 10000 || elapsed >= 200*time.Millisecond {
		t.Fatalf("room summary scale: count/budget: count=%d elapsed=%s", s.Count, elapsed)
	}
}
