package connectorchat

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestHistorySearchUsesMatchExcerptButFullReadKeepsBody(t *testing.T) {
	full := strings.Repeat("opening ", 100) + "🙂café e\u0301 <&> ending"
	message := renderTestMessage("msg_match", 10, "chn_a", "2026-10-11T00:00:00Z", full)
	message["search_excerpt"] = map[string]any{
		"text": "🙂café e\u0301 <&>", "ranges": [][]int{{1, 5}, {6, 8}, {9, 12}}, "cut_before": true, "cut_after": true,
	}
	p := renderTestPresentation()
	got, err := RenderHistoryPage(HistoryPage{Messages: []map[string]any{message}}, HistoryRequest{Query: "cafe"}, p)
	if err != nil || !strings.Contains(got.Text, "…🙂⟦café⟧ ⟦e\u0301⟧ ⟦<&>⟧…") || strings.Contains(got.Text, "opening") || !strings.Contains(got.Text, "[excerpt: true,") || !strings.Contains(got.Text, "read message msg_match") {
		t.Fatalf("search = %+v, %v", got, err)
	}
	size, _ := p.EncodedSize(got.Text)
	if size != got.EncodedBytes {
		t.Fatalf("incorrect search frame size: %d != %d", size, got.EncodedBytes)
	}
	whole, err := RenderFullMessage(message, p)
	if err != nil || !strings.Contains(whole.Text, full) || strings.Contains(whole.Text, "⟦café⟧") || strings.Contains(whole.Text, "[excerpt: true,") {
		t.Fatalf("whole message was replaced: %+v, %v", whole, err)
	}
}

func TestHistorySearchRejectsMissingOrInvalidExcerpt(t *testing.T) {
	for _, excerpt := range []any{
		nil,
		map[string]any{"text": "abc", "ranges": [][]int{{-1, 1}}},
		map[string]any{"text": "abc", "ranges": [][]int{{1, 1}}},
		map[string]any{"text": "abc", "ranges": [][]int{{1, 4}}},
		map[string]any{"text": "abc", "ranges": [][]int{{0, 2}, {1, 3}}},
		map[string]any{"text": "abc", "ranges": [][]int{{0}}},
		map[string]any{"text": "abc", "ranges": [][]int{{0, 1, 2}}},
	} {
		message := renderTestMessage("msg_match", 10, "chn_a", "2026-10-11T00:00:00Z", "abc")
		message["search_excerpt"] = excerpt
		if _, err := RenderHistoryPage(HistoryPage{Messages: []map[string]any{message}}, HistoryRequest{Query: "abc"}, renderTestPresentation()); err == nil {
			t.Fatalf("invalid excerpt accepted: %#v", excerpt)
		}
	}
}

func TestHistorySearchBlankMatchesAndValidationBeforeIO(t *testing.T) {
	// An empty range list still presents the server's excerpt faithfully.
	got, err := renderSearchBody(&renderSearchExcerpt{Text: "abc", CutAfter: true}, nil, MailboxPresentation{})
	if err != nil || got != "abc…" {
		t.Fatalf("empty ranges: %q, %v", got, err)
	}
	room := &historyToolRoom{}
	raw, _ := json.Marshal(HistoryRequest{Query: strings.Repeat(" ", 8193)})
	if _, err := ExecuteMailboxHistoryTool(context.Background(), room, raw, renderTestPresentation()); err == nil || room.calls != 0 {
		t.Fatalf("oversized query reached room: %d calls, %v", room.calls, err)
	}
}

func TestHistorySearchForwardPagingAndWholeMatchAnnotation(t *testing.T) {
	page := historyRenderPage()
	for _, message := range page.Messages {
		message["search_excerpt"] = map[string]any{"text": "match", "ranges": [][]int{{0, 5}}, "cut_before": false, "cut_after": false}
	}
	after := int64(0)
	query := HistoryRequest{Query: "match", AfterSequence: &after, ChannelID: "chn_a"}
	p := renderTestPresentation()
	window := HistoryPage{Messages: page.Messages[:1], HasMore: true}
	one, err := RenderHistoryPage(window, query, p)
	if err != nil {
		t.Fatal(err)
	}
	p.MaxBytes = one.EncodedBytes
	got, err := RenderHistoryPage(page, query, p)
	if err != nil || len(got.PresentedIDs) != 1 || got.PresentedIDs[0] != "msg_old" || got.HistoryContinuation == nil || got.HistoryContinuation.Query != "match" || got.HistoryContinuation.ChannelID != "chn_a" || *got.HistoryContinuation.AfterSequence != 10 || got.Oversized {
		t.Fatalf("forward search: %+v, %v", got, err)
	}
	if strings.Contains(got.Text, "[excerpt: true,") || !strings.Contains(got.Text, "⟦match⟧") {
		t.Fatal("bracket expansion must not turn an uncut excerpt into a cut one: " + got.Text)
	}
}

// ATTACHSEARCH U-3: a search result lists every file by name and marks the
// matched spans of the names that matched.
func TestHistorySearchMarksMatchedFileNames(t *testing.T) {
	message := renderTestMessage("msg_files", 10, "chn_a", "2026-10-11T00:00:00Z", "see attached")
	message["search_excerpt"] = map[string]any{"text": "see attached", "ranges": [][]int{}}
	message["attachments"] = []map[string]any{
		{"id": "att_00000000000000000000000001", "file_name": "Q3 notes.txt", "media_type": "text/plain", "size_bytes": 3, "removed": false},
		{"id": "att_00000000000000000000000002", "file_name": "Résumé final.docx", "media_type": "text/plain", "size_bytes": 4, "removed": false},
	}
	message["search_files"] = []map[string]any{{"attachment_id": "att_00000000000000000000000002", "ranges": [][]int{{0, 6}}}}
	got, err := RenderHistoryPage(HistoryPage{Messages: []map[string]any{message}}, HistoryRequest{Query: "resume"}, renderTestPresentation())
	if err != nil || !strings.Contains(got.Text, "att_00000000000000000000000001 · Q3 notes.txt ·") ||
		!strings.Contains(got.Text, "att_00000000000000000000000002 · ⟦Résumé⟧ final.docx ·") || strings.Count(got.Text, "⟦") != 1 {
		t.Fatalf("search = %q, %v", got.Text, err)
	}
}
