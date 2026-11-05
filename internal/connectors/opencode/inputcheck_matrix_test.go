package opencode

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectortest"
	"github.com/4piu/agent-teamup/internal/settings"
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

// inputCheckPersistentRoom counts every call that reaches the room.
type inputCheckPersistentRoom struct {
	*persistentFakeRoom
	calls *atomic.Int32
}

func (r inputCheckPersistentRoom) EnsureConnected(ctx context.Context) error {
	r.calls.Add(1)
	return r.persistentFakeRoom.EnsureConnected(ctx)
}

func (r inputCheckPersistentRoom) PresentationSettings(ctx context.Context) (settings.Settings, error) {
	r.calls.Add(1)
	return r.persistentFakeRoom.PresentationSettings(ctx)
}

func (r inputCheckPersistentRoom) Send(ctx context.Context, request connectorchat.SendRequest) (map[string]any, error) {
	r.calls.Add(1)
	return r.persistentFakeRoom.Send(ctx, request)
}

func (r inputCheckPersistentRoom) Snapshot(ctx context.Context) (map[string]any, error) {
	r.calls.Add(1)
	return r.persistentFakeRoom.Snapshot(ctx)
}

// INPUTCHECK A-1 and A-2, route: the OpenCode managed MCP server. The room is
// attached before the call; reaching it is the first call into it.
func TestInputCheckOpenCodeManagedRoute(t *testing.T) {
	connectortest.RunMatrix(t, func(t *testing.T, cell connectortest.Cell) (string, int) {
		var calls atomic.Int32
		room := inputCheckPersistentRoom{newPersistentFakeRoom(connectorchat.Attachment{MemberID: "mem_test", NativeSubject: "ses_0123456789abcdefghijklmnop"}), &calls}
		refusal := connectortest.CallMCP(t, managedServer(room, t.TempDir()), nil, cell.Tool, cell.Args)
		reached := 0
		if calls.Load() > 0 {
			reached = 1
		}
		return refusal, reached
	})
}

// INPUTCHECK A-4, route: the OpenCode managed MCP server's published schemas.
func TestInputCheckOpenCodeSchemas(t *testing.T) {
	room := newPersistentFakeRoom(connectorchat.Attachment{MemberID: "mem_test", NativeSubject: "ses_0123456789abcdefghijklmnop"})
	connectortest.AssertInputSchemas(t, connectortest.ListTools(t, managedServer(room, t.TempDir()), nil))
}
