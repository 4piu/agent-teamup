package conversation

import (
	"context"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/history"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/turnlog"
)

type quotaSessionStore struct{ *fakeStore }

func (quotaSessionStore) ConversationSessions(context.Context, string) ([]string, error) {
	return []string{"new", "old"}, nil
}

func TestQuotaClearedCodexShowsSavedLogWithoutReadingOrResumingOldThread(t *testing.T) {
	reader := &quotaSessionReader{}
	source := quotaSessionStore{&fakeStore{binding: store.Binding{ID: "binding", AdapterID: "codex-app-server", NativeLocator: "new"}, records: []turnlog.Turn{{Seq: 1, TurnID: "old-activity", NativeSessionID: "old", State: turnlog.StateEnded, Trigger: turnlog.TriggerOnboarding}}}}
	service := Service{Store: source, Readers: map[string]history.Reader{"codex-app-server": reader}}
	first, err := service.Conversation(context.Background(), "binding", 10, "")
	if err != nil || first.NextCursor == nil {
		t.Fatalf("first=%+v error=%v", first, err)
	}
	old, err := service.Conversation(context.Background(), "binding", 10, *first.NextCursor)
	if err != nil || old.History.Unavailable == nil || old.History.Unavailable.Code != history.NotLoaded || len(old.Entries) != 1 || old.Entries[0].Turns[0].TurnID != "old-activity" {
		t.Fatalf("saved history=%+v error=%v", old, err)
	}
	if len(reader.seen) != 1 || reader.seen[0] != "new" {
		t.Fatalf("read old native thread: %v", reader.seen)
	}
}

type quotaSessionReader struct {
	fakeReader
	seen []string
}

func (r *quotaSessionReader) Page(_ context.Context, target history.Target, _ string, _ int, _ int) (history.Page, error) {
	r.seen = append(r.seen, target.NativeSessionID)
	return history.Page{Turns: []history.Turn{{Key: target.NativeSessionID, Items: []history.Item{}}}}, nil
}
func TestQuotaClearedConversationHistoryStillPagesOldNativeSession(t *testing.T) {
	reader := &quotaSessionReader{}
	source := quotaSessionStore{&fakeStore{binding: store.Binding{ID: "binding", AdapterID: "claude", NativeLocator: "new"}}}
	service := Service{Store: source, Readers: map[string]history.Reader{"claude": reader}}
	page, err := service.Conversation(context.Background(), "binding", 10, "")
	if err != nil || page.NextCursor == nil || len(page.Entries) != 1 || page.Entries[0].Native.Key != "new" {
		t.Fatalf("first=%+v err=%v", page, err)
	}
	page, err = service.Conversation(context.Background(), "binding", 10, *page.NextCursor)
	if err != nil || page.NextCursor != nil || len(page.Entries) != 1 || page.Entries[0].Native.Key != "old" {
		t.Fatalf("old=%+v err=%v", page, err)
	}
	if len(reader.seen) != 2 || reader.seen[0] != "new" || reader.seen[1] != "old" {
		t.Fatalf("read targets=%v", reader.seen)
	}
	invalid, _ := encodeCursor(conversationCursor{Kind: "conv"})
	if _, err := service.Conversation(context.Background(), "binding", 10, invalid); err != ErrInvalidCursor {
		t.Fatalf("unsupported cursor=%v", err)
	}
}
