//go:build acceptance

package at185

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"
)

// The default remains 8192, so the original default-bound assertions are kept.
// These cases add independently configured off/tiny-budget observations.
func TestConfiguredOffAndTinyBudgetsKeepSummaryAndDurableMail(t *testing.T) {
	for _, budget := range []int{0, 1} {
		t.Run(map[int]string{0: "off", 1: "one-byte"}[budget], func(t *testing.T) {
			r := newRoomWithSettings(t, map[string]any{"wake_inbox_bytes": budget})
			h := r.join("18500012-0000-4000-8000-000000000012", true)
			const body = "AT185 configured budget retains this complete café task"
			id := r.send(h.member, body, "urgent")
			hintOnly(t, h.wake(), body)
			stillUnread(t, r, h, id)
			h.quiet()
			containsAll(t, h.inbox(), id, body)
			h.ack(id)
		})
	}
}

func TestBudgetEditsNeedRestartAndReconnectUsesServingGeneration(t *testing.T) {
	r := newRoomWithSettings(t, map[string]any{"wake_inbox_bytes": 0})
	const subject = "18500013-0000-4000-8000-000000000013"
	h := r.join(subject, true)
	member := h.member
	check := func(marker string, full bool) {
		t.Helper()
		id := r.send(h.member, marker, "urgent")
		wake := h.wake()
		if full {
			containsAll(t, wake, id, marker)
			if len(wake) > 8192 {
				t.Fatalf("serving default-sized budget exceeded: %d UTF-8 bytes", len(wake))
			}
		} else {
			hintOnly(t, wake, marker)
		}
		stillUnread(t, r, h, id)
		h.ack(id)
		h.quiet()
	}
	reconnect := func() {
		t.Helper()
		if err := h.session.Close(); err != nil {
			t.Fatal(err)
		}
		_ = h.listener.Close()
		h = r.join(subject, true)
		if h.member != member {
			t.Fatalf("reconnect changed member identity: %s -> %s", member, h.member)
		}
	}
	check("AT185_GENERATION initial off", false)
	r.storeSetting("wake_inbox_bytes", 8192)
	check("AT185_GENERATION stored enable before restart", false)
	reconnect()
	check("AT185_GENERATION reconnect before restart stays off", false)
	r.must("server", "down")
	r.must("server", "up", "-d")
	reconnect()
	check("AT185_GENERATION restart enables content", true)
	r.storeSetting("wake_inbox_bytes", 0)
	check("AT185_GENERATION stored disable before restart", true)
	reconnect()
	check("AT185_GENERATION reconnect before restart keeps content", true)
	r.must("server", "down")
	r.must("server", "up", "-d")
	reconnect()
	check("AT185_GENERATION next restart disables content", false)
}

func TestWholeWakeUTF8BudgetEqualityAndOneByteOver(t *testing.T) {
	// Calibrate only against an actual complete native payload. Each subsequent
	// fresh room uses the same labels, recipient subject and equal-length mail.
	// The equality case must demonstrate that its final byte count is identical;
	// otherwise this is a fixture-stability failure, never an assumed boundary.
	var completeBytes int
	run := func(t *testing.T, budget int, full bool) {
		r := newRoomWithSettings(t, map[string]any{"wake_inbox_bytes": budget, "max_tool_result_bytes": 65536, "excerpt_bytes": 1024})
		h := r.join("18500015-0000-4000-8000-000000000015", true)
		bodies := []string{"AT185_BOUNDARY one café task", "AT185_BOUNDARY two 日本語 tasks", "AT185_BOUNDARY three complete tasks"}
		var ids []string
		for i, body := range bodies {
			priority := "low"
			if i == len(bodies)-1 {
				priority = "urgent"
			}
			ids = append(ids, r.send(h.member, body, priority))
		}
		wake := h.wake()
		if full {
			containsAll(t, wake, append(ids, bodies...)...)
			if len(wake) > budget {
				t.Fatalf("whole final wake exceeds configured UTF-8 byte budget: %d > %d", len(wake), budget)
			}
			if completeBytes == 0 {
				completeBytes = len(wake)
			} else if len(wake) != completeBytes || len(wake) != budget {
				t.Fatalf("boundary fixture did not establish exact equality: calibration=%d actual=%d budget=%d", completeBytes, len(wake), budget)
			}
		} else {
			hintOnly(t, wake, bodies...)
		}
		stillUnread(t, r, h, ids...)
		h.ack(ids...)
	}
	if !t.Run("calibrate-complete-final-text", func(t *testing.T) { run(t, 32768, true) }) {
		return
	}
	if completeBytes < 2 {
		t.Fatalf("invalid complete-payload calibration: %d", completeBytes)
	}
	if !t.Run("equal-fits", func(t *testing.T) { run(t, completeBytes, true) }) {
		return
	}
	t.Run("one-byte-over-falls-back", func(t *testing.T) { run(t, completeBytes-1, false) })
}

