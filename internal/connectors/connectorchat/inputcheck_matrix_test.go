package connectorchat

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectortest"
)

// INPUTCHECK A-1 and A-2, route: the one-call CLI (RunOneCall).
func TestInputCheckOneCallRoute(t *testing.T) {
	connectortest.RunMatrix(t, func(t *testing.T, cell connectortest.Cell) (string, int) {
		acquired := 0
		factory := func(context.Context) (ToolRoom, error) {
			acquired++
			return nil, connectortest.ErrRoomTaken
		}
		var out bytes.Buffer
		err := RunOneCall(context.Background(), strings.NewReader(cell.Args), &out, cell.Tool, factory)
		refusal := ""
		if err != nil && err != connectortest.ErrRoomTaken {
			refusal = err.Error()
		}
		return refusal, acquired
	})
}
