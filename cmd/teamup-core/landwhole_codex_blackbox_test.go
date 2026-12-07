//go:build codex_own_delivery

package main

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Codex's own session has a capacity of 131 071 bytes. Ten
// messages of 16 000 bytes: the newest that fit land whole and the rest are
// counted. One 200 000-byte message (max_message_bytes raised) does not fit
// and is a count.
func TestLandwholeCodexFitsWholeMessagesWithinArgumentCapacity(t *testing.T) {
	r := newCodexOwnRoom(t, "lw-codex", map[string]int64{
		"normal_delay_ms": 3000, "max_message_bytes": 262144, "max_tool_result_bytes": 4 << 20,
	})
	var bodies []string
	for i := 0; i < 10; i++ {
		body := fmt.Sprintf("lw-cx-%02d-", i)
		body += strings.Repeat("c", 16000-len(body))
		bodies = append(bodies, body)
		r.send(body, "")
	}
	calls := r.waitCalls(1, 30*time.Second)
	r.checkHandOver(calls[0])
	msg := calls[0].message
	if len(msg) > 131071 {
		t.Errorf("LANDWHOLE_PRODUCT_FAILURE: the --message argument is %d bytes, over the 131 071-byte capacity", len(msg))
	}
	shown := 0
	for i := len(bodies) - 1; i >= 0; i-- {
		if strings.Contains(msg, bodies[i]) {
			if shown != len(bodies)-1-i {
				t.Errorf("LANDWHOLE_PRODUCT_FAILURE: the shown messages are the newest, without a gap (message %d)", i)
			}
			shown++
		} else if strings.Contains(msg, fmt.Sprintf("lw-cx-%02d-", i)) {
			t.Errorf("LANDWHOLE_PRODUCT_FAILURE: message %d is cut, not whole", i)
		}
	}
	if shown < 7 || shown > 8 {
		t.Errorf("LANDWHOLE_PRODUCT_FAILURE: 131 071 bytes hold 8 messages of 16 000 bytes plus the header, got %d shown", shown)
	}
	want := fmt.Sprintf("%d earlier messages are waiting. Read them with the inbox tool.", 10-shown)
	if !strings.Contains(msg, want) {
		t.Errorf("LANDWHOLE_PRODUCT_FAILURE: the rest is counted (%q): %.400q", want, msg)
	}
	if strings.Contains(msg, "Read the rest with the message tool") {
		t.Errorf("LANDWHOLE_PRODUCT_FAILURE: no pointer line remains")
	}

	// A message that cannot fit is a count, never a cut.
	big := "lw-big-" + strings.Repeat("b", 200000-len("lw-big-"))
	before := len(r.queueCalls())
	r.sendAPI(big)
	next := r.waitCalls(before+1, 30*time.Second)[before]
	r.checkHandOver(next)
	if strings.Contains(next.message, "lw-big-") || len(next.message) > 131071 {
		t.Errorf("LANDWHOLE_PRODUCT_FAILURE: a 200 000-byte message is counted, not shown or cut: %d bytes %.300q", len(next.message), next.message)
	}
	if !regexp.MustCompile(`\d+ (new|earlier) messages? (is|are) waiting`).MatchString(next.message) {
		t.Errorf("LANDWHOLE_PRODUCT_FAILURE: the landing says how many are waiting: %.300q", next.message)
	}
}