func TestWakeBudgetCannotExceedSmallerToolResultLimit(t *testing.T) {
	const wakeBudget, smallerToolBudget = 32768, 8192
	var demonstratedCompleteSize int
	for _, toolBudget := range []int{65536, smallerToolBudget} {
		if !t.Run(fmt.Sprintf("tool-budget-%d", toolBudget), func(t *testing.T) {
			// Existing tester-owned acceptance setup establishes these admission
			// values as compatible with an 8192-byte tool-result setting.
			r := newRoomWithSettings(t, map[string]any{"wake_inbox_bytes": wakeBudget, "max_tool_result_bytes": toolBudget, "excerpt_bytes": 1024, "max_message_bytes": 1024, "max_attachment_bytes": 4096, "max_message_attachments": 1})
			h := r.join("18500016-0000-4000-8000-000000000016", true)
			var ids, bodies []string
			for i := 0; i < 20; i++ {
				body := fmt.Sprintf("AT185_SMALLER_TOOL_%02d_", i) + strings.Repeat("x", 480)
				bodies = append(bodies, body)
				priority := "low"
				if i == 19 {
					priority = "urgent"
				}
				ids = append(ids, r.send(h.member, body, priority))
				if i < 19 {
					time.Sleep(1100 * time.Millisecond)
				}
			}
			wake := h.wake()
			if toolBudget > smallerToolBudget {
				containsAll(t, wake, append(ids, bodies...)...)
				demonstratedCompleteSize = len(wake)
				if demonstratedCompleteSize <= smallerToolBudget || demonstratedCompleteSize > wakeBudget {
					t.Fatalf("fixture did not place the full payload between both budgets: %d", demonstratedCompleteSize)
				}
			} else {
				hintOnly(t, wake, "AT185_SMALLER_TOOL_")
			}
			stillUnread(t, r, h, ids...)
			h.ack(ids...)
		}) {
			return
		}
	}
}

func TestLargeWakeBudgetPreservesOrdinaryInboxExcerptLimit(t *testing.T) {
	r := newRoomWithSettings(t, map[string]any{"wake_inbox_bytes": 32768, "max_tool_result_bytes": 65536, "excerpt_bytes": 64})
	h := r.join("18500017-0000-4000-8000-000000000017", true)
	const start, end = "AT185_EXCERPT_START_", "_AT185_EXCERPT_END"
	body := start + strings.Repeat("é", 200) + end
	id := r.send(h.member, body, "urgent")
	hintOnly(t, h.wake(), start, end)
	stillUnread(t, r, h, id)
	page := h.inbox()
	containsAll(t, page, id, start)
	if strings.Contains(page, end) || !regexp.MustCompile(`"complete"\s*:\s*false`).MatchString(page) {
		t.Fatalf("ordinary inbox excerpt limit/completeness changed: %s", page)
	}
	h.ack(id)
}
