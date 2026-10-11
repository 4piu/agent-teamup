package connectorchat

import (
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/messagewire"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestAdmissionMCPWrapperDeclarationBoundsActualSDKWrapper(t *testing.T) {
	request := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Meta: mcp.Meta{mcp.MetaKeyProtocolVersion: "2026-07-28"}}}
	actual, err := MailboxMCPTextSizer(request, mcp.Implementation{Name: "teamup-copilot-managed", Version: "1"})("")
	if err != nil {
		t.Fatal(err)
	}
	if declared := messagewire.MCPEmptyTextResultBytes(); declared < actual {
		t.Fatalf("MCP wrapper declaration = %d bytes, actual SDK wrapper = %d", declared, actual)
	}
}

func TestAdmissionReceiptBoundIncludesActualMCPEncoding(t *testing.T) {
	for _, text := range []string{strings.Repeat("<&>", 3000), strings.Repeat("\"\\\x01é\u2028\u2029", 500)} {
		message := messagewire.Message{ID: "msg_" + strings.Repeat("0", 26), Content: messagewire.Content{Format: "text/plain", Text: text}, RecipientMemberIDs: []string{}, ReadState: []messagewire.ReadState{}}
		key := strings.Repeat("k", 128)
		bound, err := messagewire.SendReceiptBytes(message, key)
		if err != nil {
			t.Fatal(err)
		}
		for _, implementation := range []string{"teamup-codex", "teamup-claude", "teamup-copilot-managed", "teamup-cursor-managed", "teamup-amp-managed", "teamup-pi-managed"} {
			for _, version := range []string{"2025-11-25", "2026-07-28"} {
				request := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Meta: mcp.Meta{mcp.MetaKeyProtocolVersion: version}}}
				p := MailboxPresentation{MaxBytes: int(bound), EncodedSize: MailboxMCPTextSizer(request, mcp.Implementation{Name: implementation, Version: "1"})}
				result, err := RenderMailboxReceipt(map[string]any{"message": message, "idempotency_replayed": false, "idempotency_key": key, "push": false, "access": "pull_only", "presence_scope": "latest_verified_call"}, p)
				if err != nil || result.Oversized {
					t.Fatalf("%s %s bound=%d result=%+v err=%v", implementation, version, bound, result, err)
				}
			}
		}
	}
}
