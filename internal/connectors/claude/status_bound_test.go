package claude

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// hungRoom never answers a snapshot until the caller gives up.
type hungRoom struct{ *fakeRoom }

func (hungRoom) Snapshot(ctx context.Context) (map[string]any, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// STATUSBOUND B-1, B-2, B-3: a status call whose room read never answers
// answers the unreachable error at the bound, and the next call works.
func TestStatusAnswersWhenTheRoomStopsAnswering(t *testing.T) {
	oldReads := connectorchat.StatusReadBudget
	connectorchat.StatusReadBudget = 200 * time.Millisecond
	t.Cleanup(func() { connectorchat.StatusReadBudget = oldReads })
	room := hungRoom{byocRoom()}
	connector, err := NewBYOCConnector(context.Background(), testSessionID, func(context.Context, string) (Room, error) { return room, nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connector.Close(context.Background()) })
	start := time.Now()
	result, _, err := connector.status(context.Background(), &mcp.CallToolRequest{}, statusInput{})
	if err != nil || result == nil || !result.IsError || len(result.Content) != 1 || !strings.Contains(result.Content[0].(*mcp.TextContent).Text, "The room isn't reachable right now. Try again.") {
		t.Fatalf("status = %+v, %v", result, err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("status took %v", elapsed)
	}
	// The expired call changed nothing: the same connector answers once the room does.
	healthy := byocRoom()
	connector.mu.Lock()
	connector.room = healthy
	connector.mu.Unlock()
	if result, _, err := connector.status(context.Background(), &mcp.CallToolRequest{}, statusInput{}); err != nil || result.IsError {
		t.Fatalf("status after recovery = %+v, %v", result, err)
	}
}
