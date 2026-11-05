package claude

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectortest"
)

// INPUTCHECK A-1 and A-2, route: the Claude MCP server (BYOC; roomForTool takes the room).
func TestInputCheckClaudeMCPRoute(t *testing.T) {
	connectortest.RunMatrix(t, func(t *testing.T, cell connectortest.Cell) (string, int) {
		var taken atomic.Int32
		connector, err := NewBYOCConnector(context.Background(), testSessionID, func(context.Context, string) (Room, error) {
			taken.Add(1)
			return nil, connectortest.ErrRoomTaken
		})
		if err != nil {
			t.Fatal(err)
		}
		refusal := connectortest.CallMCP(t, connector.NewServer(), nil, cell.Tool, cell.Args)
		if strings.Contains(refusal, connectortest.ErrRoomTaken.Error()) {
			refusal = ""
		}
		return refusal, int(taken.Load())
	})
}

// INPUTCHECK A-4, route: the Claude MCP server's published schemas.
func TestInputCheckClaudeSchemas(t *testing.T) {
	connector, err := NewBYOCConnector(context.Background(), testSessionID, func(context.Context, string) (Room, error) { return nil, connectortest.ErrRoomTaken })
	if err != nil {
		t.Fatal(err)
	}
	connectortest.AssertInputSchemas(t, connectortest.ListTools(t, connector.NewServer(), nil))
}
