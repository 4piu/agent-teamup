package claude

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type ownDiagnosticRoom struct {
	*fakeRoom
	problems []string
}

func (r *ownDiagnosticRoom) RecentProblems() []string { return r.problems }

func TestClaudeOwnDeliveryStatusRecentProblems(t *testing.T) {
	for _, tc := range []struct {
		name      string
		lines     []string
		oversized bool
	}{
		{"recent and persistent", []string{"Seen warning", "2026-10-29T15:00:00Z newest", "2026-10-29T14:00:00Z older"}, false},
		{"whole oversized diagnostic", []string{strings.Repeat("é漢🙂", 10000)}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			room := &ownDiagnosticRoom{fakeRoom: byocRoom(), problems: tc.lines}
			connector, err := NewBYOCConnector(context.Background(), testSessionID, func(context.Context, string) (Room, error) { return room, nil })
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = connector.Close(context.Background()) })
			result, _, err := connector.status(context.Background(), &mcp.CallToolRequest{}, statusInput{})
			if err != nil {
				t.Fatal(err)
			}
			text := toolText(t, result)
			if !strings.Contains(text, "Recent problems:\n"+strings.Join(tc.lines, "\n")) {
				t.Fatalf("status omitted or changed diagnostics: %q", text)
			}
			if strings.HasPrefix(text, "[oversized result:") != tc.oversized {
				t.Fatalf("oversized marker=%v, want %v", strings.HasPrefix(text, "[oversized result:"), tc.oversized)
			}
			ordinary, _, err := connector.receiptResult(context.Background(), nil, room, map[string]any{"outcome": "sent"})
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(toolText(t, ordinary), "Recent problems:") {
				t.Fatal("diagnostics added to unrelated receipt")
			}
		})
	}
}
