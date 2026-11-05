package copilot

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectortest"
)

// INPUTCHECK A-1 and A-2, route: the Copilot bridge owner (a "chat.<tool>" call).
func TestInputCheckCopilotBridgeRoute(t *testing.T) {
	connectortest.RunMatrix(t, func(t *testing.T, cell connectortest.Cell) (string, int) {
		o := ownerFixture(t)
		var taken atomic.Int32
		o.factory = func(context.Context, context.Context) (*copilotRoom, error) {
			taken.Add(1)
			return nil, connectortest.ErrRoomTaken
		}
		_, err := o.dispatch(t.Context(), "chat."+cell.Tool, json.RawMessage(cell.Args))
		refusal := ""
		if err != nil && err.Error() != connectortest.ErrRoomTaken.Error() {
			refusal = err.Error()
		}
		return refusal, int(taken.Load())
	})
}

// INPUTCHECK A-1 and A-2, route: the Copilot managed MCP server.
func TestInputCheckCopilotManagedRoute(t *testing.T) {
	connectortest.RunMatrix(t, func(t *testing.T, cell connectortest.Cell) (string, int) {
		var taken atomic.Int32
		server := managedServerWithRoom(func(context.Context) (*copilotRoom, error) {
			taken.Add(1)
			return nil, connectortest.ErrRoomTaken
		})
		refusal := connectortest.CallMCP(t, server, nil, cell.Tool, cell.Args)
		if containsRoomTaken(refusal) {
			refusal = ""
		}
		return refusal, int(taken.Load())
	})
}

func containsRoomTaken(text string) bool {
	return strings.Contains(text, connectortest.ErrRoomTaken.Error())
}

// INPUTCHECK A-4, route: the Copilot managed MCP server's published schemas.
func TestInputCheckCopilotSchemas(t *testing.T) {
	server := managedServerWithRoom(func(context.Context) (*copilotRoom, error) { return nil, connectortest.ErrRoomTaken })
	connectortest.AssertInputSchemas(t, connectortest.ListTools(t, server, nil))
}
