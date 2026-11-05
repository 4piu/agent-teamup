//go:build acceptance

package followup

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"
)

// LIVEFIRST A-5 (interfaces, L-1/L-2): the first frame of every event stream is
// a live.snapshot. With a cursor the room can replay from it carries
// cursor_reset:false, no cursor field, and the SSE id is the client's cursor;
// with no cursor it is a reset: cursor_reset:true, cursor W, id W.
func TestLiveFirstA5SnapshotFrames(t *testing.T) {
	f := newFixture(t)
	f.up()
	op := f.operator()
	a := f.enroll("lf-a5", "LF A5")
	c := f.connect("lf-a5", "LF A5", nil)
	if c.Handle == "" {
		t.Fatalf("fixture precondition: agent cannot connect: %d", c.Result.Status)
	}
	f.post(f.sender(), f.channelID(op), a, "lf-a5: some history", nil)
	cursor := f.through(c.Handle)

	first := func(label string, l *ledger) frame {
		f.waitFor(15*time.Second, func() bool { l.mu.Lock(); defer l.mu.Unlock(); return len(l.frames) > 0 }, label+": a first frame")
		l.mu.Lock()
		defer l.mu.Unlock()
		return l.frames[0]
	}
	decode := func(label string, fr frame) map[string]json.RawMessage {
		if fr.Event != "live.snapshot" {
			t.Fatalf("%s: first frame is %q, want live.snapshot", label, fr.Event)
		}
		var data map[string]json.RawMessage
		if err := json.Unmarshal([]byte(fr.Data), &data); err != nil {
			t.Fatalf("%s: live.snapshot data is not an object: %v", label, err)
		}
		return data
	}

	recent := f.openLedger(c.Handle, cursor)
	defer recent.stop()
	fr := first("recent cursor", recent)
	data := decode("recent cursor", fr)
	if string(data["cursor_reset"]) != "false" {
		t.Errorf("recent cursor: cursor_reset = %s, want false", data["cursor_reset"])
	}
	if _, has := data["cursor"]; has {
		t.Errorf("recent cursor: live.snapshot carries cursor %s; only a reset carries it", data["cursor"])
	}
	if fr.ID != strconv.FormatInt(cursor, 10) {
		t.Errorf("recent cursor: SSE id = %q, want the client's cursor %d", fr.ID, cursor)
	}

	reset := f.openLedger(c.Handle, -1)
	defer reset.stop()
	fr = first("no cursor", reset)
	data = decode("no cursor", fr)
	var w int64
	if string(data["cursor_reset"]) != "true" || json.Unmarshal(data["cursor"], &w) != nil || w < cursor {
		t.Errorf("no cursor: want cursor_reset true and cursor W >= %d, got reset=%s cursor=%s", cursor, data["cursor_reset"], data["cursor"])
	}
	if fr.ID != strconv.FormatInt(w, 10) {
		t.Errorf("no cursor: SSE id = %q, want W %d", fr.ID, w)
	}

	person := f.openLedger(op, f.through(op))
	defer person.stop()
	if d := decode("person, recent cursor", first("person", person)); string(d["cursor_reset"]) != "false" {
		t.Errorf("person, recent cursor: cursor_reset = %s, want false", d["cursor_reset"])
	}
}
