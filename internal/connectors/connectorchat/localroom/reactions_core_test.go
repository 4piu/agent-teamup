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

const (
	coreThumbsUp = "\U0001F44D"
	coreCheck    = "\u2705"
)

// The reaction tools against the actual core. A reactor missing from the
// presentation snapshot, dismissed or joined after it, shows as "unlisted
// member" in a message's line; the reactions tool names them with their
// membership.
func TestReactionToolsAgainstCore(t *testing.T) {
	ctx := context.Background()
	room, repository, _, join := mailboxCoreRooms(t)
	channels, err := repository.ListChannels(ctx, chat.EventViewer{})
	if err != nil {
		t.Fatal(err)
	}
	sent, err := room.Send(ctx, connectorchat.SendRequest{IdempotencyKey: "react-target", ChannelID: channels[0].ID,
		RecipientMemberIDs: []string{room.Attachment().MemberID}, Text: "React to this."})
	if err != nil {
		t.Fatal(err)
	}
	messageID := sent["message"].(map[string]any)["id"].(string)
	run := func(on *Room, method, input string, p connectorchat.MailboxPresentation) string {
		t.Helper()
		result, err := connectorchat.ExecuteRenderedTool(ctx, on, method, []byte(input), p)
		if err != nil {
			t.Fatalf("%s %s: %v", method, input, err)
		}
		return result.Text
	}
	presentationFor := func(on *Room) connectorchat.MailboxPresentation {
		t.Helper()
		snapshot, err := on.Snapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		p, err := connectorchat.MailboxPresentationFromSnapshot(on.Attachment().MemberID, snapshot, settings.Defaults(), func(text string) (int, error) {
			frame, err := json.Marshal(map[string]string{"text": text})
			return len(frame), err
		})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}

	// A reactor who is dismissed before the snapshot is taken.
	leaving := join("223e4567-e89b-12d3-a456-426614174000")
	add := `{"message_id":"` + messageID + `","emoji":"` + coreThumbsUp + `","idempotency_key":"leaving-add"}`
	if text := run(leaving, connectorchat.ToolReactAdd, add, presentationFor(leaving)); text != "Reacted "+coreThumbsUp+" to "+messageID+" (added)" {
		t.Fatalf("add = %q", text)
	}
	operator, err := repository.IssueOperatorSession(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	member, err := repository.GetMember(ctx, leaving.Attachment().MemberID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repository.DismissMember(ctx, chat.ActorFromSession(operator.Session), chat.DismissRequest{MemberID: member.ID,
		ExpectedRevision: member.Revision, Confirm: true, IdempotencyKey: "dismiss-reactor"}); err != nil {
		t.Fatal(err)
	}
	p := presentationFor(room)
	// A reactor who joins after the snapshot was taken.
	late := join("323e4567-e89b-12d3-a456-426614174000")
	lateAdd := `{"message_id":"` + messageID + `","emoji":"` + coreCheck + `","idempotency_key":"late-add"}`
	run(late, connectorchat.ToolReactAdd, lateAdd, presentationFor(late))
	// The room's own reaction, with a replay and a no-op.
	mine := `{"message_id":"` + messageID + `","emoji":"` + coreCheck + `","idempotency_key":"mine-add"}`
	run(room, connectorchat.ToolReactAdd, mine, p)
	if text := run(room, connectorchat.ToolReactAdd, mine, p); !strings.HasSuffix(text, "(added)") {
		t.Fatalf("replay = %q", text)
	}
	again := `{"message_id":"` + messageID + `","emoji":"` + coreCheck + `","idempotency_key":"mine-again"}`
	if text := run(room, connectorchat.ToolReactAdd, again, p); !strings.HasSuffix(text, "(already there)") {
		t.Fatalf("no-op add = %q", text)
	}

	message := run(room, "message", `{"id":"`+messageID+`"}`, p)
	self, err := repository.GetMember(ctx, room.Attachment().MemberID)
	if err != nil {
		t.Fatal(err)
	}
	line := "Reactions: " + coreThumbsUp + " 1 (unlisted member) · " + coreCheck + " 2 (unlisted member, " + self.DisplayName + ")\n"
	if !strings.Contains(message, line) || strings.Contains(message, leaving.Attachment().MemberID) || strings.Contains(message, late.Attachment().MemberID) {
		t.Fatalf("message, want line %q:\n%s", line, message)
	}

	listing := run(room, connectorchat.ToolReactions, `{"message_id":"`+messageID+`","emoji":"`+coreThumbsUp+`"}`, p)
	if !strings.Contains(listing, member.DisplayName+" (dismissed) = "+member.ID) || !strings.HasSuffix(listing, "No more reactions.") {
		t.Fatalf("dismissed reactor listing:\n%s", listing)
	}
	lateMember, err := repository.GetMember(ctx, late.Attachment().MemberID)
	if err != nil {
		t.Fatal(err)
	}
	listing = run(room, connectorchat.ToolReactions, `{"message_id":"`+messageID+`","emoji":"`+coreCheck+`"}`, p)
	if !strings.Contains(listing, lateMember.DisplayName+" = "+lateMember.ID) || strings.Contains(listing, "(dismissed)") {
		t.Fatalf("late reactor listing:\n%s", listing)
	}

	removed := `{"message_id":"` + messageID + `","emoji":"` + coreCheck + `","idempotency_key":"mine-remove"}`
	if text := run(room, connectorchat.ToolReactRemove, removed, p); text != "Removed "+coreCheck+" from "+messageID+" (removed)" {
		t.Fatalf("remove = %q", text)
	}
	if _, err := connectorchat.ExecuteRenderedTool(ctx, room, connectorchat.ToolReactAdd,
		[]byte(`{"message_id":"`+messageID+`","emoji":"\u2764","idempotency_key":"bad"}`), p); err == nil {
		t.Fatal("an unqualified heart was accepted")
	}
}
