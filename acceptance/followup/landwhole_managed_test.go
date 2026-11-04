//go:build acceptance && p6one

package followup

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func landSeen(f *fixture, id, member string) bool {
	var shown struct {
		ReadState []struct {
			Member string  `json:"member_id"`
			Seen   *string `json:"seen_at"`
		} `json:"read_state"`
	}
	res := f.do(http.MethodGet, "/v1/messages/"+id, f.operator(), nil)
	if res.Status != http.StatusOK {
		return false
	}
	res.decode(f.t, &shown)
	for _, rs := range shown.ReadState {
		if rs.Member == member && rs.Seen != nil {
			return true
		}
	}
	return false
}

// landedFrames are the user frames the stand-in app received, oldest first.
func (h *p6RealHost) landedFrames() []string {
	names, _ := filepath.Glob(filepath.Join(h.records, "user-*.json"))
	var out []string
	for _, name := range names {
		raw, _ := os.ReadFile(name)
		out = append(out, string(raw))
	}
	return out
}

func (h *p6RealHost) waitFrames(n int, within time.Duration) []string {
	h.f.t.Helper()
	var got []string
	h.f.waitFor(within, func() bool { got = h.landedFrames(); return len(got) >= n }, fmt.Sprintf("the app to receive %d landings", n))
	return got
}

// LANDWHOLE A-3 (L-1 to L-3): a managed worker on the stand-in app (no model).
// One 15 000-byte message lands whole and is Seen at the landing; twelve of
// 15 000 bytes sent together land as the newest ten, whole, with two counted.
func TestLandwholeA3ManagedWorkerGetsWholeMessages(t *testing.T) {
	h := newP6RealHost(t)
	c := h.create("lw-worker", "sonnet", "medium")
	if cmd := h.waitCommand(c.MemberID, c.Command.CommandID, 40*time.Second); cmd.State != "done" {
		t.Fatalf("fixture precondition: the create ends done: %+v", cmd)
	}
	h.waitState(c.MemberID, "running", 30*time.Second)
	h.f.writeCfg("settings.json", settingsJSON("normal_delay_ms", "5000", "fetch_interval_ms", "2000", "max_message_bytes", "262144", "max_tool_result_bytes", "1048576"))
	if out, code := h.f.reload(); code != 0 {
		t.Fatalf("fixture precondition: reload settings.json: %d\n%s", code, out)
	}
	person, channel := h.f.sender(), h.f.channelID(h.owner)
	body := func(tag string, size int) string { return tag + strings.Repeat("a", size-len(tag)) }
	baseline := len(h.landedFrames())

	first := body("lw-first-", 15000)
	m := h.f.post(person, channel, c.MemberID, first, nil)
	frames := h.waitFrames(baseline+1, 30*time.Second)
	got := frames[len(frames)-1]
	if !strings.Contains(got, first) {
		t.Errorf("LANDWHOLE_PRODUCT_FAILURE: the landed request carries the 15 000-byte body byte for byte (%d bytes landed)", len(got))
	}
	if strings.Contains(got, "Read the rest with the message tool") {
		t.Errorf("LANDWHOLE_PRODUCT_FAILURE: a pointer line remains in a landing of a whole message")
	}
	h.f.waitFor(10*time.Second, func() bool { return landSeen(h.f, m.ID, c.MemberID) }, "LANDWHOLE_PRODUCT_FAILURE: the first message Seen at its landing (the worker read nothing with a tool)")

	var ids []string
	var texts []string
	for i := 0; i < 12; i++ {
		text := body(fmt.Sprintf("lw-b%02d-", i), 15000)
		texts = append(texts, text)
		ids = append(ids, h.f.post(person, channel, c.MemberID, text, nil).ID)
	}
	frames = h.waitFrames(baseline+2, 40*time.Second)
	got = frames[len(frames)-1]
	for i := 2; i < 12; i++ {
		if !strings.Contains(got, texts[i]) {
			t.Errorf("LANDWHOLE_PRODUCT_FAILURE: message %d of the twelve is shown whole (newest ten)", i)
		}
	}
	for i := 0; i < 2; i++ {
		if strings.Contains(got, fmt.Sprintf("lw-b%02d-", i)) {
			t.Errorf("LANDWHOLE_PRODUCT_FAILURE: message %d is counted, not shown", i)
		}
	}
	if !strings.Contains(got, "2 earlier messages are waiting.") {
		t.Errorf("LANDWHOLE_PRODUCT_FAILURE: the two older messages are counted")
	}
	if strings.Contains(got, "Read the rest with the message tool") {
		t.Errorf("LANDWHOLE_PRODUCT_FAILURE: a pointer line remains")
	}
	for _, id := range ids[2:] {
		id := id
		h.f.waitFor(10*time.Second, func() bool { return landSeen(h.f, id, c.MemberID) }, "LANDWHOLE_PRODUCT_FAILURE: every shown message Seen at the landing")
	}

	// A-1, managed capacity 524 288: a 200 000-byte message lands whole.
	big := body("lw-big-", 200000)
	bigMsg := h.f.post(person, channel, c.MemberID, big, nil)
	frames = h.waitFrames(baseline+3, 40*time.Second)
	if got := frames[len(frames)-1]; !strings.Contains(got, big) {
		t.Errorf("LANDWHOLE_PRODUCT_FAILURE: the 200 000-byte message is shown whole on the managed route (%d bytes landed)", len(got))
	}
	h.f.waitFor(40*time.Second, func() bool { return landSeen(h.f, bigMsg.ID, c.MemberID) }, "LANDWHOLE_PRODUCT_FAILURE: the 200 000-byte message Seen at its landing")
}
