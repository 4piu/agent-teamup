//go:build linux

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/project"
)

// Drive all four shipping agent surfaces against a real disposable core. No
// model or native turn is needed to exercise search, paging and whole reads.
func TestFourHarnessHistorySearchBlackBox(t *testing.T) {
	for _, name := range []string{"codex", "claude", "copilot", "opencode"} {
		t.Run(name, func(t *testing.T) {
			harness := newRuntimeHarness(t)
			root := harness.newProject(t, "history-search-"+name)
			harness.deferDown(t, root)
			harness.mustRun(t, root, "server", "up", "-d")
			selected, err := project.Discover(context.Background(), root)
			if err != nil {
				t.Fatal(err)
			}
			call := roomAdminHarness(t, harness, root, name, selected.Binding.ProjectID)
			invoke := func(tool string, args map[string]any) string {
				t.Helper()
				text, failure := call(tool, args)
				if failure != "" {
					t.Fatalf("%s: %s", tool, failure)
				}
				return text
			}
			status := invoke("status", map[string]any{})
			var identity struct {
				MemberID   string `json:"member_id"`
				Attachment struct {
					MemberID string `json:"member_id"`
				} `json:"attachment"`
			}
			if err := json.Unmarshal([]byte(blackboxReceiptJSON(t, status)), &identity); err != nil {
				t.Fatal(err)
			}
			if identity.MemberID == "" {
				identity.MemberID = identity.Attachment.MemberID
			}
			if identity.MemberID == "" {
				t.Fatalf("missing identity: %s", status)
			}
			roster, err := decodeLiveRoster([]byte(harness.mustRun(t, root, "chat", "members", "--json")), []byte(harness.mustRun(t, root, "chat", "channels", "--json")), true)
			if err != nil {
				t.Fatal(err)
			}
			var ids []string
			// Keep the body above the default excerpt size so this exercises the
			// bounded search window rather than the whole-message fast path.
			body := strings.Repeat("opening irrelevant prose ", 120) + "🙂 Café delta words prefixable <&>"
			for index := 0; index < 4; index++ {
				text := body
				if index == 3 {
					text = "unrelated distractor"
				}
				sent := invoke("send", map[string]any{"idempotency_key": fmt.Sprintf("search-%d", index), "channel_id": roster.globalID, "recipient_member_ids": []string{identity.MemberID}, "text": text})
				var receipt struct {
					Message struct {
						ID string `json:"id"`
					} `json:"message"`
				}
				if err := json.Unmarshal([]byte(blackboxReceiptJSON(t, sent)), &receipt); err != nil || receipt.Message.ID == "" {
					t.Fatalf("send: %s, %v", sent, err)
				}
				if index < 3 {
					ids = append(ids, receipt.Message.ID)
				}
			}
			args := map[string]any{"query": `cafe "delta words" pref*`, "limit": 2, "channel_id": roster.globalID, "sender_member_id": identity.MemberID, "recipient_member_id": identity.MemberID, "priority": "normal"}
			page := invoke("history", args)
			if !strings.Contains(page, "⟦Café⟧") || strings.Contains(page, "unrelated distractor") || strings.Contains(page, "["+ids[0]+"]") || strings.Index(page, "["+ids[1]+"]") < 0 || strings.Index(page, "["+ids[2]+"]") < strings.Index(page, "["+ids[1]+"]") {
				t.Fatalf("search excerpt/order: %s", page)
			}
			// A bounded lead makes the match readable; it must not expand back
			// into the body's opening just because the remaining excerpt fits.
			first, _, _ := strings.Cut(page, "⟦")
			_, lead, ok := strings.Cut(first, ids[1]+"]")
			if !ok {
				t.Fatalf("missing first result: %s", page)
			}
			_, lead, ok = strings.Cut(lead, "\n") // skip the message header
			if !ok || len(strings.TrimPrefix(lead, "…")) > 2048/4 {
				t.Fatalf("unbounded context before the first match: %q", lead)
			}
			_, footer, ok := strings.Cut(page, "More history: call history with ")
			if !ok {
				t.Fatalf("missing continuation: %s", page)
			}
			line, _, _ := strings.Cut(footer, "\n")
			var next map[string]any
			if err := json.Unmarshal([]byte(strings.TrimSuffix(line, ".")), &next); err != nil {
				t.Fatal(err)
			}
			for _, filter := range []string{"query", "limit", "channel_id", "sender_member_id", "recipient_member_id", "priority"} {
				if fmt.Sprint(next[filter]) != fmt.Sprint(args[filter]) {
					t.Fatalf("continuation lost %s: %v", filter, next)
				}
			}
			older := invoke("history", next)
			if !strings.Contains(older, "["+ids[0]+"]") || strings.Contains(older, "["+ids[1]+"]") || strings.Contains(older, "More history:") {
				t.Fatalf("older search skipped/repeated a match: %s", older)
			}
			whole := invoke("message", map[string]any{"id": ids[0]})
			if !strings.Contains(whole, body) || strings.Contains(whole, "⟦Café⟧") {
				t.Fatalf("whole read lost content: %s", whole)
			}
			api := newExternalAPIClient(externalStatus(t, harness, root).SocketPath)
			operator, _ := externalOperator(t, api, true)
			defer api.request(t, http.MethodDelete, "/v1/session", "", operator, nil)
			code, data := api.request(t, http.MethodGet, "/v1/messages/"+ids[0], "", operator, nil)
			var stored struct {
				ReadState []struct {
					State  string  `json:"state"`
					SeenAt *string `json:"seen_at"`
				} `json:"read_state"`
			}
			if code != http.StatusOK || json.Unmarshal(data, &stored) != nil || len(stored.ReadState) != 1 || stored.ReadState[0].State != "unread" || stored.ReadState[0].SeenAt == nil {
				t.Fatalf("search/read must report seen without ack: %d %s", code, data)
			}
			if _, failure := call("history", map[string]any{"query": strings.Repeat(" ", 8193)}); !strings.Contains(failure, "8192") {
				t.Fatalf("raw query byte bound: %s", failure)
			}
		})
	}
}
