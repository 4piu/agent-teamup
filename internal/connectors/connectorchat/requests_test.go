package connectorchat

import (
	"encoding/json"
	"net/url"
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

func TestHistorySearchQueryPreservesRawTextAndFilters(t *testing.T) {
	watermark := int64(42)
	input := HistoryRequest{Query: " café \"<&> words\" pref* ", ChannelID: "chn_x", Priority: "urgent"}
	encoded, err := HistoryQuery(input, &watermark)
	values, parseErr := url.ParseQuery(encoded)
	if err != nil || parseErr != nil || values.Get("q") != input.Query || values.Get("channel_id") != input.ChannelID || values.Get("priority") != input.Priority || values.Get("at_or_before_sequence") != "42" {
		t.Fatalf("query = %q, %v %v", encoded, err, parseErr)
	}
	for _, query := range []string{strings.Repeat(" ", 8193), strings.Repeat("é", 4097), "\xff", " \t\n"} {
		if _, err := HistoryQuery(HistoryRequest{Query: query}, &watermark); err == nil {
			t.Fatalf("invalid query accepted: %d bytes", len(query))
		}
	}
	input.Query = strings.Repeat("é", 4096)
	if _, err := HistoryQuery(input, &watermark); err != nil {
		t.Fatal(err)
	}
}

func TestEncodeSendAppliesStableDefaults(t *testing.T) {
	replyBy, replyWithin := "2026-10-25T01:02:03Z", int64(1234)
	body, key, err := EncodeSend(SendRequest{
		IdempotencyKey: "send_1", ChannelID: "chn_example",
		RecipientMemberIDs: []string{"mem_example"}, Text: "hello", ReplyBy: &replyBy, ReplyWithinMS: &replyWithin,
	})
	if err != nil || key != "send_1" || !json.Valid(body) || !strings.Contains(string(body), `"format":"text/markdown"`) || !strings.Contains(string(body), `"priority":"normal"`) || !strings.Contains(string(body), `"reply_by":"2026-10-25T01:02:03Z"`) || !strings.Contains(string(body), `"reply_within_ms":1234`) || strings.Contains(string(body), `agent_delivery`) {
		t.Fatalf("body=%s key=%q err=%v", body, key, err)
	}
	if _, _, err = EncodeSend(SendRequest{IdempotencyKey: "bad key", ChannelID: "c", RecipientMemberIDs: []string{"m"}, Text: "x"}); err == nil {
		t.Fatal("invalid idempotency key accepted")
	}
}

func TestEncodeSendIncludesAcknowledgments(t *testing.T) {
	input := SendRequest{IdempotencyKey: "send-ack", ChannelID: "c", RecipientMemberIDs: []string{"m"}, Text: "handled", AcknowledgeIDs: []string{"msg_00000000000000000000000001", "ntc_00000000000000000000000002"}}
	body, _, err := EncodeSend(input)
	if err != nil {
		t.Fatal(err)
	}
	var request struct {
		AcknowledgeIDs []string `json:"acknowledge_ids"`
	}
	if err := json.Unmarshal(body, &request); err != nil || len(request.AcknowledgeIDs) != 2 || request.AcknowledgeIDs[0] != input.AcknowledgeIDs[0] || request.AcknowledgeIDs[1] != input.AcknowledgeIDs[1] {
		t.Fatalf("ack wire = %s, %v", body, err)
	}
	if err := validateOneCallInput("send", []byte(`{"idempotency_key":"send-ack","channel_id":"c","recipient_member_ids":["m"],"text":"handled","acknowledge_ids":["msg_00000000000000000000000001"]}`)); err != nil {
		t.Fatal(err)
	}
	if err := validateOneCallInput("send", []byte(`{"idempotency_key":"send-ack","channel_id":"c","recipient_member_ids":["m"],"text":"handled","acknowledge_ids":null}`)); err == nil {
		t.Fatal("null acknowledgment IDs accepted")
	}
}

func TestToolSendRejectsReplacedSelectors(t *testing.T) {
	for _, field := range []string{`"importance":"high"`, `"delivery":{"method_id":"queue"}`, `"allow_offline_agent":true`, `"correlation_id":"old"`} {
		if err := validateOneCallInput("send", []byte(`{"idempotency_key":"stable","channel_id":"c","recipient_member_ids":["m"],"text":"hello",`+field+`}`)); err == nil {
			t.Fatalf("replaced selector accepted: %s", field)
		}
	}
	// The server owns the priority set: an unknown value reaches it unchanged
	// (see TestEncodeSendAndHistoryForwardAnyPriorityUnchanged).
	if _, _, err := EncodeSend(SendRequest{IdempotencyKey: "stable", ChannelID: "c", RecipientMemberIDs: []string{"m"}, Text: "hello", Priority: "high"}); err != nil {
		t.Fatalf("an unknown priority was refused locally: %v", err)
	}
}
