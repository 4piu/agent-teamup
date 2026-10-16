//go:build linux

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Model-free: real isolated core and Codex MCP processes, with /bin/true as
// the queue executable. No messages or native model turns are requested.
func TestCodexRoomPolicyBlackBox(t *testing.T) {
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "codex-room-policy")
	harness.deferDown(t, projectPath)
	harness.mustRun(t, projectPath, "server", "up", "-d")
	api := newExternalAPIClient(externalStatus(t, harness, projectPath).SocketPath)
	operator, _ := externalOperator(t, api, true)
	const subject = "123e4567-e89b-12d3-a456-426614174000"
	writeCodexSessionMeta(t, harness, subject, `"exec"`)
	client := connectCodexMCPProcess(t, harness, projectPath, "/bin/true")
	call := func(name string, args map[string]any) string {
		t.Helper()
		result, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Meta: mcp.Meta{"threadId": subject}, Arguments: args})
		if err != nil || result == nil || result.IsError {
			t.Fatalf("%s: %v %+v", name, err, result)
		}
		return externalMailboxMCPText(t, result)
	}
	var policy connectorchat.RoomInstructions
	code, data := api.request(t, http.MethodGet, "/v1/room/instructions", "", operator, nil)
	if code != 200 || json.Unmarshal(data, &policy) != nil || policy.Revision != 1 || policy.Text == "" {
		t.Fatalf("initial policy %d %s", code, data)
	}
	checkReceipt := func(text string, want connectorchat.RoomInstructions) {
		t.Helper()
		if strings.HasPrefix(text, "[oversized result:") {
			_, text, _ = strings.Cut(text, "\n")
		}
		var got struct {
			Policy   connectorchat.RoomInstructions `json:"room_instructions"`
			Guidance string                         `json:"guidance"`
			Outcome  string                         `json:"outcome"`
		}
		if json.Unmarshal([]byte(text), &got) != nil || !got.Policy.Equal(want) || got.Guidance != connectorchat.RoomPolicyGuidance || got.Outcome != "joined_ready" {
			t.Fatalf("join receipt changed policy: %.500s", text)
		}
	}
	key := map[string]any{"idempotency_key": "policy-join"}
	checkReceipt(call("join", key), policy)
	if strings.Contains(call("status", map[string]any{}), `"room_instructions"`) {
		t.Fatal("join policy repeated on ordinary result")
	}
	edit := func(text string) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"expected_revision": policy.Revision, "text": text})
		code, data := api.request(t, http.MethodPut, "/v1/room/instructions", string(body), operator, nil)
		if code != 200 || json.Unmarshal(data, &policy) != nil {
			t.Fatalf("edit %d %s", code, data)
		}
	}
	edit("Policy edited after first join")
	retry := call("join", key)
	checkReceipt(retry, policy)
	if !strings.Contains(retry, `"replayed":true`) {
		t.Fatal("same-key retry lost replay state")
	}
	edit(strings.Repeat("<>&\x00", 16384))
	snapshot := call("room_snapshot", map[string]any{})
	if !strings.Contains(snapshot, `{"room":true}`) || strings.Contains(snapshot, "# Room instructions") {
		t.Fatal("oversized ordinary policy not withheld")
	}
	whole := call("read_instructions", map[string]any{"room": true})
	if !strings.HasPrefix(whole, "[oversized result:") {
		t.Fatal("whole policy not marked oversized")
	}
	_, raw, _ := strings.Cut(whole, "\n")
	var read struct {
		Policy connectorchat.RoomInstructions `json:"room_instructions"`
	}
	if json.Unmarshal([]byte(raw), &read) != nil || !read.Policy.Equal(policy) {
		t.Fatal("full read changed current policy")
	}
	if strings.Contains(call("status", map[string]any{}), `"room_instructions"`) {
		t.Fatal("explicitly read policy repeated")
	}
	edit("")
	clear := call("room_snapshot", map[string]any{})
	if !strings.Contains(clear, `"text":""`) || !strings.Contains(clear, connectorchat.RoomPolicyGuidance) {
		t.Fatal("clear did not present replacement guidance")
	}
}
