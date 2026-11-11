package chat

import (
	"fmt"
	"slices"
	"testing"
)

// ATTACHSEARCH U-2: search finds messages by their files' names.
func TestSearchMatchesFileNames(t *testing.T) {
	room, _ := searchFixture(t, 512)
	count := 0
	send := func(text string, names ...string) Message {
		count++
		request := SendMessageRequest{IdempotencyKey: fmt.Sprintf("files-%d", count), ChannelID: room.boot.Global.ID,
			RecipientIDs: []string{room.boot.Human.ID}, ContentFormat: "text/markdown", ContentText: text, Priority: "normal"}
		for _, name := range names {
			request.Attachments = append(request.Attachments, stage(t, room, name, []byte(name)))
		}
		return mustSend(t, room, request).Message
	}
	q3 := send("budget", "Q3 report.pdf")
	cv := send("hello", "Résumé final.docx")
	notes := send("", "Q3 report.pdf", "notes.v2.tar.gz")
	paren := send("plain", "my file (1).txt")
	nopdf := send("budget only")
	both := send("report text", "a report.pdf", "x.bin", "report 2.txt")

	// Admission records the names in the message's own insert (U-3).
	for message, want := range map[string]string{q3.ID: "Q3 report.pdf", notes.ID: "Q3 report.pdf\nnotes.v2.tar.gz", nopdf.ID: ""} {
		var got string
		if err := room.store.DB().QueryRow(`SELECT file_names FROM messages WHERE message_id=?`, message).Scan(&got); err != nil || got != want {
			t.Fatalf("file_names of %s = %q, %v; want %q", message, got, err, want)
		}
	}
	latest := int64(1 << 40)
	find := func(q string) []Message {
		t.Helper()
		page, err := room.repo.ListMessages(room.ctx, MessageFilter{Text: q, AtOrBeforeSequence: &latest, Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		return page.Messages
	}
	ids := func(messages []Message) []string {
		var out []string
		for _, m := range messages {
			if m.SearchFiles == nil && m.SearchExcerpt != nil {
				t.Fatalf("%s: excerpt without search_files slice", m.ID)
			}
			out = append(out, m.ID)
		}
		return out
	}
	want := func(q string, expected ...Message) []Message {
		t.Helper()
		got := find(q)
		var wantIDs []string
		for _, m := range expected {
			wantIDs = append(wantIDs, m.ID)
		}
		// Same order as a text-only search: newest first from the cursor.
		slices.Sort(wantIDs)
		gotIDs := ids(got)
		sorted := slices.Clone(gotIDs)
		slices.Sort(sorted)
		if !slices.Equal(sorted, wantIDs) {
			t.Fatalf("%q found %v; want %v", q, gotIDs, wantIDs)
		}
		return got
	}
	want("report", q3, notes, both)
	want("pdf", q3, notes, both)
	want("report.pdf", q3, notes, both)
	want(`"q3 report"`, q3, notes)
	want("rep*", q3, notes, both)
	want("resume", cv)
	want("v2", notes)
	want("gz", notes)
	want("budget pdf", q3)
	want("nonexistentword")
	want(`"pdf notes"`, notes)
	want("file 1", paren)
	_ = nopdf

	// Ranges are code points of the name; the cross-name phrase is cut.
	for _, m := range find(`"pdf notes"`) {
		if len(m.SearchFiles) != 2 || m.SearchFiles[0].AttachmentID != m.Attachments[0].ID ||
			!slices.Equal(m.SearchFiles[0].Ranges, [][2]int{{10, 13}}) ||
			m.SearchFiles[1].AttachmentID != m.Attachments[1].ID || !slices.Equal(m.SearchFiles[1].Ranges, [][2]int{{0, 5}}) {
			t.Fatalf("cross-name phrase = %+v", m.SearchFiles)
		}
		if m.SearchExcerpt.Text != "" || len(m.SearchExcerpt.Ranges) != 0 || m.SearchExcerpt.CutBefore || m.SearchExcerpt.CutAfter {
			t.Fatalf("empty-text excerpt = %+v", m.SearchExcerpt)
		}
	}
	if got := find("resume"); len(got) != 1 || len(got[0].SearchFiles) != 1 || !slices.Equal(got[0].SearchFiles[0].Ranges, [][2]int{{0, 6}}) {
		t.Fatalf("resume = %+v", got)
	}
	if got := find("report.pdf"); true {
		for _, m := range got {
			if m.ID == q3.ID && (len(m.SearchFiles) != 1 || !slices.Equal(m.SearchFiles[0].Ranges, [][2]int{{3, 13}})) {
				t.Fatalf("report.pdf = %+v", m.SearchFiles)
			}
		}
	}
	// A text-only match has empty search_files; two of three files match.
	for _, m := range find("budget") {
		if m.ID == nopdf.ID && (m.SearchFiles == nil || len(m.SearchFiles) != 0) {
			t.Fatalf("text-only = %+v", m.SearchFiles)
		}
	}
	for _, m := range find("report") {
		if m.ID == both.ID {
			if len(m.SearchFiles) != 2 || m.SearchFiles[0].AttachmentID != m.Attachments[0].ID || m.SearchFiles[1].AttachmentID != m.Attachments[2].ID {
				t.Fatalf("two of three = %+v", m.SearchFiles)
			}
		}
	}
	// A removed file's name stays searchable.
	if _, err := room.repo.RemoveAttachment(room.ctx, room.actor, cv.Attachments[0].ID); err != nil {
		t.Fatal(err)
	}
	want("resume", cv)
	// One channel.
	page, err := room.repo.ListMessages(room.ctx, MessageFilter{Text: "gz", ChannelID: room.boot.Global.ID, AtOrBeforeSequence: &latest, Limit: 50})
	if err != nil || len(page.Messages) != 1 || page.Messages[0].ID != notes.ID {
		t.Fatalf("one channel = %+v %v", page.Messages, err)
	}
}
