//go:build linux

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/project"
)

// Developer-owned native-wire peer for CLIFIX mailbox regressions. It drives
// the shipped OpenCode bridge against a real scratch room, without an app/model.
type clifixMailboxRoom struct {
	t                     *testing.T
	h                     *runtimeHarness
	path, member, channel string
	peer                  *openCodeBridge
}
type clifixLanding struct {
	BatchID  string `json:"batch_id"`
	Prompt   string `json:"prompt"`
	Delivery string `json:"delivery"`
}

var clifixBatch = regexp.MustCompile(`^bat_[0-9a-z]{26}$`)

func newClifixMailboxRoom(t *testing.T, delay int64) *clifixMailboxRoom {
	t.Helper()
	h := newRuntimeHarness(t)
	h.env = append(h.env, "TEAMUP_TEST_IDLE_TIMEOUT=10m")
	path := h.newProject(t, "clifix-mailbox")
	h.deferDown(t, path)
	setConfigInt(t, path, "normal_delay_ms", delay)
	setConfigInt(t, path, "fetch_interval_ms", 2000)
	selected, err := project.Discover(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	peer := startOpenCodeBridge(t, h, path, "ses_clifix0123456789abcdefghijkl", selected.Binding.ProjectID)
	joined, why := clifixBridgeCall(peer, "chat.join", `{"idempotency_key":"clifix-mailbox-join"}`)
	if why != "" || joined["outcome"] != "joined_ready" {
		t.Fatalf("setup: join=%v %q", joined, why)
	}
	member, _ := joined["member_id"].(string)
	if member == "" {
		t.Fatal("setup: missing member")
	}
	r := &clifixMailboxRoom{t, h, path, member, blackboxChannelID(t, h, path, "global"), peer}
	r.signal("idle")
	return r
}
func (r *clifixMailboxRoom) signal(kind string) {
	r.t.Helper()
	_, why := clifixBridgeCall(r.peer, "session.signal", fmt.Sprintf(`{"kind":%q}`, kind))
	if why != "" {
		r.t.Fatalf("setup: signal: %s", why)
	}
}
func (r *clifixMailboxRoom) send(text, priority string) string {
	r.t.Helper()
	args := []string{"send", "--channel", r.channel, "--to", r.member, "--text", text, "--json"}
	if priority != "" {
		args = append(args, "--priority", priority)
	}
	return decodeBlackboxAdmission(r.t, r.h.mustRun(r.t, r.path, args...), r.member).Message.ID
}
func (r *clifixMailboxRoom) land(within time.Duration) clifixLanding {
	r.t.Helper()
	timer := time.NewTimer(within)
	defer timer.Stop()
	for {
		select {
		case line, ok := <-r.peer.lines:
			if !ok {
				r.t.Fatal("connector closed before mail.land")
			}
			var f copilotBridgeFrame
			if err := json.Unmarshal([]byte(line), &f); err != nil {
				r.t.Fatal(err)
			}
			if f.Method == "mailbox.wake" {
				r.t.Fatalf("the stream must omit mailbox.wake, received %s", line)
			}
			if f.Method != "mail.land" {
				continue
			}
			var raw map[string]json.RawMessage
			if json.Unmarshal(f.Payload, &raw) != nil || len(raw) != 3 {
				r.t.Fatalf("mail.land interface fields: %s", line)
			}
			var p clifixLanding
			if json.Unmarshal(f.Payload, &p) != nil || !clifixBatch.MatchString(p.BatchID) || p.Prompt == "" || (p.Delivery != "queue" && p.Delivery != "steer") {
				r.t.Fatalf("invalid mail.land: %s", line)
			}
			if f.Version != 1 || f.Kind != "event" || f.ID != "" || f.Error != nil {
				r.t.Fatalf("invalid land envelope: %s", line)
			}
			if !strings.Contains(p.Prompt, "batch "+p.BatchID) {
				r.t.Errorf("formatted prompt omits stable batch: %q", p.Prompt)
			}
			r.t.Logf("mail.land batch=%s delivery=%s bytes=%d", p.BatchID, p.Delivery, len(p.Prompt))
			return p
		case <-timer.C:
			r.t.Fatalf("no mail.land within %s", within)
		}
	}
}
func (r *clifixMailboxRoom) result(p clifixLanding, outcome, reason string) {
	r.t.Helper()
	payload := map[string]string{"batch_id": p.BatchID, "outcome": outcome}
	if outcome == "refused" {
		payload["reason"] = reason
	}
	b, _ := json.Marshal(map[string]any{"version": 1, "kind": "event", "method": "mail.land_result", "payload": payload})
	r.peer.write(string(b))
}
func (r *clifixMailboxRoom) seen(id string, want bool) {
	r.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		seen := blackboxSeen(r.t, r.h, r.path, id, r.member)
		if seen == want {
			return
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("Seen=%v want%v", seen, want)
		}
		time.Sleep(30 * time.Millisecond)
	}
}
func (r *clifixMailboxRoom) quiet(d time.Duration) {
	r.t.Helper()
	timer := time.NewTimer(d)
	defer timer.Stop()
	for {
		select {
		case line, ok := <-r.peer.lines:
			if !ok {
				r.t.Fatal("connector closed")
			}
			if strings.Contains(line, `"mail.land"`) || strings.Contains(line, `"mailbox.wake"`) {
				r.t.Fatalf("unexpected additional handover: %s", line)
			}
		case <-timer.C:
			return
		}
	}
}

// The pin is member identity only. The older shared reader requires the
// removed authority_epoch; keep this developer fixture strict to the actual pin.
func clifixBridgeResponse(b *openCodeBridge, method, payload string) copilotBridgeFrame {
	b.t.Helper()
	b.serial++
	id := fmt.Sprintf("fixture-call-%d", b.serial)
	b.write(fmt.Sprintf(`{"version":1,"kind":"request","id":%q,"method":%q,"payload":%s}`, id, method, payload))
	for {
		f := b.frame()
		if f.Kind == "event" && f.Method == "bridge.membership" {
			var p struct {
				Generation int            `json:"child_generation"`
				Fresh      bool           `json:"fresh_join"`
				Pin        map[string]any `json:"pinned_member"`
			}
			if json.Unmarshal(f.Payload, &p) != nil || p.Generation != 1 || len(p.Pin) != 1 || p.Pin["member_id"] == "" {
				b.t.Fatalf("setup: malformed identity-only membership: %s", f.Payload)
			}
			continue
		}
		if f.Kind == "response" && f.ID == id {
			return f
		}
		if f.Method == "mailbox.wake" || f.Method == "mail.land" {
			b.t.Fatalf("unexpected handover while waiting for %s: %s", method, f.Payload)
		}
	}
}
func clifixBridgeCall(b *openCodeBridge, method, payload string) (map[string]any, string) {
	f := clifixBridgeResponse(b, method, payload)
	if f.Error != nil {
		return nil, f.Error.Message
	}
	var value map[string]any
	if err := json.Unmarshal(f.Payload, &value); err != nil {
		b.t.Fatalf("setup: %s response %s", method, f.Payload)
	}
	return value, ""
}
func clifixBridgeTool(b *openCodeBridge, method, payload string) (string, string) {
	f := clifixBridgeResponse(b, method, payload)
	if f.Error != nil {
		return "", f.Error.Message
	}
	var text string
	if err := json.Unmarshal(f.Payload, &text); err != nil {
		b.t.Fatalf("%s not rendered text: %s", method, f.Payload)
	}
	return text, ""
}
