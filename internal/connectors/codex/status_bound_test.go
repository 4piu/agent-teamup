package codex

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// hungPresentationRoom never answers the presentation-settings read until the
// caller gives up.
type hungPresentationRoom struct{ *routerTestRoom }

func (hungPresentationRoom) PresentationSettings(ctx context.Context) (settings.Settings, error) {
	<-ctx.Done()
	return settings.Settings{}, ctx.Err()
}

// STATUSBOUND B-1, B-2: a status call whose room read never answers answers
// the unreachable error at the bound, on both Codex entry points.
func TestStatusAnswersWhenTheRoomStopsAnswering(t *testing.T) {
	oldReads := connectorchat.StatusReadBudget
	connectorchat.StatusReadBudget = 200 * time.Millisecond
	t.Cleanup(func() { connectorchat.StatusReadBudget = oldReads })
	check := func(t *testing.T, call func() (*mcp.CallToolResult, error)) {
		t.Helper()
		start := time.Now()
		result, err := call()
		if err != nil || result == nil || !result.IsError || !strings.Contains(codexMailboxText(t, result), "The room isn't reachable right now. Try again.") {
			t.Fatalf("status = %+v, %v", result, err)
		}
		if elapsed := time.Since(start); elapsed > 3*time.Second {
			t.Fatalf("status took %v", elapsed)
		}
	}
	t.Run("managed connector", func(t *testing.T) {
		room := hungPresentationRoom{newRouterTestRoom(testThreadID)}
		connector := newConnector(context.Background(), func(context.Context, string) (Room, error) { return room, nil })
		t.Cleanup(func() { _ = connector.Close(context.Background()) })
		check(t, func() (*mcp.CallToolResult, error) {
			result, _, err := connector.status(context.Background(), routerRequest(testThreadID), statusInput{})
			return result, err
		})
	})
	t.Run("person-run router", func(t *testing.T) {
		room := hungPresentationRoom{newRouterTestRoom(testThreadID)}
		router := newBYOCRouter(context.Background(), nil, func(context.Context, context.Context, string) (pushRoom, error) { return room, nil }, nil)
		routerTestCleanup(t, router)
		check(t, func() (*mcp.CallToolResult, error) {
			result, _, err := router.status(context.Background(), routerRequest(testThreadID), statusInput{})
			return result, err
		})
	})
}
