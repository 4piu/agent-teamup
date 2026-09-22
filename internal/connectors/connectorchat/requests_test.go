package connectorchat

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestHistoryQueryRequiresCursorOrSnapshotWatermark(t *testing.T) {
	if _, err := HistoryQuery(HistoryRequest{}, nil); err == nil {
		t.Fatal("missing watermark accepted")
	}
	watermark := int64(42)
	query, err := HistoryQuery(HistoryRequest{Limit: 10, ChannelID: "chn_example"}, &watermark)
	if err != nil || query != "at_or_before_sequence=42&channel_id=chn_example&limit=10" {
		t.Fatalf("query=%q err=%v", query, err)
	}
	after, before := int64(1), int64(2)
	if _, err = HistoryQuery(HistoryRequest{AfterSequence: &after, AtOrBeforeSequence: &before}, nil); err == nil {
		t.Fatal("conflicting cursors accepted")
	}
}

func TestEncodeSendAppliesStableDefaults(t *testing.T) {
	body, key, err := EncodeSend(SendRequest{
		IdempotencyKey: "send_1", ChannelID: "chn_example",
		RecipientMemberIDs: []string{"mem_example"}, Text: "hello",
		Delivery: &DeliverySelection{MethodID: "fixture/queue", ContractVersion: 1},
	})
	if err != nil || key != "send_1" || !json.Valid(body) || !strings.Contains(string(body), `"format":"text/plain"`) || !strings.Contains(string(body), `"importance":"normal"`) || !strings.Contains(string(body), `"arguments":{}`) {
		t.Fatalf("body=%s key=%q err=%v", body, key, err)
	}
	if _, _, err = EncodeSend(SendRequest{IdempotencyKey: "bad key", ChannelID: "c", RecipientMemberIDs: []string{"m"}, Text: "x"}); err == nil {
		t.Fatal("invalid idempotency key accepted")
	}
}
