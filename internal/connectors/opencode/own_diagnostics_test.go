package opencode

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/settings"
)

type diagnosticOwnerRoom struct{ *ownerRoom }

func (*diagnosticOwnerRoom) RecentProblems() []string {
	return []string{"persistent warning", "2026-10-29T14:00:00.000Z newest", "2026-10-29T13:00:00.000Z older"}
}

func TestOpenCodeOwnDeliveryStatusRecentProblems(t *testing.T) {
	room := &diagnosticOwnerRoom{newOwnerRoom("mem_00000000000000000000000004", nil)}
	defer room.Close(context.Background())
	for _, budget := range []int64{settings.Defaults().MaxToolResultBytes, 16} {
		policy := settings.Defaults()
		policy.MaxToolResultBytes = budget
		got, _, err := executeModelToolWithPolicy(context.Background(), room, "status", json.RawMessage(`{}`), nil, policy)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(got.Text, "Recent problems:\npersistent warning\n2026-10-29T14:00:00.000Z newest\n2026-10-29T13:00:00.000Z older") {
			t.Fatalf("status = %q", got.Text)
		}
		measured, err := frameTextSize(got.Text)
		if err != nil || got.EncodedBytes != measured || got.Oversized != (int64(measured) > budget) {
			t.Fatalf("status size = %+v, measured %d, err %v", got, measured, err)
		}
	}
	other, _, err := executeModelToolWithPolicy(context.Background(), room, "send", json.RawMessage(`{"idempotency_key":"test","channel_id":"chn_00000000000000000000000000","recipient_member_ids":["mem_00000000000000000000000004"],"text":"hello"}`), nil, settings.Defaults())
	if err != nil || strings.Contains(other.Text, "Recent problems:") {
		t.Fatalf("send diagnostics = %q, err %v", other.Text, err)
	}
}
