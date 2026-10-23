package connectorchat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
)

// HistoryPage is the ordinary full-content HTTP history page. Its server
// continuation is deliberately not used for a smaller model-facing page.
type HistoryPage struct {
	Messages []map[string]any `json:"messages"`
	HasMore  bool             `json:"has_more"`
}

// RenderHistoryPage keeps the server's ascending presentation order within
// each page. Backward queries select a newest suffix; forward queries select
// an oldest prefix. Continuing from the selected boundary never skips fetched
// but unpresented rows, including when the result budget was lowered.
//
// Decision: choose from the query's traversal edge, not always the first row.
// Serves: no-skip history paging. Evidence: backward HTTP history is a newest
// window returned ascending. Alternative: an oldest prefix plus a backward
// cursor skips its newer withheld rows. Cost: direction-aware selection and
// a complete filter-preserving continuation in every candidate measurement.
func RenderHistoryPage(page HistoryPage, query HistoryRequest, p MailboxPresentation) (RenderedMailbox, error) {
	var err error
	p, err = p.resolved()
	if err != nil {
		return RenderedMailbox{}, err
	}
	if p.MaxBytes <= 0 || p.EncodedSize == nil || p.ExcerptBytes <= 0 {
		return RenderedMailbox{}, errors.New("history rendering requires a positive byte budget, an output encoder and an excerpt size")
	}
	watermark := int64(0) // validation only; the room resolves the default watermark
	if _, err := HistoryQuery(query, &watermark); err != nil {
		return RenderedMailbox{}, err
	}
	entries, err := decodeRenderEntries(MailboxPage{Messages: page.Messages}, 0)
	if err != nil {
		return RenderedMailbox{}, err
	}
	for _, entry := range entries {
		if query.AfterSequence != nil && entry.sequence <= *query.AfterSequence || query.AtOrBeforeSequence != nil && entry.sequence > *query.AtOrBeforeSequence {
			return RenderedMailbox{}, errors.New("Teamup history returned a message outside its cursor")
		}
	}
	if len(entries) == 0 && page.HasMore {
		return RenderedMailbox{}, errors.New("Teamup history omitted a message needed for continuation")
	}
	selectEntries := func(count int) []renderedEntry {
		if query.AfterSequence != nil {
			return entries[:count]
		}
		return entries[len(entries)-count:]
	}
	var best RenderedMailbox
	found := false
	start := 1
	if len(entries) == 0 {
		start = 0
	}
	selected := 0
	for count := start; count <= len(entries); count++ {
		candidate, err := renderMessagePrefix(selectEntries(count), MailboxRequest{}, p, false, page.HasMore || count < len(entries), false, &query, nil, nil)
		if err != nil {
			return RenderedMailbox{}, err
		}
		if candidate.EncodedBytes <= p.MaxBytes {
			best, found, selected = candidate, true, count
		}
	}
	if found {
		return fitReactions(selectEntries(selected), best, p.MaxBytes, func(plan reactionPlan) (RenderedMailbox, error) {
			return renderMessagePrefix(selectEntries(selected), MailboxRequest{}, p, false, page.HasMore || selected < len(entries), false, &query, plan, nil)
		})
	}
	count := 1
	if len(entries) == 0 {
		count = 0
	}
	return renderMessagePrefix(selectEntries(count), MailboxRequest{}, p, false, page.HasMore || count < len(entries), true, &query, nil, nil)
}

func encodeHistoryContinuation(query HistoryRequest) (string, error) {
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(query); err != nil {
		return "", err
	}
	return strings.TrimSuffix(encoded.String(), "\n"), nil
}

type MailboxHistoryRoom interface {
	History(context.Context, HistoryRequest, bool) (map[string]any, error)
}

// ValidateMailboxHistoryTool runs before acquisition or any snapshot read.
func ValidateMailboxHistoryTool(raw []byte) error {
	if len(raw) == 0 || len(raw) > MaximumToolInputBytes {
		return errors.New("Teamup tool input must be bounded JSON")
	}
	var query HistoryRequest
	if err := decodeOneCallInput(raw, &query); err != nil {
		return err
	}
	watermark := int64(0)
	_, err := HistoryQuery(query, &watermark)
	return err
}

// ExecuteMailboxHistoryTool reads history, not the addressed inbox, and never
// acknowledges. The room resolves the default newest-page watermark.
func ExecuteMailboxHistoryTool(ctx context.Context, room MailboxHistoryRoom, raw []byte, p MailboxPresentation) (RenderedMailbox, error) {
	if err := ValidateMailboxHistoryTool(raw); err != nil {
		return RenderedMailbox{}, err
	}
	if room == nil || p.MaxBytes <= 0 || p.EncodedSize == nil || p.ExcerptBytes <= 0 {
		return RenderedMailbox{}, errors.New("history tool requires a room, byte budget, actual encoder and excerpt size")
	}
	var query HistoryRequest
	_ = decodeOneCallInput(raw, &query)
	document, err := room.History(ctx, query, false)
	if err != nil {
		return RenderedMailbox{}, err
	}
	var page HistoryPage
	if err := decodeRenderDocument(document, &page); err != nil {
		return RenderedMailbox{}, err
	}
	return RenderHistoryPage(page, query, p)
}
