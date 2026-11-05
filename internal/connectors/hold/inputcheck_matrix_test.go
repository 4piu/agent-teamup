package hold

import (
	"encoding/json"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectortest"
)

// INPUTCHECK A-1 and A-2, route: the hold's BYOC tool path.
func TestInputCheckHoldRoute(t *testing.T) {
	connectortest.RunMatrix(t, func(t *testing.T, cell connectortest.Cell) (string, int) {
		owner, fixture := newHoldFixture(t, true, true)
		// The frame loop sends rendered tools to mailboxTool and the rest to toolResult.
		var err error
		if connectorchat.RenderedToolMethod(cell.Tool) {
			_, err = owner.mailboxTool(t.Context(), 1, cell.Tool, json.RawMessage(cell.Args), nil)
		} else {
			_, err = owner.toolResult(t.Context(), 1, cell.Tool, json.RawMessage(cell.Args), nil)
		}
		refusal := ""
		if err != nil {
			refusal = err.Error()
		}
		return refusal, fixture.buildCount()
	})
}
