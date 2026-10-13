package connectorchat

import (
	"strings"
	"testing"
)

func TestSeenRenderingKeepsAcknowledgedAndClosedDistinct(t *testing.T) {
	doc := map[string]any{"id": "msg_00000000000000000000000000", "accepted_sequence": 1, "priority": "normal", "channel_id": "chn_00000000000000000000000000",
		"sender_member_id": "mem_sender", "recipient_member_ids": []string{"mem_seen", "mem_read", "mem_closed"}, "created_at": "2026-10-13T00:00:00Z", "content": map[string]any{"text": "body"},
		"read_state": []any{map[string]any{"member_id": "mem_seen", "state": "unread", "seen_at": "2026-10-13T00:01:00Z"}, map[string]any{"member_id": "mem_read", "state": "acknowledged", "seen_at": "2026-10-13T00:01:00Z"}, map[string]any{"member_id": "mem_closed", "state": "closed", "seen_at": "2026-10-13T00:01:00Z", "closed_reason": "recipient_dismissed"}}}
	got, err := RenderFullMessage(doc, MailboxPresentation{MaxBytes: 65536, ExcerptBytes: 512, EncodedSize: func(text string) (int, error) { return len(text), nil }, Members: []Member{{ID: "mem_seen", DisplayName: "SeenAgent"}, {ID: "mem_read", DisplayName: "ReadAgent"}, {ID: "mem_closed", DisplayName: "ClosedAgent"}}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.Text, "Seen: SeenAgent.") || strings.Contains(got.Text, "Seen: ReadAgent") || strings.Contains(got.Text, "Seen: ClosedAgent") || !strings.Contains(got.Text, "Read: ReadAgent.") || !strings.Contains(got.Text, "Closed: ClosedAgent") {
		t.Fatal(got.Text)
	}
}
