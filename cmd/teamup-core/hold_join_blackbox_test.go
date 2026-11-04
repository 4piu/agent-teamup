//go:build linux

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

// Shared mailbox invariants use a shipped OpenCode bridge. Unlike Pi's retired
// hold, OpenCode accepts queue/steer delivery while working (P4d-own).
func TestOpenCodeMailboxLandingAndSeenBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("process fixture")
	}
	r := newClifixMailboxRoom(t, 0)
	for _, c := range []struct{ name, signal, priority, delivery string }{
		{"idle-normal", "idle", "normal", "queue"},
		{"working-normal", "working", "normal", "queue"},
		{"working-urgent", "working", "urgent", "steer"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r.signal(c.signal)
			body := "Private inbox content for " + c.name + ": quotes \" and a newline\nThe whole body lands."
			id := r.send(body, c.priority)
			p := r.land(10 * time.Second)
			if p.Delivery != c.delivery || !strings.HasPrefix(p.Prompt, "Teamup mail: 1 message · batch "+p.BatchID+"\n") || !strings.Contains(p.Prompt, "— "+id+" · #global ("+r.channel+") · ") || !strings.Contains(p.Prompt, body) {
				t.Fatalf("landing=%+v", p)
			}
			if strings.Contains(p.Prompt, " · PRIORITY") != (c.priority == "urgent") {
				t.Fatal(p.Prompt)
			}
			r.seen(id, false)
			r.result(p, "accepted", "")
			r.seen(id, true)
			r.quiet(3 * time.Second)
			inbox, why := clifixBridgeTool(r.peer, "chat.inbox", `{"limit":10}`)
			if why != "" || strings.Contains(inbox, id) {
				t.Fatalf("accepted mail remains unread: %s %s", inbox, why)
			}
			shown, why := clifixBridgeTool(r.peer, "chat.message", `{"id":"`+id+`"}`)
			if why != "" || !strings.Contains(shown, body) || !strings.Contains(shown, id) {
				t.Fatal(shown, why)
			}
			if _, why := clifixBridgeTool(r.peer, "chat.acknowledge", `{"ids":["`+id+`"]}`); why == "" {
				t.Fatal("retired acknowledge tool answered")
			}
		})
	}
	t.Run("cut-landing", func(t *testing.T) {
		r.signal("idle")
		id := r.send(strings.Repeat("y", 5000)+" tail-of-cut", "normal")
		p := r.land(10 * time.Second)
		if !strings.Contains(p.Prompt, "… Read the rest with the message tool: "+id) || strings.Contains(p.Prompt, "tail-of-cut") {
			t.Fatal(p.Prompt)
		}
		r.result(p, "accepted", "")
		r.quiet(3 * time.Second)
		r.seen(id, false)
		text, why := clifixBridgeTool(r.peer, "chat.message", `{"id":"`+id+`"}`)
		if why != "" || !strings.Contains(text, "tail-of-cut") {
			t.Fatal(text, why)
		}
		r.seen(id, true)
	})
	r.peer.close()
}

// The pull-only connector has no native delivery consumer, so these reads
// exercise whole-body versus summary/excerpt Seen semantics independently.
func TestOpenCodeMailboxWholeReadAndExcerptBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("process fixture")
	}
	h := newRuntimeHarness(t)
	path := h.newProject(t, "mailbox-reads")
	h.deferDown(t, path)
	h.mustRun(t, path, "connector", "opencode", "install")
	h.mustRun(t, path, "server", "up", "-d")
	const subject = "ses_readwhole0123456789abcdefghijkl"
	client := newExternalAPIClient(externalStatus(t, h, path).SocketPath)
	body, _ := json.Marshal(map[string]any{"connector_protocol": 1, "adapter_id": "teamup.opencode", "adapter_version": "1", "subject_namespace": "opencode", "subject_value": subject, "display_name": "Mailbox reader", "idempotency_key": "read-join"})
	if code, data := client.request(t, http.MethodPost, "/v1/sessions/agent:join", string(body), "", nil); code != http.StatusOK {
		t.Fatalf("join: status=%d body=%s", code, data)
	}
	member, _ := runOpenCodeTool(t, h, path, subject, "status", `{}`)["member_id"].(string)
	read := func(method, input string) string {
		command := h.command(path, nil, "connector", "opencode", "tool", "--session-id", subject, "--method", method)
		command.Stdin = strings.NewReader(input)
		var stdout, stderr bytes.Buffer
		command.Stdout, command.Stderr = &stdout, &stderr
		if err := command.Run(); err != nil {
			t.Fatalf("%s: %v; stderr=%s", method, err, stderr.String())
		}
		var text string
		if err := json.Unmarshal(stdout.Bytes(), &text); err != nil {
			t.Fatalf("%s: %v; stdout=%s", method, err, stdout.String())
		}
		return text
	}
	channel := blackboxChannelID(t, h, path, "global")
	send := func(text string) string {
		return decodeBlackboxAdmission(t, h.mustRun(t, path, "chat", "send", "--channel", channel, "--to", member, "--text", text, "--json"), member).Message.ID
	}
	short := send("Short body read whole in the inbox.")
	long := send(strings.Repeat("x", 3000) + " tail-of-long")
	read("status", `{}`)
	if blackboxSeen(t, h, path, short, member) || blackboxSeen(t, h, path, long, member) {
		t.Fatal("summary marked Seen")
	}
	text := read("inbox", `{"limit":10}`)
	if !strings.Contains(text, "Short body read whole") || strings.Contains(text, "tail-of-long") {
		t.Fatal(text)
	}
	if !blackboxSeen(t, h, path, short, member) || blackboxSeen(t, h, path, long, member) {
		t.Fatal("whole body/excerpt Seen boundary lost")
	}
	text = read("message", `{"id":"`+long+`"}`)
	if !strings.Contains(text, "tail-of-long") || !blackboxSeen(t, h, path, long, member) {
		t.Fatal(text)
	}
}

// blackboxSeen returns the member's read state for the message and whether
// its Seen is set.
func blackboxSeen(t *testing.T, harness *runtimeHarness, projectPath, messageID, memberID string) bool {
	t.Helper()
	output := harness.mustRun(t, projectPath, "chat", "show", messageID, "--json")
	type readState struct {
		MemberID string  `json:"member_id"`
		SeenAt   *string `json:"seen_at"`
	}
	var shown struct {
		ReadState []readState `json:"read_state"`
		Message   *struct {
			ReadState []readState `json:"read_state"`
		} `json:"message"`
	}
	if err := json.Unmarshal([]byte(output), &shown); err != nil {
		t.Fatalf("show %s: %v; output=%s", messageID, err, output)
	}
	states := shown.ReadState
	if shown.Message != nil {
		states = shown.Message.ReadState
	}
	for _, state := range states {
		if state.MemberID == memberID {
			return state.SeenAt != nil
		}
	}
	t.Fatalf("message %s has no read state for %s: %s", messageID, memberID, output)
	return false
}
