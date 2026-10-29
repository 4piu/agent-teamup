package connectorchat

import (
	"context"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/settings"
)

type servingReactionRoom struct {
	reactionsRoom
	snapshot settings.Snapshot
}

func (r *servingReactionRoom) Reactions(ctx context.Context, id, emoji, cursor string, limit int) (map[string]any, error) {
	value, err := r.reactionsRoom.Reactions(ctx, id, emoji, cursor, limit)
	for _, item := range value["items"].([]any) {
		item.(map[string]any)["display_name"] = strings.Repeat("N", 120)
	}
	RecordOperationSettings(ctx, r.snapshot)
	return value, err
}

func TestReactionListingUsesServingBudget(t *testing.T) {
	chosen := settings.Defaults()
	chosen.MaxMessageBytes, chosen.MaxToolResultBytes, chosen.MaxMessageAttachments = 1024, 8192, 1
	chosen.LandMessageBytes = 512
	snapshot, _ := settings.NewSnapshot(chosen)
	room := &servingReactionRoom{reactionsRoom: reactionsRoom{reactors: 50}, snapshot: snapshot}
	ctx, served := WithOperationSettings(context.Background())
	p := reactionPresentation(65536)
	p.ResolveSettings = served.Settings
	result, err := ExecuteReactionTool(ctx, room, ToolReactions, []byte(`{"message_id":"msg_00000000000000000000000000","emoji":"👍"}`), p)
	if err != nil {
		t.Fatal(err)
	}
	if result.EncodedBytes > int(chosen.MaxToolResultBytes) || len(room.limits) < 2 {
		t.Fatalf("listing ignored serving budget: encoded=%d requests=%v", result.EncodedBytes, room.limits)
	}
}
