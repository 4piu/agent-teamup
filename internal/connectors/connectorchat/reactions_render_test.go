package connectorchat

import (
	"reflect"
	"strings"
	"testing"
)

func reactionItem(emoji string, count int, members ...string) map[string]any {
	ids := []any{}
	for _, id := range members {
		ids = append(ids, id)
	}
	return map[string]any{"emoji": emoji, "count": count, "reacted_by_caller": false, "member_ids": ids, "more_members": count - len(members)}
}

func withReactions(message map[string]any, moreEmoji int, items ...map[string]any) map[string]any {
	list := []any{}
	for _, item := range items {
		list = append(list, item)
	}
	message["reactions"] = map[string]any{"sequence": 9, "items": list, "more_emoji": moreEmoji, "next_cursor": nil}
	return message
}

// One line, after attachments and before read state, in wire order, with at
// most three names per emoji and no member IDs.
func TestRenderReactionsLine(t *testing.T) {
	message := withReactions(renderTestMessage("msg_r", 10, "chn_a", "2026-10-11T00:00:00Z", "body"), 0,
		reactionItem("\U0001F44D", 4, "mem_other", "mem_sender", "mem_self"),
		reactionItem("✅", 1, "mem_gone"))
	message["attachments"] = []any{map[string]any{"id": "att_1", "file_name": "a.txt", "media_type": "text/plain", "size_bytes": 3}}
	result, err := RenderMailboxPage(MailboxPage{Messages: []map[string]any{message}}, MailboxRequest{}, renderTestPresentation())
	if err != nil {
		t.Fatal(err)
	}
	line := "Reactions: \U0001F44D 4 (Other, Sender, Me, +1) · ✅ 1 (unlisted member)\n"
	attachment := strings.Index(result.Text, "[attachment att_1")
	reactions := strings.Index(result.Text, line)
	read := strings.Index(result.Text, "Read: Other.")
	if attachment < 0 || reactions < attachment || read < reactions {
		t.Fatalf("reactions line missing or out of place:\n%s", result.Text)
	}
	if strings.Contains(line, "mem_") || strings.Contains(result.Text, "mem_gone") {
		t.Fatalf("a reactor ID reached the text:\n%s", result.Text)
	}
	// Without reactions the rendering is exactly as before.
	plain, err := RenderMailboxPage(MailboxPage{Messages: []map[string]any{renderTestMessage("msg_r", 10, "chn_a", "2026-10-11T00:00:00Z", "body")}},
		MailboxRequest{}, renderTestPresentation())
	if err != nil || strings.Contains(plain.Text, "Reactions:") {
		t.Fatalf("plain = %q, %v", plain.Text, err)
	}
}

// The body comes first and is never cut for reactions; the line takes only
// what is left and shrinks through its three forms, then disappears.
func TestRenderReactionsShrinkWithinTheLeftoverBudget(t *testing.T) {
	items := []map[string]any{
		reactionItem("\U0001F44D", 1, "mem_other"), reactionItem("✅", 1, "mem_other"), reactionItem("\U0001F440", 1, "mem_other"),
	}
	build := func() MailboxPage {
		return MailboxPage{Messages: []map[string]any{withReactions(renderTestMessage("msg_r", 10, "chn_a", "2026-10-11T00:00:00Z", strings.Repeat("x", 400)), 2, items...)}}
	}
	p := renderTestPresentation()
	p.ExcerptBytes = 1 << 20
	bare, err := RenderMailboxPage(MailboxPage{Messages: []map[string]any{renderTestMessage("msg_r", 10, "chn_a", "2026-10-11T00:00:00Z", strings.Repeat("x", 400))}}, MailboxRequest{}, p)
	if err != nil {
		t.Fatal(err)
	}
	full, err := RenderMailboxPage(build(), MailboxRequest{}, p)
	if err != nil {
		t.Fatal(err)
	}
	wantFull := "Reactions: \U0001F44D 1 (Other) · ✅ 1 (Other) · \U0001F440 1 (Other) · +2 more emoji (reactions tool)\n"
	if !strings.Contains(full.Text, wantFull) {
		t.Fatalf("full line missing:\n%s", full.Text)
	}
	extra := full.EncodedBytes - bare.EncodedBytes
	for _, test := range []struct {
		name   string
		budget int
		valid  func(line string) bool
	}{
		{"prefix of entries", bare.EncodedBytes + extra - 20, func(line string) bool {
			return line != wantFull && strings.HasPrefix(line, "Reactions: \U0001F44D 1 (Other) · ") && strings.HasSuffix(line, " more emoji (reactions tool)\n")
		}},
		{"count only", bare.EncodedBytes + 60, func(line string) bool { return line == "Reactions: 5 emoji (reactions tool)\n" }},
		{"nothing", bare.EncodedBytes + 5, func(line string) bool { return line == "" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			p.MaxBytes = test.budget
			result, err := RenderMailboxPage(build(), MailboxRequest{}, p)
			if err != nil {
				t.Fatal(err)
			}
			if result.EncodedBytes > p.MaxBytes || result.Oversized || !reflect.DeepEqual(result.PresentedIDs, []string{"msg_r"}) {
				t.Fatalf("result = %+v", result)
			}
			if !strings.Contains(result.Text, strings.Repeat("x", 400)+"\n") {
				t.Fatalf("body was cut:\n%s", result.Text)
			}
			line := ""
			for _, candidate := range strings.SplitAfter(result.Text, "\n") {
				if strings.HasPrefix(candidate, "Reactions:") {
					line = candidate
				}
			}
			if !test.valid(line) {
				t.Fatalf("line = %q", line)
			}
		})
	}
}

