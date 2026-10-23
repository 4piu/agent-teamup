//go:build acceptance

package at185

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func containsAll(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(text, part) {
			t.Fatalf("wake lacks complete actionable content %q: %s", part, text)
		}
	}
}
func hintOnly(t *testing.T, text string, bodies ...string) {
	t.Helper()
	if !strings.Contains(strings.ToLower(text), "inbox") {
		t.Fatalf("fallback lacks instruction to read inbox: %s", text)
	}
	for _, body := range bodies {
		if strings.Contains(text, body) {
			t.Fatalf("short hint leaked body/excerpt %q: %s", body, text)
		}
	}
}
func stillUnread(t *testing.T, r *room, h *host, ids ...string) {
	t.Helper()
	for _, id := range ids {
		state := r.state(id, h.member)
		if state.State != "unread" || state.SeenAt != nil {
			t.Fatalf("wake changed seen/ack state of %s: %+v", id, state)
		}
	}
}

// First baseline failure must be here, after the baseline real server and
// connector have successfully delivered a wake; no new config is required.
func TestIdleCompleteContentActAndAckWithoutInbox(t *testing.T) {
	r := newRoom(t)
	h := r.join("18500001-0000-4000-8000-000000000001", true)
	const a = "AT185 complete first task: report the number seven."
	const b = "AT185 complete second task: retain the word café."
	first := r.send(h.member, a, "low")
	second := r.send(h.member, b, "urgent")
	wake := h.wake()
	containsAll(t, wake, first, second, a, b)
	if len(wake) > 8192 {
		t.Fatalf("content wake exceeds default bound: %d", len(wake))
	}
	stillUnread(t, r, h, first, second)
	h.quiet() // background content fetch must not start a reminder/read loop
	// Act on the supplied instruction through the real connector without inbox.
	var shown map[string]any
	decode(t, r.must("chat", "show", first, "--json"), &shown)
	message := shown
	if nested, ok := shown["message"].(map[string]any); ok {
		message = nested
	}
	sender, ok := message["sender_member_id"].(string)
	if !ok || sender == "" {
		t.Fatal("message has no sender for the controlled reply")
	}
	h.call("send", map[string]any{"session_id": h.id, "idempotency_key": "at185-act-from-wake", "channel_id": r.channel(), "recipient_member_ids": []string{sender}, "reply_to_message_id": first, "text": "7"})
	h.ack(first) // act on the supplied task, then explicitly acknowledge it
	h.ack(first) // explicit acknowledgement is idempotent
	if state := r.state(first, h.member); state.State != "acknowledged" {
		t.Fatalf("ack state: %+v", state)
	}
	stillUnread(t, r, h, second)
	for _, name := range h.calls {
		if name == "inbox" {
			t.Fatal("controlled host used inbox before acting/ack")
		}
	}
	later := r.send(h.member, "AT185 later arrival remains discoverable", "urgent")
	next := h.wake()
	containsAll(t, next, second, b, later, "AT185 later arrival remains discoverable")
	h.quiet()
	inbox := h.inbox()
	containsAll(t, inbox, second, later)
	h.ack(second, later)
}

func TestOversizedOrExcerptedContentFallsBack(t *testing.T) {
	r := newRoom(t)
	h := r.join("18500002-0000-4000-8000-000000000002", true)
	const start, end = "AT185_LONG_BEGIN_", "_AT185_LONG_END"
	body := start + strings.Repeat("é", 5000) + end
	id := r.send(h.member, body, "urgent")
	hintOnly(t, h.wake(), start, end)
	stillUnread(t, r, h, id)
	h.quiet()
	containsAll(t, h.inbox(), id)
	h.ack(id)
}

func TestCombinedBacklogFallsBackWithoutPartialContent(t *testing.T) {
	r := newRoom(t)
	h := r.join("18500003-0000-4000-8000-000000000003", true)
	var ids, markers []string
	for i := 0; i < 12; i++ {
		marker := fmt.Sprintf("AT185_BACKLOG_%02d_", i)
		body := marker + strings.Repeat("b", 800)
		markers = append(markers, marker)
		ids = append(ids, r.send(h.member, body, "low"))
	}
	ids = append(ids, r.send(h.member, "AT185_BACKLOG_TRIGGER", "urgent"))
	hintOnly(t, h.wake(), append(markers, "AT185_BACKLOG_TRIGGER")...)
	stillUnread(t, r, h, ids...)
	h.quiet()
	inbox := h.inbox()
	containsAll(t, inbox, ids...)
	// Bodies may require further reads; this assertion only checks that the
	// fallback did not consume, acknowledge or hide mailbox entries.
	h.ack(ids...)
}

func TestUnreadContinuationFallsBackWithoutConsumingLaterEntries(t *testing.T) {
	r := newRoom(t)
	h := r.join("18500007-0000-4000-8000-000000000007", true)
	var ids []string
	// The public API has a maximum page size of 100. Create 101 entries,
	// pacing below the documented operator rate rather than changing limits.
	for i := 0; i < 101; i++ {
		priority := "low"
		if i == 100 {
			priority = "urgent"
		}
		ids = append(ids, r.send(h.member, fmt.Sprintf("AT185_PAGE_%03d", i), priority))
		if i < 100 {
			time.Sleep(1100 * time.Millisecond)
		}
	}
	hintOnly(t, h.wake(), "AT185_PAGE_")
	stillUnread(t, r, h, ids[0], ids[50], ids[100])
	h.quiet()
	page := h.inbox()
	if !regexp.MustCompile(`"has_more"\s*:\s*true`).MatchString(page) {
		t.Fatalf("fixture did not establish a continuation: %s", page)
	}
	containsAll(t, page, ids[0])
	stillUnread(t, r, h, ids[100])
	h.ack(ids[:100]...)
	containsAll(t, h.inbox(), ids[100])
	h.ack(ids[100])
}

