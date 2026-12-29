package localroom

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/settings"
)

func TestBookmarksStayOutOfAgentToolResults(t *testing.T) {
	ctx := context.Background()
	room, repository, _ := mailboxCoreClient(t)
	member := room.Attachment().MemberID
	channels, err := repository.ListChannels(ctx, chat.EventViewer{})
	if err != nil || len(channels) != 1 {
		t.Fatalf("channels: %v, %v", channels, err)
	}
	input := connectorchat.SendRequest{
		IdempotencyKey: "bookmark-tool-replay", ChannelID: channels[0].ID,
		RecipientMemberIDs: []string{member}, Text: "A message for the mailbox",
	}
	sent, err := room.Send(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	id := sent["message"].(map[string]any)["id"].(string)
	snapshot, err := room.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	presentation, err := connectorchat.MailboxPresentationFromSnapshot(member, snapshot, settings.Defaults(), func(text string) (int, error) {
		wire, err := json.Marshal(text)
		return len(wire), err
	})
	if err != nil {
		t.Fatal(err)
	}
	historyQuery, err := json.Marshal(map[string]any{"at_or_before_sequence": snapshot["through_sequence"]})
	if err != nil {
		t.Fatal(err)
	}
	read := func() [2]string {
		t.Helper()
		history, err := connectorchat.ExecuteMailboxHistoryTool(ctx, room, historyQuery, presentation)
		if err != nil || !strings.Contains(history.Text, id) {
			t.Fatalf("history: %+v, %v", history, err)
		}
		inbox, err := connectorchat.ExecuteMailboxEntryTool(ctx, room, "inbox", []byte(`{}`), presentation)
		if err != nil || !strings.Contains(inbox.Text, id) {
			t.Fatalf("inbox: %+v, %v", inbox, err)
		}
		return [2]string{history.Text, inbox.Text}
	}
	before := read()
	if _, err := repository.AddBookmark(ctx, chat.Actor{Role: "agent", MemberID: member}, id); err != nil {
		t.Fatal(err)
	}
	if after := read(); after != before {
		t.Fatalf("bookmark changed tool results:\nbefore: %q\n after: %q", before, after)
	}
	replayed, err := room.Send(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	for _, receipt := range []map[string]any{sent, replayed} {
		if _, exists := receipt["message"].(map[string]any)["bookmarked"]; exists {
			t.Fatalf("tool send leaked bookmark field: %#v", receipt)
		}
	}
}
