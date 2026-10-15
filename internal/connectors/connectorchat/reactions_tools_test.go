package connectorchat

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

type reactionAPIError struct{ code string }

func (e reactionAPIError) Error() string        { return "Teamup refused: " + e.code }
func (e reactionAPIError) APIErrorCode() string { return e.code }

// reactionsRoom serves a fixed list of reactors in pages of the requested
// size, recording each request's limit and cursor.
type reactionsRoom struct {
	reactors  int
	limits    []int
	cursors   []string
	reactErr  error
	listErr   error
	reactions int
}

func (room *reactionsRoom) React(context.Context, bool, string, string, string) (map[string]any, error) {
	room.reactions++
	if room.reactErr != nil {
		return nil, room.reactErr
	}
	return map[string]any{"changed": true, "reactions_sequence": 7}, nil
}

func (room *reactionsRoom) Reactions(_ context.Context, _, _ string, cursor string, limit int) (map[string]any, error) {
	room.limits, room.cursors = append(room.limits, limit), append(room.cursors, cursor)
	if room.listErr != nil {
		return nil, room.listErr
	}
	if limit == 0 {
		limit = 50
	}
	start := 0
	if cursor != "" {
		fmt.Sscanf(cursor, "after-%d", &start)
	}
	items := []any{}
	for index := start; index < room.reactors && len(items) < limit; index++ {
		items = append(items, map[string]any{"member_id": fmt.Sprintf("mem_%026d", index), "display_name": strings.Repeat("N", 40),
			"membership": "active", "created_at": "2026-10-15T01:00:00Z"})
	}
	var next any
	if start+len(items) < room.reactors {
		next = fmt.Sprintf("after-%d", start+len(items))
	}
	return map[string]any{"sequence": 3, "items": items, "next_cursor": next}, nil
}

func reactionPresentation(maximum int) MailboxPresentation {
	p := renderTestPresentation()
	p.MaxBytes = maximum
	return p
}

// A page above the budget is read again with a smaller limit, so the cursor
// presented continues exactly after the last reactor shown.
func TestReactionsListingReadsASmallerPageInsteadOfCuttingOne(t *testing.T) {
	room := &reactionsRoom{reactors: 30}
	input := []byte(`{"message_id":"msg_00000000000000000000000000","emoji":"👍"}`)
	result, err := ExecuteReactionTool(context.Background(), room, ToolReactions, input, reactionPresentation(1500))
	if err != nil {
		t.Fatal(err)
	}
	shown := strings.Count(result.Text, " = mem_")
	if result.EncodedBytes > 1500 || result.Oversized || shown == 0 || shown >= 30 || len(room.limits) != 2 || room.limits[0] != 0 || room.limits[1] != shown {
		t.Fatalf("shown %d, limits %v, result %+v", shown, room.limits, result)
	}
	if !strings.Contains(result.Text, fmt.Sprintf(`"cursor":"after-%d"`, shown)) {
		t.Fatalf("continuation does not follow the last shown reactor:\n%s", result.Text)
	}
	whole, err := ExecuteReactionTool(context.Background(), &reactionsRoom{reactors: 2}, ToolReactions, input, reactionPresentation(64<<10))
	if err != nil || !strings.HasSuffix(whole.Text, "No more reactions.") || strings.Count(whole.Text, " = mem_") != 2 {
		t.Fatalf("whole = %q, %v", whole.Text, err)
	}
}

func TestReactionToolsRefuseAndReportHonestly(t *testing.T) {
	ctx := context.Background()
	add := []byte(`{"message_id":"msg_00000000000000000000000000","emoji":"👍","idempotency_key":"k"}`)
	// Invalid input never reaches the room.
	room := &reactionsRoom{}
	for _, input := range []string{
		`{"message_id":"msg_00000000000000000000000000","emoji":"a","idempotency_key":"k"}`,
		`{"message_id":"msg_00000000000000000000000000","emoji":"❤","idempotency_key":"k"}`,
		`{"message_id":"nope","emoji":"👍","idempotency_key":"k"}`,
		`{"message_id":"msg_00000000000000000000000000","emoji":"👍"}`,
	} {
		if _, err := ExecuteReactionTool(ctx, room, ToolReactAdd, []byte(input), reactionPresentation(4096)); err == nil {
			t.Errorf("accepted %s", input)
		}
	}
	if room.reactions != 0 {
		t.Fatalf("invalid input reached the room %d times", room.reactions)
	}
	// No answer: outcome unknown, with the retry rule; a refusal keeps its code.
	lost := &reactionsRoom{reactErr: errors.New("connection reset")}
	if _, err := ExecuteReactionTool(ctx, lost, ToolReactAdd, add, reactionPresentation(4096)); err == nil || !strings.Contains(err.Error(), "outcome unknown") ||
		!strings.Contains(err.Error(), "same idempotency_key") {
		t.Fatalf("lost answer = %v", err)
	}
	refused := &reactionsRoom{reactErr: reactionAPIError{"channel_archived"}}
	if _, err := ExecuteReactionTool(ctx, refused, ToolReactAdd, add, reactionPresentation(4096)); !errors.As(err, &reactionAPIError{}) ||
		strings.Contains(err.Error(), "outcome unknown") {
		t.Fatalf("refusal = %v", err)
	}
	// A stale cursor says to restart.
	changed := &reactionsRoom{listErr: reactionAPIError{"reactions_changed"}}
	_, err := ExecuteReactionTool(ctx, changed, ToolReactions, []byte(`{"message_id":"msg_00000000000000000000000000","cursor":"after-1"}`), reactionPresentation(4096))
	if err == nil || !strings.Contains(err.Error(), "again without cursor") {
		t.Fatalf("changed = %v", err)
	}
}

func (room *reactionsRoom) SubmitQuestionBatch(context.Context, string, []QuestionAnswerInput, string) (map[string]any, error) {
	return nil, nil
}

func (room *reactionsRoom) WithdrawQuestionBatch(context.Context, string, string) (map[string]any, error) {
	return nil, nil
}

func (room *reactionsRoom) QuestionBatches(context.Context, QuestionBatchesRequest) (map[string]any, error) {
	return nil, nil
}
