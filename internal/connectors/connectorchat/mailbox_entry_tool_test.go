package connectorchat

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

type entryToolRoom struct {
	page       MailboxPage
	message    map[string]any
	notice     map[string]any
	receipt    MailboxAcknowledgment
	queries    []MailboxRequest
	messageIDs []string
	noticeIDs  []string
	acks       [][]string
	failure    error
}

func (r *entryToolRoom) Mailbox(_ context.Context, query MailboxRequest) (MailboxPage, error) {
	r.queries = append(r.queries, query)
	return r.page, r.failure
}
func (r *entryToolRoom) Message(_ context.Context, id string) (map[string]any, error) {
	r.messageIDs = append(r.messageIDs, id)
	return r.message, r.failure
}
func (r *entryToolRoom) Notice(_ context.Context, id string) (map[string]any, error) {
	r.noticeIDs = append(r.noticeIDs, id)
	return r.notice, r.failure
}
func (r *entryToolRoom) AcknowledgeEntries(_ context.Context, ids []string) (MailboxAcknowledgment, error) {
	r.acks = append(r.acks, ids)
	return r.receipt, r.failure
}

const entryMessageID = "msg_00000000000000000000000000"
const entryNoticeID = "ntc_00000000000000000000000000"

func TestMailboxEntryToolNeverDerivesAnAckFromARead(t *testing.T) {
	r := &entryToolRoom{
		message: renderTestMessage(entryMessageID, 10, "chn_a", "2026-10-11T00:00:00Z", "whole message"),
		notice:  renderTestNotice(entryNoticeID, 11, "private notice"),
	}
	r.page = MailboxPage{Messages: []map[string]any{r.message}, Notices: []map[string]any{r.notice}, NextAfterSequence: 11}
	p := renderTestPresentation()
	result, err := ExecuteMailboxEntryTool(context.Background(), r, "inbox", []byte(`{"after_sequence":9,"channel_id":"chn_a","limit":10}`), p)
	if err != nil || !reflect.DeepEqual(result.PresentedIDs, []string{entryMessageID, entryNoticeID}) || len(r.acks) != 0 {
		t.Fatalf("inbox = %+v, %v, acks=%v", result, err, r.acks)
	}
	if !reflect.DeepEqual(r.queries, []MailboxRequest{{AfterSequence: 9, ChannelID: "chn_a", Limit: 10}}) {
		t.Fatal(r.queries)
	}
	for _, id := range []string{entryMessageID, entryNoticeID} {
		raw, _ := json.Marshal(MessageRequest{ID: id})
		if _, err := ExecuteMailboxEntryTool(context.Background(), r, "message", raw, p); err != nil {
			t.Fatal(err)
		}
	}
	if !reflect.DeepEqual(r.messageIDs, []string{entryMessageID}) || !reflect.DeepEqual(r.noticeIDs, []string{entryNoticeID}) || len(r.acks) != 0 {
		t.Fatalf("message=%v notice=%v acks=%v", r.messageIDs, r.noticeIDs, r.acks)
	}
}

func TestMailboxEntryToolAcknowledgesOnlyExplicitIDsAndKeepsWholeReceipt(t *testing.T) {
	r := &entryToolRoom{receipt: MailboxAcknowledgment{Items: []MailboxAcknowledgedItem{
		{ID: entryNoticeID, State: "closed", ClosedReason: "channel_deleted"},
		{ID: entryMessageID, State: "not_found"},
	}}}
	p := renderTestPresentation()
	p.MaxBytes = 1 // the mutation receipt still must reach the caller whole
	input := []string{entryNoticeID, entryMessageID, entryNoticeID}
	raw, _ := json.Marshal(AcknowledgeEntriesInput{IDs: input})
	result, err := ExecuteMailboxEntryTool(context.Background(), r, "acknowledge", raw, p)
	if err != nil || !reflect.DeepEqual(r.acks, [][]string{input}) || !result.Oversized || len(result.PresentedIDs) != 0 {
		t.Fatalf("ack = %+v, %v, %v", result, r.acks, err)
	}
	if len(r.queries) != 0 || len(r.messageIDs) != 0 || len(r.noticeIDs) != 0 {
		t.Fatal("acknowledgment fetched or derived IDs")
	}
	var receipt MailboxAcknowledgment
	_, document, ok := strings.Cut(result.Text, "\n")
	if !ok || json.Unmarshal([]byte(document), &receipt) != nil || !reflect.DeepEqual(receipt, r.receipt) {
		t.Fatal("receipt was cut or rewritten:", result.Text)
	}
}

func TestMailboxEntryToolInvalidArgumentsAndConfigurationDoNoIO(t *testing.T) {
	r := &entryToolRoom{}
	p := renderTestPresentation()
	for _, test := range []struct{ method, raw string }{
		{"inbox", `{"at_or_before_sequence":20}`}, {"inbox", `{"after_sequence":-1}`},
		{"acknowledge", `{"through_sequence":20}`}, {"acknowledge", `{"ids":[]}`},
		{"message", `{"id":"msg_bad"}`}, {"message", `{}`}, {"unsupported", `{}`},
	} {
		if _, err := ExecuteMailboxEntryTool(context.Background(), r, test.method, []byte(test.raw), p); err == nil {
			t.Fatalf("accepted %s %s", test.method, test.raw)
		}
	}
	p.EncodedSize = nil
	if _, err := ExecuteMailboxEntryTool(context.Background(), r, "acknowledge", []byte(`{"ids":["`+entryMessageID+`"]}`), p); err == nil {
		t.Fatal("invalid presentation allowed a mutation")
	}
	if len(r.queries)+len(r.acks)+len(r.messageIDs)+len(r.noticeIDs) != 0 {
		t.Fatal("invalid request performed IO")
	}
}

func TestMailboxEntryToolPreservesFailuresAndExactEncodedReceiptSize(t *testing.T) {
	failure := errors.New("storage refused")
	r := &entryToolRoom{failure: failure}
	p := renderTestPresentation()
	if _, err := ExecuteMailboxEntryTool(context.Background(), r, "inbox", []byte(`{}`), p); !errors.Is(err, failure) {
		t.Fatal(err)
	}
	result, err := RenderMailboxReceipt(map[string]string{"value": "<>&\"\x00"}, p)
	if err != nil || !strings.Contains(result.Text, "<>&") {
		t.Fatalf("receipt = %+v, %v", result, err)
	}
	size, _ := renderTestFrameSize(result.Text)
	if result.EncodedBytes != size {
		t.Fatalf("size = %d, frame = %d", result.EncodedBytes, size)
	}
	p.EncodedSize = func(string) (int, error) { return 0, failure }
	if _, err := RenderMailboxReceipt(map[string]string{}, p); !errors.Is(err, failure) {
		t.Fatal(err)
	}
}

func (r *entryToolRoom) React(context.Context, bool, string, string, string) (map[string]any, error) {
	return nil, errors.New("reactions are not wired in this fake room")
}

func (r *entryToolRoom) Reactions(context.Context, string, string, string, int) (map[string]any, error) {
	return nil, errors.New("reactions are not wired in this fake room")
}

func (r *entryToolRoom) SubmitQuestionBatch(context.Context, string, []QuestionAnswerInput, string) (map[string]any, error) {
	return nil, nil
}

func (r *entryToolRoom) WithdrawQuestionBatch(context.Context, string, string) (map[string]any, error) {
	return nil, nil
}

func (r *entryToolRoom) QuestionBatches(context.Context, QuestionBatchesRequest) (map[string]any, error) {
	return nil, nil
}
