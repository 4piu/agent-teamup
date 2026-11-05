package codex

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/connectors/connectortest"
	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// inputCheckRoom counts the calls that reach the room for the tools the matrix runs.
type inputCheckRoom struct {
	*fakeRoom
	reached *atomic.Int32
}

func (r inputCheckRoom) RoomAdmin(ctx context.Context, call connectorchat.RoomAdminCall) (connectorchat.RoomAdminResponse, error) {
	r.reached.Add(1)
	return r.fakeRoom.RoomAdmin(ctx, call)
}

func (r inputCheckRoom) send(ctx context.Context, request sendRequest) (map[string]any, error) {
	r.reached.Add(1)
	return r.fakeRoom.send(ctx, request)
}

// INPUTCHECK A-1 and A-2, route: the Codex MCP connector (the managed profile
// shares these handlers; the managed gate needs a real room policy, which a
// counting fake does not provide). A tool that attaches on demand is counted by
// the room factory; send and the room-administration tools run on a bound thread
// and are counted by the call that reaches the room.
func TestInputCheckCodexConnectorRoute(t *testing.T) {
	meta := mcp.Meta{"threadId": testThreadID}
	connectortest.RunMatrix(t, func(t *testing.T, cell connectortest.Cell) (string, int) {
		var taken, reached atomic.Int32
		room := inputCheckRoom{&fakeRoom{attachment: Attachment{MemberID: "mem_test", NativeSubject: testThreadID}}, &reached}
		connector := newConnector(context.Background(), func(context.Context, string) (Room, error) {
			taken.Add(1)
			return room, nil
		})
		connector.settings = func(context.Context) (settings.Settings, error) { return settings.Defaults(), nil }
		server := connector.NewServer()
		t.Cleanup(func() { _ = connector.Close(context.Background()) })
		if cell.Tool == "send" || cell.Tool == "worker_history" {
			if refusal := connectortest.CallMCP(t, server, meta, "attach", `{"native_subject":"`+testThreadID+`","source":"startup"}`); refusal != "" {
				t.Fatalf("fixture precondition: the thread attaches: %s", refusal)
			}
			taken.Store(0)
		}
		refusal := connectortest.CallMCP(t, server, meta, cell.Tool, cell.Args)
		if strings.Contains(refusal, connectortest.ErrRoomTaken.Error()) {
			refusal = ""
		}
		return refusal, int(taken.Load() + reached.Load())
	})
}

// INPUTCHECK A-1 and A-2, route: the Codex router (BYOC; the room is taken by begin).
func TestInputCheckCodexRouterRoute(t *testing.T) {
	meta := mcp.Meta{threadIDMetaKey: testThreadID}
	connectortest.RunMatrix(t, func(t *testing.T, cell connectortest.Cell) (string, int) {
		var taken atomic.Int32
		router := newBYOCRouter(context.Background(), nil, func(context.Context, context.Context, string) (pushRoom, error) {
			taken.Add(1)
			return nil, connectortest.ErrRoomTaken
		}, func(context.Context, string, string) (localroom.JoinResult, error) {
			return localroom.JoinResult{}, connectortest.ErrRoomTaken
		})
		routerTestCleanup(t, router)
		refusal := connectortest.CallMCP(t, router.NewServer(), meta, cell.Tool, cell.Args)
		if strings.Contains(refusal, connectortest.ErrRoomTaken.Error()) {
			refusal = ""
		}
		return refusal, int(taken.Load())
	})
}

// INPUTCHECK A-4, routes: the Codex connector's and the Codex router's published schemas.
func TestInputCheckCodexSchemas(t *testing.T) {
	connector := newConnector(context.Background(), func(context.Context, string) (Room, error) { return nil, connectortest.ErrRoomTaken })
	t.Cleanup(func() { _ = connector.Close(context.Background()) })
	t.Run("connector", func(t *testing.T) {
		connectortest.AssertInputSchemas(t, connectortest.ListTools(t, connector.NewServer(), nil))
	})
	t.Run("router", func(t *testing.T) {
		router := newBYOCRouter(context.Background(), nil, func(context.Context, context.Context, string) (pushRoom, error) {
			return nil, connectortest.ErrRoomTaken
		}, func(context.Context, string, string) (localroom.JoinResult, error) {
			return localroom.JoinResult{}, connectortest.ErrRoomTaken
		})
		routerTestCleanup(t, router)
		connectortest.AssertInputSchemas(t, connectortest.ListTools(t, router.NewServer(), nil))
	})
}
