package connectorchat

import (
	"strings"
	"testing"
)

// The server owns the set of priorities. A connector never judges a value:
// an unknown one reaches the server unchanged and the server refuses it.
func TestEncodeSendAndHistoryForwardAnyPriorityUnchanged(t *testing.T) {
	for _, priority := range []string{"priority", "critical", "URGENT", "x y"} {
		body, _, err := EncodeSend(SendRequest{
			IdempotencyKey: "send_1", ChannelID: "chn_example", RecipientMemberIDs: []string{"mem_example"},
			Text: "hello", Priority: priority,
		})
		if err != nil || !strings.Contains(string(body), `"priority":"`+priority+`"`) {
			t.Fatalf("priority %q: body=%s err=%v", priority, body, err)
		}
		watermark := int64(7)
		query, err := HistoryQuery(HistoryRequest{Priority: priority}, &watermark)
		if err != nil || !strings.Contains(query, "priority=") {
			t.Fatalf("history priority %q: query=%q err=%v", priority, query, err)
		}
	}
}

// Any priority string from the server renders as given and never fails the
// inbox page; the known ones keep their labels.
func TestRenderMailboxPageRendersAnyServerPriority(t *testing.T) {
	for priority, want := range map[string]string{
		"urgent": " · PRIORITY", "low": " · LOW", "normal": "", "": "",
		"critical": ` · priority "critical"`, "priority": ` · priority "priority"`,
	} {
		page := MailboxPage{Messages: []map[string]any{renderTestMessage("msg_a", 10, "chn_a", "2026-10-10T23:59:00Z", "body")}, NextAfterSequence: 10}
		page.Messages[0]["priority"] = priority
		result, err := RenderMailboxPage(page, MailboxRequest{}, renderTestPresentation())
		if err != nil {
			t.Fatalf("priority %q failed the page: %v", priority, err)
		}
		if !strings.Contains(result.Text, "[msg_a] 23:59 Sender → you, Other"+want) {
			t.Fatalf("priority %q rendered without %q:\n%s", priority, want, result.Text)
		}
	}
	page := MailboxPage{Messages: []map[string]any{renderTestMessage("msg_a", 10, "chn_a", "2026-10-10T23:59:00Z", "body")}, NextAfterSequence: 10}
	page.Messages[0]["priority"] = "line\nbreak " + strings.Repeat("é", 200)
	result, err := RenderMailboxPage(page, MailboxRequest{}, renderTestPresentation())
	if err != nil || strings.Count(result.Text, "[msg_a]") != 1 || strings.Contains(result.Text, "line\nbreak") {
		t.Fatalf("a hostile priority string: err=%v\n%s", err, result.Text)
	}
}
