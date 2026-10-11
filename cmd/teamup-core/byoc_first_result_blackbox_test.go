//go:build linux

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// These are protocol fixtures, not model calls: use the actual core and
// connector processes to prove the first tool may mutate and still presents
// the instructions loaded at bootstrap.
func TestCodexAndCopilotFirstToolPresentsChannelInstructions(t *testing.T) {
	for _, harnessName := range []string{"codex", "copilot"} {
		for _, first := range []string{"status", "send", "acknowledge"} {
			t.Run(harnessName+"/"+first, func(t *testing.T) {
				harness := newRuntimeHarness(t)
				projectPath := harness.newProject(t, harnessName+"-first-"+first)
				harness.deferDown(t, projectPath)
				// Hold the fixture server before short-lived CLI roster reads.
				// Its 200 ms idle grace can otherwise race a later manual up.
				harness.mustRun(t, projectPath, "server", "up", "-d")
				roster, err := decodeLiveRoster(
					[]byte(harness.mustRun(t, projectPath, "chat", "members", "--json")),
					[]byte(harness.mustRun(t, projectPath, "chat", "channels", "--json")), false)
				if err != nil {
					t.Fatal(err)
				}
				api := newExternalAPIClient(externalStatus(t, harness, projectPath).SocketPath)
				operator, _ := externalOperator(t, api, true)
				const instruction = "Present this context before reporting a result."
				code, body := api.request(t, http.MethodPut, "/v1/channels/"+roster.globalID+"/instructions",
					fmt.Sprintf(`{"expected_revision":0,"text":%q}`, instruction), operator, nil)
				if code != http.StatusOK {
					t.Fatalf("set instructions: %d %s", code, body)
				}
				if code, _ := api.request(t, http.MethodDelete, "/v1/session", "", operator, nil); code != http.StatusNoContent {
					t.Fatalf("close operator: %d", code)
				}
				var arguments map[string]any
				switch first {
				case "send":
					arguments = map[string]any{"idempotency_key": "first-send", "channel_id": roster.globalID, "recipient_member_ids": []string{roster.humanID}, "text": "first"}
				case "acknowledge":
					arguments = map[string]any{"ids": []string{"msg_00000000000000000000000000"}}
				default:
					arguments = map[string]any{}
				}
				var call func(string, map[string]any) string
				if harnessName == "codex" {
					const subject = "123e4567-e89b-12d3-a456-426614174000"
					writeCodexSessionMeta(t, harness, subject, `"exec"`)
					client := connectCodexMCPProcess(t, harness, projectPath, "/bin/true")
					joinCodexMCP(t, client, subject, "first-result-join")
					call = func(name string, args map[string]any) string {
						t.Helper()
						result, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Meta: mcp.Meta{"threadId": subject}, Arguments: args})
						if err != nil || result == nil || result.IsError {
							t.Fatalf("%s: %v %+v", name, err, result)
						}
						return externalMailboxMCPText(t, result)
					}
				} else {
					peer := startCopilotBridgePeer(t, harness.projectBinary(projectPath), projectPath, "11111111-1111-4111-8111-111111111111")
					defer peer.close(t)
					peer.onboard(t) // explicit join, no prior ordinary read
					call = func(name string, args map[string]any) string {
						t.Helper()
						result := peer.request(t, "chat."+name, args)
						if result.Error != nil {
							t.Fatalf("%s: %+v", name, result.Error)
						}
						var text string
						if err := json.Unmarshal(result.Payload, &text); err != nil {
							t.Fatalf("%s must return one rendered string: %v %s", name, err, result.Payload)
						}
						return text
					}
				}
				raw := call(first, arguments)
				updates := externalMailboxInstructionUpdates(t, raw)
				if len(updates) != 1 || updates[0].ChannelID != roster.globalID || updates[0].Text != instruction || updates[0].Revision != 1 || updates[0].State != "current" {
					t.Fatalf("first result missing current context: %s", raw)
				}
				raw = call("acknowledge", map[string]any{"ids": []string{"msg_00000000000000000000000000"}})
				if len(externalMailboxInstructionUpdates(t, raw)) != 0 {
					t.Fatalf("initial context repeated: %s", raw)
				}
			})
		}
	}
}

func externalMailboxMCPText(t *testing.T, result *mcp.CallToolResult) string {
	t.Helper()
	if result == nil || result.IsError || result.StructuredContent != nil || len(result.Content) != 1 {
		t.Fatalf("expected one rendered text result, without a structured duplicate: %+v", result)
	}
	content, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("expected text, got %T", result.Content[0])
	}
	return content.Text
}

type externalMailboxInstruction struct {
	ChannelID string `json:"channel_id"`
	Text      string `json:"text"`
	Revision  int64  `json:"revision"`
	State     string `json:"state"`
}

func externalMailboxInstructionUpdates(t *testing.T, text string) []externalMailboxInstruction {
	t.Helper()
	_, updates, found := strings.Cut(text, "# Channel instruction updates\n")
	if !found {
		return nil
	}
	line, _, _ := strings.Cut(updates, "\n")
	var result []externalMailboxInstruction
	if err := json.Unmarshal([]byte(line), &result); err != nil {
		t.Fatalf("invalid rendered instruction updates: %v %s", err, text)
	}
	return result
}
