//go:build linux

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// CODEXWAIT I-1: the test plays Codex; the room and MCP connector are real
// processes. No model, connector implementation seam, or injected status is used.
func TestCodexwaitI1ApprovalActivityBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("real room and connector processes")
	}
	h := newRuntimeHarness(t)
	h.env = append(h.env, "TEAMUP_TEST_IDLE_TIMEOUT=60s")
	for i, arm := range []string{"approve", "refuse", "room-stopped"} {
		t.Run(arm, func(t *testing.T) {
			p := h.newProject(t, "codexwait-"+arm)
			h.deferDown(t, p)
			h.mustRun(t, p, "server", "up", "-d")
			thread := fmt.Sprintf("123e4567-e89b-42d3-a456-4266141741%02d", i)
			writeCodexSessionMeta(t, h, thread, `"cli"`)
			rollout := filepath.Join(h.root, "home", ".codex", "sessions", "2026", "09", "20", "rollout-2026-09-20T00-00-00-"+thread+".jsonl")
			appendRecord := func(kind, turn string) {
				t.Helper()
				f, err := os.OpenFile(rollout, os.O_APPEND|os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				defer f.Close()
				_, err = fmt.Fprintf(f, `{"timestamp":%q,"type":"event_msg","payload":{"type":%q,"turn_id":%q}}`+"\n", time.Now().UTC().Format(time.RFC3339Nano), kind, turn)
				if err != nil {
					t.Fatal(err)
				}
			}
			appendRecord("task_started", "history")
			appendRecord("task_complete", "history")
			session := connectCodexMCPProcess(t, h, p, "/bin/false")
			result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "attach", Meta: mcp.Meta{"threadId": thread}, Arguments: map[string]any{"native_subject": thread, "source": "startup"}})
			if err != nil || result.IsError {
				t.Fatalf("attach: %v %+v", err, result)
			}
			joinCodexMCP(t, session, thread, "codexwait-"+arm)
			api := newExternalAPIClient(externalStatus(t, h, p).SocketPath)
			op, _ := externalOperator(t, api, false)
			memberID := ""
			waitStatus := func(want string, deadline time.Time) {
				t.Helper()
				last := ""
				for time.Now().Before(deadline) {
					code, raw := api.request(t, http.MethodGet, "/v1/members", "", op, nil)
					if code != http.StatusOK {
						t.Fatalf("members: %d %s", code, raw)
					}
					var body struct {
						Members []struct {
							ID          string `json:"id"`
							DisplayName string `json:"display_name"`
							Activity    *struct {
								Status     string                          `json:"status"`
								ObservedAt time.Time                       `json:"observed_at"`
								Historical bool                            `json:"historical"`
								Reason     *struct{ Code, Summary string } `json:"reason"`
							} `json:"activity"`
						} `json:"members"`
					}
					if err := json.Unmarshal(raw, &body); err != nil {
						t.Fatal(err)
					}
					for _, m := range body.Members {
						if m.DisplayName != "Codex "+thread[:8] {
							continue
						}
						if memberID == "" {
							memberID = m.ID
						}
						if m.ID != memberID {
							t.Fatalf("member identity changed: %s -> %s", memberID, m.ID)
						}
						if m.Activity == nil {
							continue
						}
						b, _ := json.Marshal(m.Activity)
						last = string(b)
						if m.Activity.Status != want || m.Activity.Historical {
							continue
						}
						if want == "waiting" && (m.Activity.Reason == nil || m.Activity.Reason.Code != "waiting_for_user" || m.Activity.Reason.Summary != "Waiting in its own app." || m.Activity.ObservedAt.IsZero()) {
							t.Fatalf("waiting reason/observation: %s", last)
						}
						t.Logf("%s member=%s activity=%s", arm, memberID, last)
						return
					}
					time.Sleep(10 * time.Millisecond)
				}
				t.Fatalf("CODEXWAIT I-1: want %s before deadline; last=%s", want, last)
			}
			call := func(event string) time.Time {
				t.Helper()
				start := time.Now()
				ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
				defer cancel()
				r, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "session_event", Meta: mcp.Meta{"threadId": thread}, Arguments: map[string]any{"native_subject": thread, "turn_id": "turn-1", "event": event}})
				elapsed := time.Since(start)
				if err != nil {
					t.Fatalf("CODEXWAIT I-1 %s: %v (after %s)", event, err, elapsed)
				}
				var texts []string
				for _, c := range r.Content {
					if v, ok := c.(*mcp.TextContent); ok {
						texts = append(texts, v.Text)
					}
				}
				if r.IsError || strings.TrimSpace(strings.Join(texts, "")) != "{}" {
					t.Fatalf("CODEXWAIT I-1 %s must answer exactly {}: %+v text=%q", event, r, texts)
				}
				if elapsed > time.Second {
					t.Fatalf("CODEXWAIT CW-10 %s took %s, bound 1s", event, elapsed)
				}
				t.Logf("%s %s answered {} in %s", arm, event, elapsed)
				return start
			}
			waitStatus("idle", time.Now().Add(5*time.Second))
			appendRecord("task_started", "turn-1")
			waitStatus("busy", time.Now().Add(5*time.Second))
			if arm == "room-stopped" {
				h.mustRun(t, p, "server", "down")
				call("permission_request")
				call("post_tool_use")
				call("stop")
				return
			}
			start := call("permission_request")
			waitStatus("waiting", start.Add(time.Second))
			if arm == "approve" {
				call("post_tool_use")
				waitStatus("busy", time.Now().Add(5*time.Second))
				appendRecord("task_complete", "turn-1")
			} else {
				appendRecord("turn_aborted", "turn-1")
			}
			waitStatus("idle", time.Now().Add(5*time.Second))
		})
	}
}
