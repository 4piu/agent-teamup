package connectorchat

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func historyRenderPage() HistoryPage {
	return HistoryPage{Messages: []map[string]any{
		renderTestMessage("msg_old", 10, "chn_a", "2026-10-11T00:00:00Z", strings.Repeat("old", 200)),
		renderTestMessage("msg_middle", 20, "chn_b", "2026-10-11T00:01:00Z", "middle"),
		renderTestMessage("msg_new", 30, "chn_a", "2026-10-11T00:02:00Z", strings.Repeat("new", 200)),
	}}
}

func TestRenderHistoryBackwardContinuesBeforeTheOldestPresentedSuffix(t *testing.T) {
	page := historyRenderPage()
	p := renderTestPresentation()
	p.ExcerptBytes = 2000
	before := int64(40)
	query := HistoryRequest{AtOrBeforeSequence: &before, Limit: 3, ChannelID: "chn_a", SenderMemberID: "mem_sender", RecipientMemberID: "mem_self", ReplyToMessageID: "msg_parent", Priority: "urgent", Query: "needle \"quoted words\" pref*"}
	for _, message := range page.Messages {
		text := message["content"].(map[string]any)["text"].(string)
		message["search_excerpt"] = map[string]any{"text": text, "ranges": [][]int{{0, 3}}, "cut_before": false, "cut_after": false}
	}
	// Measure the exact two-message suffix, including every filter in its
	// continuation. The older unpresented message must remain reachable.
	window := HistoryPage{Messages: page.Messages[1:], HasMore: true}
	measured, err := RenderHistoryPage(window, query, p)
	if err != nil {
		t.Fatal(err)
	}
	p.MaxBytes = measured.EncodedBytes
	got, err := RenderHistoryPage(page, query, p)
	if err != nil || !reflect.DeepEqual(got.PresentedIDs, []string{"msg_middle", "msg_new"}) || !got.HasMore || got.Oversized {
		t.Fatalf("history = %+v, %v", got, err)
	}
	next := *got.HistoryContinuation
	if next.AtOrBeforeSequence == nil || *next.AtOrBeforeSequence != 19 || next.AfterSequence != nil {
		t.Fatalf("continuation skips withheld history: %+v", next)
	}
	want := query
	want.AtOrBeforeSequence = next.AtOrBeforeSequence
	if !reflect.DeepEqual(next, want) {
		t.Fatalf("lost a filter: %+v, want %+v", next, want)
	}
	if strings.Index(got.Text, "[msg_middle]") > strings.Index(got.Text, "[msg_new]") || !strings.Contains(got.Text, `"at_or_before_sequence":19`) || strings.Contains(got.Text, "More unread") {
		t.Fatal(got.Text)
	}
	older, err := RenderHistoryPage(HistoryPage{Messages: page.Messages[:1]}, next, p)
	if err != nil || !reflect.DeepEqual(older.PresentedIDs, []string{"msg_old"}) {
		t.Fatalf("withheld row is lost: %+v, %v", older, err)
	}
}

func TestRenderHistoryForwardContinuesAfterTheLastPresentedPrefix(t *testing.T) {
	page := historyRenderPage()
	p := renderTestPresentation()
	p.ExcerptBytes = 2000
	after := int64(9)
	query := HistoryRequest{AfterSequence: &after, ChannelID: "chn_a", Limit: 3}
	measured, err := RenderHistoryPage(HistoryPage{Messages: page.Messages[:2], HasMore: true}, query, p)
	if err != nil {
		t.Fatal(err)
	}
	p.MaxBytes = measured.EncodedBytes
	got, err := RenderHistoryPage(page, query, p)
	if err != nil || !reflect.DeepEqual(got.PresentedIDs, []string{"msg_old", "msg_middle"}) || !got.HasMore || got.Oversized {
		t.Fatalf("history = %+v, %v", got, err)
	}
	next := got.HistoryContinuation
	if next == nil || next.AfterSequence == nil || *next.AfterSequence != 20 || next.AtOrBeforeSequence != nil || next.ChannelID != query.ChannelID {
		t.Fatalf("continuation = %+v", next)
	}
	last, err := RenderHistoryPage(HistoryPage{Messages: page.Messages[2:]}, *next, p)
	if err != nil || !reflect.DeepEqual(last.PresentedIDs, []string{"msg_new"}) || last.HasMore || last.HistoryContinuation != nil {
		t.Fatalf("withheld row is lost: %+v, %v", last, err)
	}
}

func TestRenderHistoryDefaultDirectionExcerptsAndOversizedFrame(t *testing.T) {
	page := historyRenderPage()
	p := renderTestPresentation()
	p.MaxBytes, p.ExcerptBytes = 1, 5
	page.Messages[2]["content"] = map[string]any{"text": "é🙂終\"\x00"}
	got, err := RenderHistoryPage(page, HistoryRequest{}, p)
	if err != nil || !got.Oversized || !reflect.DeepEqual(got.PresentedIDs, []string{"msg_new"}) || got.HistoryContinuation == nil || *got.HistoryContinuation.AtOrBeforeSequence != 29 {
		t.Fatalf("default direction = %+v, %v", got, err)
	}
	if !strings.Contains(got.Text, "\né\n[excerpt: true, 11 bytes in full; read message msg_new]") || strings.Contains(got.Text, "🙂") {
		t.Fatal(got.Text)
	}
	size, _ := renderTestFrameSize(got.Text)
	if got.EncodedBytes != size {
		t.Fatalf("frame size = %d, measured %d", got.EncodedBytes, size)
	}
}

