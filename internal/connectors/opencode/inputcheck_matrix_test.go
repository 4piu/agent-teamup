package opencode

import (
	"encoding/json"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectortest"
)

// INPUTCHECK A-1 and A-2, route: the OpenCode bridge owner (a "chat.<tool>" call).
func TestInputCheckOpenCodeBridgeRoute(t *testing.T) {
	connectortest.RunMatrix(t, func(t *testing.T, cell connectortest.Cell) (string, int) {
		owner, fixture := newOwnerFixture(t, true)
		_, err := owner.dispatch(t.Context(), "chat."+cell.Tool, json.RawMessage(cell.Args))
		refusal := ""
		if err != nil {
			refusal = err.Error()
		}
		fixture.mu.Lock()
		defer fixture.mu.Unlock()
		return refusal, fixture.builds
	})
}
