package chat

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// AT-484 A-2: the excerpts and matched files of a whole page, from one
// statement, are what the per-message lookup gave, message by message.
func TestSearchExcerptsMatchThePerMessageLookup(t *testing.T) {
	room, send := searchFixture(t, 64)
	bodies := []string{
		"target at the start of a long message about nothing in particular at all",
		"a long lead in text before the target and a long tail after the target word ends, then still more words so the cut is real",
		"nothing here but a file name will match",
		"target and a file named target in both",
		"before\x00 target after",
		"@Alice mentions target in a mention span",
		"é target with accents, 日本語 target",
		"private " + string(rune(0xE000)) + " use marker then target in text and a file name",
	}
	var sent []Message
	for _, body := range bodies {
		sent = append(sent, send(body))
	}
	db := room.store.DB()
	attach := func(message Message, position int, name string) {
		t.Helper()
		if _, err := db.Exec(`INSERT INTO message_attachments(attachment_id,message_id,position,file_name,media_type,size_bytes,sha256,accepted_sequence) VALUES(?,?,?,?,?,?,?,?)`,
			mustGenerateID(t, "att"), message.ID, position, name, "text/plain", 3, make([]byte, 32), message.AcceptedSequence); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`UPDATE messages SET file_names = CASE WHEN file_names = '' THEN ? ELSE file_names || char(10) || ? END WHERE message_id = ?`, name, name, message.ID); err != nil {
			t.Fatal(err)
		}
	}
	attach(sent[2], 0, "target-report.txt")
	attach(sent[2], 1, "other.txt")
	attach(sent[7], 0, "the target file.txt")
	attach(sent[0], 0, "target "+string(rune(0xE000))+" private.txt")
	attach(sent[3], 0, "plain.txt")
	attach(sent[3], 1, "the target plan.txt")
	filters := []MessageFilter{
		{Text: "target", Limit: 100},
		{Text: "target", Limit: 100, ChannelID: room.boot.Global.ID},
		{Text: "target file", Limit: 100},
		{Text: `"target word"`, Limit: 100},
		{Text: "nomatchatall", Limit: 100},
	}
	sawFile, sawExcerpt := false, false
	for _, filter := range filters {
		page, err := room.repo.ListMessages(room.ctx, filter)
		if err != nil {
			t.Fatal(err)
		}
		expression, err := searchExpression(filter.Text)
		if err != nil {
			t.Fatal(err)
		}
		for _, message := range page.Messages {
			wantExcerpt, wantFiles, err := legacySearchExcerpt(context.Background(), db, expression, message.AcceptedSequence, message.ContentText,
				mentionRuneSpans(message.Mentions), 64, message.Attachments)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(message.SearchExcerpt, wantExcerpt) || !reflect.DeepEqual(message.SearchFiles, wantFiles) {
				t.Fatalf("%q, message %q:\n got %+v %+v\nwant %+v %+v", filter.Text, message.ContentText,
					message.SearchExcerpt, message.SearchFiles, wantExcerpt, wantFiles)
			}
			sawExcerpt = sawExcerpt || wantExcerpt != nil
			sawFile = sawFile || len(wantFiles) > 0
		}
	}
	if !sawExcerpt || !sawFile {
		t.Fatalf("fixture proves too little: excerpt %v, files %v", sawExcerpt, sawFile)
	}
}

// A message the search no longer matches has no excerpt and no files, as before.
func TestSearchExcerptsLeaveAnUnmatchedMessageBare(t *testing.T) {
	room, send := searchFixture(t, 64)
	message := send("plain words")
	messages := []Message{message}
	expression, _ := searchExpression("absent")
	if err := searchExcerpts(context.Background(), room.store.DB(), expression, messages, 64); err != nil {
		t.Fatal(err)
	}
	if messages[0].SearchExcerpt != nil || messages[0].SearchFiles != nil {
		t.Fatalf("unmatched message got %+v %+v", messages[0].SearchExcerpt, messages[0].SearchFiles)
	}
}

// A-1 (QP-1b): rows an involving page skips (messages in a channel being
// deleted) don't add statements, and the page is the same as without them.
func TestInvolvingPageCostIgnoresSkippedRows(t *testing.T) {
	count := func(skipped bool) (int, []string) {
		pr := newPageRoom(t, 20, false)
		db := pr.store.DB()
		doomed, err := pr.repo.CreateChannel(pr.ctx, pr.actor, "skipped-channel", "x", "")
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 60; i++ {
			result, err := pr.repo.SendMessage(pr.ctx, pr.actor, SendMessageRequest{IdempotencyKey: fmt.Sprintf("skipped-%d", i),
				ChannelID: doomed.Channel.ID, RecipientIDs: []string{pr.agents[0].Member.ID}, ContentFormat: "text/plain", ContentText: "skipped", Priority: "normal"})
			if err != nil {
				t.Fatal(err)
			}
			_ = result
		}
		if skipped {
			if _, err := db.Exec(`INSERT INTO channel_deletions(channel_id,started_at_us) VALUES(?,1)`, doomed.Channel.ID); err != nil {
				t.Fatal(err)
			}
		}
		counter := &countingQueryer{db: pr.tx(t)}
		limit := 20
		page, err := listMessages(context.Background(), counter, MessageFilter{Limit: limit, InvolvingMemberID: pr.agents[0].Member.ID,
			Viewer: EventViewer{MemberID: pr.boot.Human.ID, Kind: ViewerPerson}})
		if err != nil {
			t.Fatal(err)
		}
		if skipped {
			for _, message := range page.Messages {
				if strings.Contains(message.ContentText, "skipped") {
					t.Fatalf("a message in a deleted channel was listed")
				}
			}
			if len(page.Messages) != limit {
				t.Fatalf("page of %d, want a full page past the skipped rows", len(page.Messages))
			}
		}
		return len(counter.texts), counter.distinct()
	}
	plain, plainTexts := count(false)
	skipped, skippedTexts := count(true)
	if skipped > 12 || skipped != plain || !reflect.DeepEqual(plainTexts, skippedTexts) {
		t.Fatalf("statements: %d without skipped rows, %d with (texts equal %v), want equal and at most 12", plain, skipped, reflect.DeepEqual(plainTexts, skippedTexts))
	}
}

var _ = sql.ErrNoRows