// Reactions never change which messages a page presents.
func TestRenderReactionsNeverWithholdMessages(t *testing.T) {
	page := func(reacted bool) MailboxPage {
		first := renderTestMessage("msg_a", 10, "chn_a", "2026-10-11T00:00:00Z", strings.Repeat("a", 200))
		second := renderTestMessage("msg_b", 11, "chn_a", "2026-10-11T00:01:00Z", strings.Repeat("b", 200))
		if reacted {
			withReactions(first, 0, reactionItem("\U0001F44D", 1, "mem_other"))
		}
		return MailboxPage{Messages: []map[string]any{first, second}}
	}
	p := renderTestPresentation()
	plain, err := RenderMailboxPage(page(false), MailboxRequest{}, p)
	if err != nil {
		t.Fatal(err)
	}
	p.MaxBytes = plain.EncodedBytes // exactly the page without reactions
	reacted, err := RenderMailboxPage(page(true), MailboxRequest{}, p)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(reacted.PresentedIDs, []string{"msg_a", "msg_b"}) || reacted.Text != plain.Text {
		t.Fatalf("reactions changed the page:\n%s", reacted.Text)
	}
	history, err := RenderHistoryPage(HistoryPage{Messages: page(true).Messages}, HistoryRequest{Limit: 2}, renderTestPresentation())
	if err != nil || !strings.Contains(history.Text, "Reactions: \U0001F44D 1 (Other)\n") {
		t.Fatalf("history = %q, %v", history.Text, err)
	}
}

// A reactor missing from the snapshot never shows an ID, even when the result
// labels them elsewhere by ID: as the sender, a recipient or a reader.
func TestRenderReactionsNeverNameAnUnlistedLabelledMember(t *testing.T) {
	for name, place := range map[string]func(map[string]any){
		"sender":    func(message map[string]any) { message["sender_member_id"] = "mem_gone" },
		"recipient": func(message map[string]any) { message["recipient_member_ids"] = []string{"mem_gone", "mem_self"} },
		"reader": func(message map[string]any) {
			message["read_state"] = []any{map[string]any{"member_id": "mem_gone", "state": "acknowledged"}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			message := withReactions(renderTestMessage("msg_r", 10, "chn_a", "2026-10-11T00:00:00Z", "body"), 0,
				reactionItem("\U0001F44D", 1, "mem_gone"))
			place(message)
			result, err := RenderMailboxPage(MailboxPage{Messages: []map[string]any{message}}, MailboxRequest{}, renderTestPresentation())
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(result.Text, "Reactions: \U0001F44D 1 (unlisted member)\n") {
				t.Fatalf("labelled unlisted reactor:\n%s", result.Text)
			}
		})
	}
}
