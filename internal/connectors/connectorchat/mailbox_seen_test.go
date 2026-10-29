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

func (r *seenRecorder) ReportWholeMessages(ctx context.Context, items []ReadAheadItem) error {
	ids := []string{}
	for _, item := range items {
		ids = append(ids, item.ID)
	}
	_, err := r.MarkSeen(ctx, ids)
	return err
}

func TestReportMailboxSeenUsesOnlyCompleteFinalMessagesAndBoundedBatches(t *testing.T) {
	r := &seenRecorder{}
	complete := []ReadAheadItem{{ID: "ntc_private"}, {ID: "msg_first", Sequence: 1}, {ID: "msg_first", Sequence: 1}}
	for i := 0; i < 100; i++ {
		complete = append(complete, ReadAheadItem{ID: fmt.Sprintf("msg_%d", i), Sequence: int64(i + 2)})
	}
	ReportMailboxSeen(context.Background(), r, RenderedMailbox{PresentedIDs: []string{"msg_excerpt"}, Complete: complete})
	if len(r.batches) != 2 || len(r.batches[0]) != 100 || len(r.batches[1]) != 1 || r.batches[0][0] != "msg_first" {
		t.Fatal(r.batches)
	}
	r = &seenRecorder{fail: true}
	ReportMailboxSeen(context.Background(), r, RenderedMailbox{Complete: complete})
	if len(r.batches) != 1 {
		t.Fatal("failed actor completion was retried by the presentation layer")
	}
	ReportMailboxSeen(context.Background(), r, RenderedMailbox{PresentedIDs: []string{"msg_excerpt", "ntc_only"}})
	if len(r.batches) != 1 {
		t.Fatal("presentation ID mistaken for full-body proof")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ReportMailboxSeen(ctx, r, RenderedMailbox{Complete: complete})
	if len(r.batches) != 1 {
		t.Fatal("cancelled output reported")
	}
}

func TestRenderedCompletenessIsPerItemAndExcludesExcerpts(t *testing.T) {
	short := renderTestMessage("msg_short", 1, "chn_a", "2026-10-29T00:00:00Z", "whole")
	long := renderTestMessage("msg_long", 2, "chn_a", "2026-10-29T00:00:00Z", string(make([]byte, 800)))
	result, err := RenderMailboxPage(MailboxPage{Messages: []map[string]any{short, long}}, MailboxRequest{}, renderTestPresentation())
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Complete) != 1 || result.Complete[0].ID != "msg_short" || result.AllComplete {
		t.Fatalf("complete=%+v aggregate=%v", result.Complete, result.AllComplete)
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
