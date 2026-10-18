//go:build linux

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// These model-free fixtures drive the real MCP/extension bridges and real
// core as the agent, not as the operator used to assign its profile.
func TestFourHarnessCoordinatorRoomAdministrationBlackBox(t *testing.T) {
	for _, name := range []string{"codex", "claude", "copilot", "opencode"} {
		t.Run(name, func(t *testing.T) {
			harness := newRuntimeHarness(t)
			root := harness.newProject(t, "room-admin-"+name)
			harness.deferDown(t, root)
			harness.mustRun(t, root, "server", "up", "-d")
			selected, err := project.Discover(context.Background(), root)
			if err != nil {
				t.Fatal(err)
			}
			call := roomAdminHarness(t, harness, root, name, selected.Binding.ProjectID)
			status, failure := call("status", map[string]any{})
			if failure != "" {
				t.Fatal(failure)
			}
			var identity struct {
				MemberID   string `json:"member_id"`
				Attachment struct {
					MemberID string `json:"member_id"`
				} `json:"attachment"`
			}
			if err := json.Unmarshal([]byte(blackboxReceiptJSON(t, status)), &identity); err != nil {
				t.Fatalf("identity: %s %v", status, err)
			}
			if identity.MemberID == "" {
				identity.MemberID = identity.Attachment.MemberID
			}
			if identity.MemberID == "" {
				t.Fatalf("missing member identity: %s", status)
			}
			api := newExternalAPIClient(externalStatus(t, harness, root).SocketPath)
			operator, _ := externalOperator(t, api, true)
			defer api.request(t, http.MethodDelete, "/v1/session", "", operator, nil)
			roster, err := decodeLiveRoster([]byte(harness.mustRun(t, root, "chat", "members", "--json")), []byte(harness.mustRun(t, root, "chat", "channels", "--json")), true)
			if err != nil {
				t.Fatal(err)
			}
			workerInputs := map[string]map[string]any{
				"create_channel":     {"idempotency_key": "worker-create", "name": "worker-channel"},
				"update_channel":     {"channel_id": roster.globalID, "expected_revision": 1, "description": "worker-change"},
				"set_instruction":    {"channel_id": roster.globalID, "expected_revision": 0, "text": "worker instruction"},
				"set_channel_agents": {"channel_id": roster.globalID, "expected_revision": 1, "member_ids": []string{}},
				"archive_channel":    {"channel_id": roster.globalID, "expected_revision": 1},
			}
			for _, tool := range connectorchat.ChannelAdminTools {
				if _, failure := call(tool, workerInputs[tool]); !strings.Contains(failure, "forbidden") {
					t.Fatalf("worker %s must be forbidden: %s", tool, failure)
				}
			}
			code, body := api.request(t, http.MethodGet, "/v1/members/"+identity.MemberID, "", operator, nil)
			var member struct {
				Revision int64 `json:"revision"`
			}
			if code != http.StatusOK || json.Unmarshal(body, &member) != nil {
				t.Fatalf("member: %d %s", code, body)
			}
			code, body = api.request(t, http.MethodPut, "/v1/members/"+identity.MemberID+"/profile", fmt.Sprintf(`{"expected_revision":%d,"profile":"coordinator"}`, member.Revision), operator, nil)
			if code != http.StatusOK {
				t.Fatalf("promote: %d %s", code, body)
			}
			invoke := func(tool string, input map[string]any) map[string]any {
				t.Helper()
				text, failure := call(tool, input)
				if failure != "" {
					t.Fatalf("coordinator %s: %s", tool, failure)
				}
				var receipt map[string]any
				if err := json.Unmarshal([]byte(blackboxReceiptJSON(t, text)), &receipt); err != nil {
					t.Fatal(err)
				}
				if receipt["instructions"] != nil || receipt["text"] != nil || receipt["member_ids"] != nil || receipt["cohort_member_ids"] != nil {
					t.Fatalf("non-compact receipt: %s", text)
				}
				return receipt
			}
			create := map[string]any{"idempotency_key": "coordinator-create", "name": "Work <&>", "description": "coordination"}
			created := invoke("create_channel", create)
			id, _ := created["channel_id"].(string)
			if id == "" || created["channel_revision"] != float64(1) || created["result"] != "created" {
				t.Fatalf("create: %v", created)
			}
			replayed := invoke("create_channel", create)
			if replayed["channel_id"] != id || replayed["result"] != "replayed" {
				t.Fatalf("replay: %v", replayed)
			}
			if _, failure := call("update_channel", map[string]any{"channel_id": id, "expected_revision": 2, "description": "stale"}); !strings.Contains(failure, "revision_conflict") || !strings.Contains(failure, "room_snapshot") {
				t.Fatalf("stale channel conflict: %s", failure)
			}
			if _, failure := call("set_instruction", map[string]any{"channel_id": id, "expected_revision": 0}); failure == "" {
				t.Fatal("missing instruction accepted")
			}
			instruction := invoke("set_instruction", map[string]any{"channel_id": id, "expected_revision": 0, "text": strings.Repeat("<&> guidance ", 600)})
			if instruction["instruction_revision"] != float64(1) || instruction["result"] != "updated" {
				t.Fatalf("instruction: %v", instruction)
			}
			if _, failure := call("set_instruction", map[string]any{"channel_id": id, "expected_revision": 0, "text": "stale"}); !strings.Contains(failure, "revision_conflict") || !strings.Contains(failure, "read_instructions") {
				t.Fatalf("stale instruction conflict: %s", failure)
			}
			cohort := invoke("set_channel_agents", map[string]any{"channel_id": id, "expected_revision": 1, "member_ids": []string{identity.MemberID}})
			if cohort["channel_revision"] != float64(2) {
				t.Fatalf("cohort: %v", cohort)
			}
			updated := invoke("update_channel", map[string]any{"channel_id": id, "expected_revision": 2, "name": "Renamed <&>", "description": "new purpose"})
			if updated["channel_revision"] != float64(3) {
				t.Fatalf("update: %v", updated)
			}
			cleared := invoke("set_instruction", map[string]any{"channel_id": id, "expected_revision": 1, "text": ""})
			if cleared["instruction_revision"] != float64(2) || cleared["result"] != "cleared" {
				t.Fatalf("clear: %v", cleared)
			}
			archived := invoke("archive_channel", map[string]any{"channel_id": id, "expected_revision": 3})
			if archived["channel_revision"] != float64(4) || archived["result"] != "archived" {
				t.Fatalf("archive: %v", archived)
			}
			code, body = api.request(t, http.MethodGet, "/v1/channels/"+id, "", operator, nil)
			var stored struct {
				Name, Status string
				Revision     int64
			}
			if code != http.StatusOK || json.Unmarshal(body, &stored) != nil || stored.Status != "archived" || stored.Name != "Renamed <&>" || stored.Revision != 4 {
				t.Fatalf("stored channel: %d %s", code, body)
			}
		})
	}
}

