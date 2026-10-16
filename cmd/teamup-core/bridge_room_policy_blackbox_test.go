//go:build linux

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

// Model-free installed bridges use real enrollment/HTTP and model-facing
// encoded output. No native model/provider process is invoked.
func TestBridgeRoomPolicyJoinReadAndReplayBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("disposable bridge process fixture")
	}
	for _, adapter := range []string{"copilot", "opencode"} {
		t.Run(adapter, func(t *testing.T) {
			harness := newRuntimeHarness(t)
			project := harness.newProject(t, "bridge-policy-"+adapter)
			harness.deferDown(t, project)
			harness.mustRun(t, project, "connector", adapter, "install")
			harness.mustRun(t, project, "server", "up", "-d")
			status := externalStatus(t, harness, project)
			client := newExternalAPIClient(status.SocketPath)
			handle, _ := externalOperator(t, client, false)
			code, body := client.request(t, http.MethodGet, "/v1/room/instructions", "", handle, nil)
			var policy connectorchat.RoomInstructions
			if code != http.StatusOK || json.Unmarshal(body, &policy) != nil {
				t.Fatalf("policy GET %d %s", code, body)
			}
			edit := func(text string) {
				t.Helper()
				payload, _ := json.Marshal(map[string]any{"text": text, "expected_revision": policy.Revision})
				code, body = client.request(t, http.MethodPut, "/v1/room/instructions", string(payload), handle, nil)
				if code != http.StatusOK || json.Unmarshal(body, &policy) != nil {
					t.Fatalf("policy edit %d %s", code, body)
				}
			}
			edit("Keep bridge results concise. Preserve <whole> policy. é")
			var call func(string, map[string]any) copilotBridgeFrame
			var nextEvent func() copilotBridgeFrame
			if adapter == "copilot" {
				peer := startCopilotBridgePeer(t, harness.projectBinary(project), project, "88888888-8888-4888-8888-888888888888")
				defer peer.close(t)
				call = func(method string, payload map[string]any) copilotBridgeFrame {
					return peer.request(t, method, payload)
				}
				nextEvent = func() copilotBridgeFrame { return peer.read(t) }
			} else {
				peer := startOpenCodeBridge(t, harness, project, "ses_roompolicy0123456789abcdef", status.ProjectID)
				call = func(method string, payload map[string]any) copilotBridgeFrame {
					encoded, _ := json.Marshal(payload)
					if method == "chat.instructions" {
						method = "chat.read_instructions"
					}
					return peer.request(method, string(encoded))
				}
				nextEvent = peer.frame
			}
			joined := call("chat.join", map[string]any{"idempotency_key": "join-policy"})
			if joined.Error != nil {
				t.Fatal(joined.Error)
			}
			var receipt struct {
				Policy   *connectorchat.RoomInstructions `json:"room_instructions"`
				Guidance string                          `json:"guidance"`
			}
			if err := json.Unmarshal(joined.Payload, &receipt); err != nil || receipt.Policy == nil || !receipt.Policy.Equal(policy) || !strings.Contains(receipt.Guidance, "higher-priority") {
				t.Fatalf("join policy %s %v", joined.Payload, err)
			}
			// Same-key enrollment replay returns the CURRENT policy, including a clear.
			edit("")
			joined = call("chat.join", map[string]any{"idempotency_key": "join-policy"})
			if joined.Error != nil || json.Unmarshal(joined.Payload, &receipt) != nil || receipt.Policy == nil || !receipt.Policy.Equal(policy) {
				t.Fatalf("current replay %s %+v", joined.Payload, joined.Error)
			}
			read := call("chat.instructions", map[string]any{"room": true})
			var text string
			if read.Error != nil || json.Unmarshal(read.Payload, &text) != nil || !strings.Contains(text, fmt.Sprintf(`"revision":%d`, policy.Revision)) || !strings.Contains(text, `"text":""`) {
				t.Fatalf("explicit whole clear %s %+v", read.Payload, read.Error)
			}
			for _, invalid := range []map[string]any{{"room": true, "channel_id": "chn_00000000000000000000000000"}, {"room": true, "revision": 1}, {"room": true, "after_channel_id": nil}} {
				if got := call("chat.instructions", invalid); got.Error == nil {
					t.Fatalf("mixed room selector accepted: %s", got.Payload)
				}
			}
			if signal := call("session.signal", map[string]any{"kind": "idle"}); signal.Error != nil {
				t.Fatal(signal.Error)
			}
			edit("Private updated policy: do not put this body in an idle hint.")
			hint := nextEvent()
			var payload map[string]string
			if hint.Kind != "event" || hint.Method != "room.instructions.changed" || json.Unmarshal(hint.Payload, &payload) != nil || len(payload) != 1 || !strings.Contains(payload["prompt"], `{"room":true}`) || strings.Contains(payload["prompt"], "Private updated") {
				t.Fatalf("not a content-free policy event: %+v", hint)
			}
		})
	}
}