func TestPendingInstructionsPreserveShortHint(t *testing.T) {
	for _, scope := range []string{"channel", "room"} {
		t.Run(scope, func(t *testing.T) {
			r := newRoom(t)
			h := r.join("18500004-0000-4000-8000-000000000004", true)
			handle := r.operator()
			path := "/v1/channels/" + r.channel() + "/instructions"
			var revision any = float64(0)
			if scope == "room" {
				path = "/v1/room/instructions"
				revision = r.api("GET", path, nil, handle)["revision"]
			} else {
				snapshot := r.api("GET", "/v1/snapshot", nil, handle)
				instructions, ok := snapshot["instructions"].([]any)
				if !ok {
					t.Fatal("snapshot lacks instructions")
				}
				for _, entry := range instructions {
					instruction := entry.(map[string]any)
					if instruction["channel_id"] == r.channel() {
						revision = instruction["revision"]
					}
				}
			}
			const instruction = "AT185 updated channel instruction: report completed work once."
			r.api("PUT", path, map[string]any{"expected_revision": revision, "text": instruction}, handle)
			const body = "AT185_WITH_PENDING_INSTRUCTIONS"
			id := r.send(h.member, body, "urgent")
			hintOnly(t, h.wake(), body, instruction)
			stillUnread(t, r, h, id)
			text := h.call("status", map[string]any{"session_id": h.id})
			containsAll(t, text, instruction)
			containsAll(t, h.inbox(), id)
			h.ack(id)
		})
	}
}

func TestNormalPromptAndBusyRouteStayShort(t *testing.T) {
	r := newRoom(t)
	h := r.join("18500005-0000-4000-8000-000000000005", true)
	const body = "AT185_BUSY_BODY_MUST_NOT_BE_INJECTED"
	id := r.send(h.member, body, "low")
	hintOnly(t, h.event("user_prompt_submit"), body)
	// This socket accepts input during a busy native turn; it is steering,
	// rather than an idle start, and therefore must retain the short hint.
	urgent := r.send(h.member, "AT185_BUSY_URGENT_BODY", "urgent")
	hintOnly(t, h.wake(), body, "AT185_BUSY_URGENT_BODY")
	stillUnread(t, r, h, id, urgent)
	containsAll(t, h.inbox(), id, urgent)
	h.ack(id, urgent)
	h.event("stop")
	h.quiet()
}

func TestPauseFenceAndRestartPreserveDurableMail(t *testing.T) {
	r := newRoom(t)
	h := r.join("18500006-0000-4000-8000-000000000006", true)
	handle := r.operator()
	path := "/v1/members/" + h.member
	current := r.api("GET", path+"/delivery-fence", nil, handle)
	fence := current["fence"].(map[string]any)
	result := r.api("POST", path+":fence-deliveries", map[string]any{"expected_revision": fence["revision"], "operation_token": "at185-pause"}, handle)
	fence = result["fence"].(map[string]any)
	id := r.send(h.member, "AT185 mail held durably while paused", "urgent")
	h.quiet()
	stillUnread(t, r, h, id)
	r.must("server", "down")
	r.must("server", "up", "-d")
	// Do not assert unconditional at-least-once delivery after restart.
	// Wait for the established connector recovery, then prove the Pause guard
	// and durable mailbox independently of best-effort native delivery.
	deadline := time.Now().Add(30 * time.Second)
	for {
		var members struct {
			Members []struct {
				ID, Presence   string
				DeliveryPaused bool `json:"delivery_paused"`
			}
		}
		decode(t, r.must("chat", "members", "--json"), &members)
		online := false
		for _, member := range members.Members {
			if member.ID == h.member {
				if !member.DeliveryPaused {
					t.Fatal("restart cleared Pause")
				}
				online = member.Presence == "online"
			}
		}
		if online {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("connector did not recover online")
		}
		time.Sleep(250 * time.Millisecond)
	}
	h.quiet()
	stillUnread(t, r, h, id)
	containsAll(t, h.inbox(), id)
	h.ack(id)
	handle = r.operator()
	r.api("POST", path+":release-deliveries", map[string]any{"expected_revision": fence["revision"], "operation_token": "at185-pause"}, handle)
	const later = "AT185 fresh mail after restart and unpause"
	next := r.send(h.member, later, "urgent")
	containsAll(t, h.wake(), next, later)
	h.ack(next)
	// A foreign session cannot operate on this host's durable inbox.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	refused, err := h.session.CallTool(ctx, &mcp.CallToolParams{Name: "inbox", Arguments: map[string]any{"session_id": "18509999-0000-4000-8000-000000009999"}})
	if err != nil {
		t.Fatalf("foreign-session refusal must be a tool result, not transport failure: %v", err)
	}
	if !refused.IsError {
		t.Fatal("foreign session inbox was accepted")
	}
}
