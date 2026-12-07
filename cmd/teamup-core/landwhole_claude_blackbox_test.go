//go:build claude_own_delivery

package main

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"
)

// In a Claude Code own session, a message of
// 16 384 bytes and ten of 16 000 bytes land whole, with no pointer line and no
// count line.
func TestLandwholeClaudeKeepsWholeMessageBodies(t *testing.T) {
	r := newClaudeOwnRoom(t, "lw-claude", claudeOwnRoute{socket: true, sessionTail: "21", settings: map[string]int64{
		"normal_delay_ms": 3000, "max_message_bytes": 16384, "max_tool_result_bytes": 4 << 20}})
	one := "lw-one-" + strings.Repeat("o", 16384-len("lw-one-"))
	oneID := r.send(one, "")
	prompts := r.waitPrompts(1, 20*time.Second)
	if !strings.Contains(prompts[0], one) || strings.Contains(prompts[0], "Read the rest with the message tool") {
		t.Errorf("LANDWHOLE_PRODUCT_FAILURE: the 16 384-byte message is shown whole with no pointer line (%d bytes landed)", len(prompts[0]))
	}
	r.hook(prompts[0]) // the matching hook accepts the landing
	r.waitSeen(oneID, 10*time.Second)
	r.event("stop") // the turn ends, so the next landing is due
	var bodies []string
	var ids []string
	for i := 0; i < 10; i++ {
		body := fmt.Sprintf("lw-ten-%02d-", i)
		body += strings.Repeat("t", 16000-len(body))
		bodies = append(bodies, body)
		ids = append(ids, r.send(body, ""))
	}
	prompts = r.waitPrompts(2, 30*time.Second)
	got := prompts[1]
	for i, body := range bodies {
		if !strings.Contains(got, body) {
			t.Errorf("LANDWHOLE_PRODUCT_FAILURE: message %d of the ten is shown whole", i)
		}
	}
	if strings.Contains(got, "Read the rest with the message tool") || regexp.MustCompile(`earlier messages? (is|are) waiting`).MatchString(got) {
		t.Errorf("LANDWHOLE_PRODUCT_FAILURE: no pointer and no count line when all ten fit the route: %.300q", got)
	}
	r.hook(got)
	for i, id := range ids {
		r.waitSeen(id, 10*time.Second) // Accepted landing marks every shown message Seen.
		_ = i
	}
	if len(got) > 327680 {
		t.Errorf("the landing is %d bytes, over the route's 327 680-byte capacity", len(got))
	}
}
