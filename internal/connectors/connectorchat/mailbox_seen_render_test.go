package connectorchat

import (
	"strings"
	"testing"
)

func TestSeenRenderingListsEverySeenRecipient(t *testing.T) {
	doc := map[string]any{"id": "msg_00000000000000000000000000", "accepted_sequence": 1, "priority": "normal", "channel_id": "chn_00000000000000000000000000",
		"sender_member_id": "mem_sender", "recipient_member_ids": []string{"mem_seen", "mem_read", "mem_closed"}, "created_at": "2026-10-13T00:00:00Z", "content": map[string]any{"text": "body"},
		"read_state": []any{map[string]any{"member_id": "mem_seen", "seen_at": "2026-10-13T00:01:00Z"}, map[string]any{"member_id": "mem_read", "seen_at": "2026-10-13T00:01:00Z"}, map[string]any{"member_id": "mem_closed", "seen_at": "2026-10-13T00:01:00Z"}}}
	got, err := RenderFullMessage(doc, MailboxPresentation{MaxBytes: 65536, ExcerptBytes: 512, EncodedSize: func(text string) (int, error) { return len(text), nil }, Members: []Member{{ID: "mem_seen", DisplayName: "SeenAgent"}, {ID: "mem_read", DisplayName: "ReadAgent"}, {ID: "mem_closed", DisplayName: "ClosedAgent"}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"SeenAgent", "ReadAgent", "ClosedAgent"} {
		if !strings.Contains(got.Text, name) {
			t.Fatal(got.Text)
		}
	}
	if !strings.Contains(got.Text, "\nSeen: SeenAgent, ReadAgent, ClosedAgent.\n") || strings.Contains(got.Text, "Read:") || strings.Contains(got.Text, "Closed:") {
		t.Fatal(got.Text)
	}
}