type roomAdminHarnessCall func(string, map[string]any) (string, string)

func roomAdminHarness(t *testing.T, harness *runtimeHarness, root, name, roomID string) roomAdminHarnessCall {
	t.Helper()
	const subject = "123e4567-e89b-12d3-a456-426614174000"
	switch name {
	case "codex", "claude":
		var session *mcp.ClientSession
		if name == "codex" {
			writeCodexSessionMeta(t, harness, subject, `"exec"`)
			session = connectCodexMCPProcess(t, harness, root, "/bin/true")
			joinCodexMCP(t, session, subject, "room-admin-join")
		} else {
			command := harness.command(root, []string{"CLAUDE_CODE_SESSION_ID=" + subject, "CLAUDE_PROJECT_DIR=" + root, "TEAMUP_EXPECTED_ROOM_ID=" + roomID}, "connector", "claude", "mcp")
			session = connectCodexMCPCommand(t, command)
			claudeJoinSession(t, session, subject)
		}
		return func(tool string, args map[string]any) (string, string) {
			copy := make(map[string]any, len(args)+1)
			for key, value := range args {
				copy[key] = value
			}
			if name == "claude" {
				copy["session_id"] = subject
			}
			result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Meta: mcp.Meta{"threadId": subject}, Arguments: copy})
			if err != nil {
				return "", err.Error()
			}
			if result.IsError {
				return "", claudeToolText(result)
			}
			return externalMailboxMCPText(t, result), ""
		}
	case "copilot":
		peer := startCopilotBridgePeer(t, harness.projectBinary(root), root, subject)
		t.Cleanup(func() { peer.close(t) })
		peer.onboard(t)
		return func(tool string, args map[string]any) (string, string) {
			result := peer.request(t, "chat."+tool, args)
			if result.Error != nil {
				return "", result.Error.Code + ": " + result.Error.Message
			}
			var text string
			if err := json.Unmarshal(result.Payload, &text); err != nil {
				t.Fatal(err)
			}
			return text, ""
		}
	case "opencode":
		bridge := startOpenCodeBridge(t, harness, root, "ses_roomadmin0123456789abcdef", roomID)
		if joined, failure := bridge.call("chat.join", `{"idempotency_key":"room-admin-join"}`); failure != "" || joined["outcome"] != "joined_ready" {
			t.Fatalf("join: %v %s", joined, failure)
		}
		return func(tool string, args map[string]any) (string, string) {
			raw, _ := json.Marshal(args)
			return bridge.tool("chat."+tool, string(raw))
		}
	default:
		t.Fatalf("unknown harness %s", name)
		return nil
	}
}
