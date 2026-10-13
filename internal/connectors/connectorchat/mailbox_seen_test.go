package connectorchat

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

type seenRecorder struct {
	batches [][]string
	fail    bool
}

func (r *seenRecorder) MarkSeen(ctx context.Context, ids []string) (MailboxSeen, error) {
	if !IsPassive(ctx) {
		panic("presentation report is not passive")
	}
	r.batches = append(r.batches, append([]string(nil), ids...))
	if r.fail {
		return MailboxSeen{}, errors.New("unavailable")
	}
	return MailboxSeen{}, nil
}

func TestReportMailboxSeenUsesOnlyFinalSelectedMessagesAndBoundedBatches(t *testing.T) {
	r := &seenRecorder{}
	ids := []string{"ntc_private", "msg_first", "msg_first"}
	for i := 0; i < 100; i++ {
		ids = append(ids, fmt.Sprintf("msg_%d", i))
	}
	ReportMailboxSeen(context.Background(), r, RenderedMailbox{PresentedIDs: ids})
	if len(r.batches) != 2 || len(r.batches[0]) != 100 || len(r.batches[1]) != 1 || r.batches[0][0] != "msg_first" {
		t.Fatalf("batches=%#v", r.batches)
	}
	r = &seenRecorder{fail: true}
	ReportMailboxSeen(context.Background(), r, RenderedMailbox{Text: "successful result", PresentedIDs: ids})
	if len(r.batches) != 1 {
		t.Fatal("failed report retried or continued")
	}
	ReportMailboxSeen(context.Background(), r, RenderedMailbox{PresentedIDs: []string{"ntc_only"}})
	if len(r.batches) != 1 {
		t.Fatal("notice reported seen")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ReportMailboxSeen(ctx, r, RenderedMailbox{PresentedIDs: ids})
	if len(r.batches) != 1 {
		t.Fatal("cancelled result reported seen")
	}
}

func TestEncodeSeenAcceptsOnlyBoundedMessageIDs(t *testing.T) {
	id := "msg_00000000000000000000000000"
	got, err := EncodeMailboxSeen([]string{id, id})
	if err != nil || string(got) != `{"ids":["`+id+`","`+id+`"]}` {
		t.Fatalf("encoded=%s %v", got, err)
	}
	for _, ids := range [][]string{nil, {"ntc_00000000000000000000000000"}, {"bad"}, make([]string, 101)} {
		if _, err := EncodeMailboxSeen(ids); err == nil {
			t.Fatalf("accepted=%v", ids)
		}
	}
}