func TestRenderHistoryMeasuresShrinkingFinalFooterAndDoesNotEscapeHTML(t *testing.T) {
	p := renderTestPresentation()
	page := historyRenderPage()
	page.Messages = page.Messages[1:]
	page.Messages[0]["content"] = map[string]any{"text": "<>&"}
	page.Messages[1]["content"] = map[string]any{"text": "x"}
	after := int64(0)
	query := HistoryRequest{AfterSequence: &after, ChannelID: "chn_" + strings.Repeat("<>&", 150)}
	all, err := RenderHistoryPage(page, query, p)
	if err != nil {
		t.Fatal(err)
	}
	one, err := RenderHistoryPage(HistoryPage{Messages: page.Messages[:1], HasMore: true}, query, p)
	if err != nil || one.EncodedBytes <= all.EncodedBytes || !strings.Contains(one.Text, query.ChannelID) {
		t.Fatalf("test footer did not expand: all=%+v one=%+v err=%v", all, one, err)
	}
	p.MaxBytes = all.EncodedBytes
	got, err := RenderHistoryPage(page, query, p)
	if err != nil || got.Oversized || len(got.PresentedIDs) != 2 || got.EncodedBytes != p.MaxBytes {
		t.Fatalf("stopped at a non-fitting prefix: %+v, %v", got, err)
	}
}

func TestRenderHistoryRejectsInvalidPagesAndKeepsEmptyResultsDistinct(t *testing.T) {
	p := renderTestPresentation()
	after, before := int64(15), int64(5)
	for _, test := range []struct {
		page  HistoryPage
		query HistoryRequest
	}{
		{historyRenderPage(), HistoryRequest{AfterSequence: &after}},
		{historyRenderPage(), HistoryRequest{AtOrBeforeSequence: &before}},
		{HistoryPage{HasMore: true}, HistoryRequest{}},
		{historyRenderPage(), HistoryRequest{AfterSequence: &after, AtOrBeforeSequence: &before}},
	} {
		if _, err := RenderHistoryPage(test.page, test.query, p); err == nil {
			t.Fatalf("accepted %+v", test)
		}
	}
	got, err := RenderHistoryPage(HistoryPage{}, HistoryRequest{AfterSequence: &after}, p)
	if err != nil || got.HasMore || got.HistoryContinuation != nil || !strings.Contains(got.Text, "No messages in this history page") || strings.Contains(got.Text, "unread") {
		t.Fatalf("empty history = %+v, %v", got, err)
	}
}

type historyToolRoom struct {
	query HistoryRequest
	calls int
	inbox bool
	page  map[string]any
	err   error
}

func (r *historyToolRoom) History(_ context.Context, query HistoryRequest, inbox bool) (map[string]any, error) {
	r.calls++
	r.query, r.inbox = query, inbox
	return r.page, r.err
}

func TestMailboxHistoryToolValidatesBeforeIOAndReadsOnlyHistory(t *testing.T) {
	r := &historyToolRoom{}
	p := renderTestPresentation()
	for _, raw := range []string{`{"after_sequence":-1}`, `{"after_sequence":1,"at_or_before_sequence":2}`, `{"limit":101}`, `{"unknown":1}`, `{}`, `{"after_sequence":0}`} {
		if raw == `{}` || raw == `{"after_sequence":0}` {
			if err := ValidateMailboxHistoryTool([]byte(raw)); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if _, err := ExecuteMailboxHistoryTool(context.Background(), r, []byte(raw), p); err == nil || r.calls != 0 {
			t.Fatalf("invalid arguments did IO: %s, %v", raw, err)
		}
	}
	// The server owns the priority set: an unknown value is not judged here.
	if err := ValidateMailboxHistoryTool([]byte(`{"priority":"priority"}`)); err != nil {
		t.Fatalf("an unknown priority was refused locally: %v", err)
	}
	page := historyRenderPage()
	r.page = map[string]any{"messages": page.Messages, "has_more": true, "next_at_or_before_sequence": 9}
	raw := []byte(`{"limit":3,"sender_member_id":"mem_sender"}`)
	got, err := ExecuteMailboxHistoryTool(context.Background(), r, raw, p)
	if err != nil || r.inbox || r.query.SenderMemberID != "mem_sender" || got.HistoryContinuation == nil || *got.HistoryContinuation.AtOrBeforeSequence != 9 {
		t.Fatalf("history tool = %+v, %v, room=%+v", got, err, r)
	}
	// The footer is a copyable exact request, not an instruction to switch
	// direction or to lose the caller's filter.
	_, tail, _ := strings.Cut(got.Text, "More history: call history with ")
	footer, _, _ := strings.Cut(tail, ".\n")
	var next HistoryRequest
	if err := json.Unmarshal([]byte(footer), &next); err != nil || !reflect.DeepEqual(next, *got.HistoryContinuation) {
		t.Fatalf("continuation is not usable: %q, %v", footer, err)
	}
	failure := errors.New("read failed")
	r.err = failure
	if _, err := ExecuteMailboxHistoryTool(context.Background(), r, raw, p); !errors.Is(err, failure) {
		t.Fatal(err)
	}
	prior := r.calls
	p.EncodedSize = nil
	if _, err := ExecuteMailboxHistoryTool(context.Background(), r, raw, p); err == nil || r.calls != prior {
		t.Fatal("invalid presentation performed IO")
	}
}
