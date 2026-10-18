// Package codexhistory reads a managed Codex worker's native history through
// the worker's live App Server controller. It never starts a server, never
// resumes a thread and never reads the whole history: a page is one
// thread/turns/list call, an opened turn is thread/items/list.
//
// A thread the server has not loaded answers an empty page with no error.
// Loading it needs thread/resume, which takes the thread's writer and so is a
// change, not a read; the reader therefore reports such a thread as "history
// not loaded" and leaves loading to the worker's own lifecycle.
package codexhistory

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/history"
)

const (
	cursorPrefix = "cx1."
	// itemPageSize is the page size when looking for one item inside a turn.
	itemPageSize = 100
	// findPageSize is the page size of a key search. It reads full items
	// because a summary may leave out the extra user messages that joined a
	// turn, and the key of such an input lives on them.
	findPageSize = 10

	notLoadedStatus = "notLoaded"

	// A page of turns is listed as summaries, and each turn's items are then
	// read so that every submission that joined the turn (a steered input is
	// another user message in it) is known by its key; a summary is only "a
	// display summary" and is not relied on for that. The reads are bounded:
	// at most correlationItemPages item pages of itemPageSize items for a turn,
	// and no more than correlationByteBudget bytes of items for one page of
	// turns. Past either bound the turn is returned with the items it has and
	// the note inputs_incomplete, never as if it were whole.
	correlationItemPages  = 5
	correlationByteBudget = 4 << 20
)

// Source is the reader's view of the worker's live Codex controller; the
// manager passes *codex.Controller. Every method is a read.
type Source interface {
	ListTurns(ctx context.Context, threadID, cursor string, limit int, view string) (codex.TurnPage, error)
	ListItems(ctx context.Context, threadID, turnID, cursor string, limit int) (codex.ItemPage, error)
	// ThreadStatus reads the thread's metadata without its turns.
	ThreadStatus(ctx context.Context, threadID string) (string, error)
	// LoadThread loads a thread the server has unloaded, with the settings
	// the controller already used for it. It starts no process and no turn.
	LoadThread(ctx context.Context, threadID string) error
	// LiveItems returns the retained item/started and item/completed
	// notifications of the thread, oldest first.
	LiveItems(threadID string) []codex.LiveItem
}

// Reader implements history.Reader for Codex.
type Reader struct {
	source func(bindingID string) (Source, bool)
}

// New returns a reader. source returns the binding's live controller, or false
// when the worker is not running.
func New(source func(bindingID string) (Source, bool)) *Reader { return &Reader{source: source} }

var _ history.Reader = (*Reader)(nil)

// ErrWorkerNotRunning is returned by Item when the worker has no live server.
var ErrWorkerNotRunning error = history.UnavailableError{Unavailable: history.Unavailable{Code: history.WorkerNotRunning, Summary: "native history is available while the worker is running"}}

func notRunning() *history.Unavailable {
	return &history.Unavailable{Code: history.WorkerNotRunning, Summary: "native history is available while the worker is running"}
}

// failure turns a source error into what the reader can say. A context error
// is returned as an error; anything else is reported as unavailable.
func failure(ctx context.Context, err error) (*history.Unavailable, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var unsupported *codex.Unsupported
	switch {
	case errors.As(err, &unsupported):
		return &history.Unavailable{Code: history.UnsupportedVersion, Summary: "the installed Codex does not offer paged history (" + unsupported.Method + ")"}, nil
	case codex.IsThreadNotFound(err):
		return &history.Unavailable{Code: history.ReadFailed, Summary: "Codex reports that the native thread does not exist"}, nil
	}
	return &history.Unavailable{Code: history.ReadFailed, Summary: "reading the Codex history failed: " + err.Error()}, nil
}

func encodeCursor(native string) string {
	if native == "" {
		return ""
	}
	return cursorPrefix + base64.RawURLEncoding.EncodeToString([]byte(native))
}

func decodeCursor(cursor string) (string, error) {
	if cursor == "" {
		return "", nil
	}
	body, found := strings.CutPrefix(cursor, cursorPrefix)
	if !found {
		return "", history.ErrBadCursor
	}
	native, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil || len(native) == 0 {
		return "", history.ErrBadCursor
	}
	return string(native), nil
}

// Page returns up to limit turns, newest first.
func (r *Reader) Page(ctx context.Context, target history.Target, cursor string, limit, previewBytes int) (history.Page, error) {
	source, running := r.source(target.BindingID)
	if !running {
		return history.Page{Unavailable: notRunning()}, nil
	}
	native, err := decodeCursor(cursor)
	if err != nil {
		return history.Page{}, err
	}
	if limit <= 0 {
		limit = history.DefaultPageTurns
	}
	limit = min(limit, history.MaxPageTurns)
	page, err := source.ListTurns(ctx, target.NativeSessionID, native, limit, codex.ItemsSummary)
	if err != nil {
		unavailable, err := failure(ctx, err)
		return history.Page{Unavailable: unavailable}, err
	}
	if cursor == "" && len(page.Turns) == 0 {
		// An empty first page is either a thread with no turns or a thread the
		// server has not loaded. Only the server's own status tells them apart,
		// and a not-loaded one is loaded (the worker is running, so this starts
		// nothing) before it is read.
		var unavailable *history.Unavailable
		page, unavailable, err = r.loadAndList(ctx, source, target.NativeSessionID, limit, "list")
		if errors.Is(err, errGone) {
			return history.Page{Unavailable: &history.Unavailable{Code: history.ReadFailed, Summary: "Codex reports that the native thread does not exist"}}, nil
		}
		if err != nil || unavailable != nil {
			return history.Page{Unavailable: unavailable}, err
		}
		if len(page.Turns) == 0 {
			return history.Page{}, nil
		}
	}
	incomplete, err := openTurns(ctx, source, target.NativeSessionID, page.Turns)
	if err != nil {
		return history.Page{}, err
	}
	live := runningItems(source.LiveItems(target.NativeSessionID))
	result := history.Page{Turns: make([]history.Turn, 0, len(page.Turns)), NextCursor: encodeCursor(page.NextCursor)}
	for i, turn := range page.Turns {
		converted := convertTurn(turn, previewBytes, live[turn.ID])
		if incomplete[i] {
			converted.Notes = append(converted.Notes, "inputs_incomplete")
		}
		result.Turns = append(result.Turns, converted)
	}
	return result, nil
}

// loadAndList reads the first page of a thread whose first read came back
// empty. A thread the server reports as not loaded is loaded and read again;
// one that cannot be loaded is reported as not loaded, never as empty.
// errGone: the server positively says the thread does not exist.
var errGone = errors.New("the native thread does not exist")

func (r *Reader) loadAndList(ctx context.Context, source Source, threadID string, limit int, purpose string) (codex.TurnPage, *history.Unavailable, error) {
	status, err := source.ThreadStatus(ctx, threadID)
	if err != nil {
		if ctx.Err() == nil && codex.IsThreadNotFound(err) {
			return codex.TurnPage{}, nil, errGone
		}
		unavailable, err := failure(ctx, err)
		return codex.TurnPage{}, unavailable, err
	}
	if status != notLoadedStatus {
		return codex.TurnPage{}, nil, nil
	}
	if err := source.LoadThread(ctx, threadID); err != nil {
		if ctx.Err() != nil {
			return codex.TurnPage{}, nil, ctx.Err()
		}
		return codex.TurnPage{}, &history.Unavailable{Code: history.NotLoaded, Summary: "Codex has this conversation but has not loaded it, and loading it failed: " + err.Error()}, nil
	}
	view := codex.ItemsSummary
	if purpose == "find" {
		view = codex.ItemsFull
	}
	page, err := source.ListTurns(ctx, threadID, "", limit, view)
	if err != nil {
		unavailable, err := failure(ctx, err)
		return codex.TurnPage{}, unavailable, err
	}
	return page, nil, nil
}

// openTurns reads each listed turn's items so that every user message in it is
// known, replacing the summary with the whole turn when it was read to the end.
// It reports, per turn, whether a bound stopped the read short.
func openTurns(ctx context.Context, source Source, threadID string, turns []codex.NativeTurn) ([]bool, error) {
	incomplete := make([]bool, len(turns))
	spent := 0
	for i := range turns {
		if spent >= correlationByteBudget {
			incomplete[i] = true
			continue
		}
		var collected []codex.ThreadItem
		cursor, complete := "", false
		for pages := 0; pages < correlationItemPages; pages++ {
			page, err := source.ListItems(ctx, threadID, turns[i].ID, cursor, itemPageSize)
			if err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				break
			}
			for _, row := range page.Items {
				spent += len(row.Item.Raw)
				collected = append(collected, row.Item)
			}
			if page.NextCursor == "" {
				complete = true
				break
			}
			cursor = page.NextCursor
			if spent >= correlationByteBudget {
				break
			}
		}
		// The server lists a turn's items newest first.
		for a, b := 0, len(collected)-1; a < b; a, b = a+1, b-1 {
			collected[a], collected[b] = collected[b], collected[a]
		}
		if complete {
			if len(collected) > 0 {
				turns[i].Items = collected
			}
			continue
		}
		incomplete[i] = true
		have := map[string]bool{}
		for _, item := range turns[i].Items {
			have[item.ID] = true
		}
		for _, item := range collected {
			if item.Type == "userMessage" && !have[item.ID] {
				turns[i].Items = append(turns[i].Items, item)
			}
		}
	}
	return incomplete, nil
}

// runningItems returns, per turn, the commands and tool calls that were
// started in the retained notifications and have not completed, in start order.
func runningItems(events []codex.LiveItem) map[string][]codex.ThreadItem {
	completed := map[string]bool{}
	for _, event := range events {
		if event.Method == "item/completed" && event.Item.ID != "" {
			completed[event.Item.ID] = true
		}
	}
	running := map[string][]codex.ThreadItem{}
	for _, event := range events {
		item := event.Item
		if event.Method != "item/started" || event.TurnID == "" || item.ID == "" || completed[item.ID] || item.Status != "inProgress" {
			continue
		}
		if item.Type == "commandExecution" || item.Type == "mcpToolCall" {
			running[event.TurnID] = append(running[event.TurnID], item)
		}
	}
	return running
}

func unixTime(seconds *int64) *time.Time {
	if seconds == nil {
		return nil
	}
	at := time.Unix(*seconds, 0).UTC()
	return &at
}

func millisTime(millis *int64) *time.Time {
	if millis == nil {
		return nil
	}
	at := time.UnixMilli(*millis).UTC()
	return &at
}

// terminalValue is the raw status, with the error kind of a failed turn.
func terminalValue(turn codex.NativeTurn) string {
	if turn.Status == "inProgress" {
		return ""
	}
	if turn.Status == "failed" {
		if _, kind := turn.FailureInfo(); kind != "" {
			return turn.Status + "/" + kind
		}
	}
	return turn.Status
}

func convertTurn(turn codex.NativeTurn, previewBytes int, live []codex.ThreadItem) history.Turn {
	result := history.Turn{
		Key: turn.ID, NativeTurnID: turn.ID, Inputs: []history.Input{}, Items: []history.Item{},
		StartedAt: unixTime(turn.StartedAt), EndedAt: unixTime(turn.CompletedAt),
		Running: turn.Status == "inProgress", NativeTerminal: terminalValue(turn),
	}
	stored := map[string]bool{}
	for _, item := range turn.Items {
		stored[item.ID] = true
		if item.Type == "userMessage" {
			keys := []string{}
			if item.ClientID != "" {
				keys = append(keys, item.ClientID)
			}
			result.Inputs = append(result.Inputs, history.Input{Keys: keys})
		}
		if converted, ok := convertItem(item, previewBytes); ok {
			result.Items = append(result.Items, converted)
		}
	}
	if len(result.Inputs) > 1 {
		result.Notes = append(result.Notes, "reply_answers_inputs_together")
	}
	if message, kind := turn.FailureInfo(); message != "" || kind != "" {
		text := message
		if kind != "" {
			text = kind + ": " + message
		}
		excerpt := history.NewExcerpt(text, previewBytes)
		result.Items = append(result.Items, history.Item{ID: turn.ID + ":error", Kind: history.KindError, Text: &excerpt, At: result.EndedAt})
	}
	if turn.Status == "interrupted" && len(turn.Items) == 0 {
		result.Items = append(result.Items, history.Item{ID: turn.ID + ":cancelled", Kind: history.KindCancelled, At: result.EndedAt, Derived: true})
	}
	if result.Running {
		for _, item := range live {
			if stored[item.ID] {
				continue
			}
			converted, ok := convertItem(item, previewBytes)
			if !ok {
				continue
			}
			converted.Live = true
			converted.Tool.Status = "running"
			result.Items = append(result.Items, converted)
		}
	}
	return result
}

func toolStatus(status string) string {
	switch status {
	case "inProgress":
		return "running"
	case "completed", "failed":
		return status
	}
	return "unknown"
}

func text(value string, limit int) *history.Excerpt {
	excerpt := history.NewExcerpt(value, limit)
	return &excerpt
}

func compactJSON(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	return string(raw)
}

// convertItem renders one native item. Reasoning is not shown: Codex keeps
// it encrypted. Every other type the reader does not know is a tool entry
// carrying the raw item, so nothing a turn did is silently dropped.
func convertItem(item codex.ThreadItem, limit int) (history.Item, bool) {
	switch item.Type {
	case "userMessage":
		var parts []string
		for _, part := range item.Content {
			if part.Type == "text" {
				parts = append(parts, part.Text)
			} else {
				parts = append(parts, "["+part.Type+"]")
			}
		}
		return history.Item{ID: item.ID, Kind: history.KindPrompt, Text: text(strings.Join(parts, "\n"), limit)}, true
	case "agentMessage":
		if item.Text == "" && item.Phase == "final_answer" {
			return history.Item{ID: item.ID, Kind: history.KindEmptyReply}, true
		}
		return history.Item{ID: item.ID, Kind: history.KindAssistant, Text: text(item.Text, limit)}, true
	case "reasoning":
		return history.Item{}, false
	case "commandExecution":
		tool := &history.Tool{Name: "command", Status: toolStatus(item.Status), Arguments: text(item.Command, limit), ExitCode: item.ExitCode}
		if item.AggregatedOutput != nil {
			tool.Result = text(*item.AggregatedOutput, limit)
		}
		return history.Item{ID: item.ID, Kind: history.KindTool, Tool: tool, At: millisTime(item.StartedAtMs)}, true
	case "mcpToolCall":
		tool := &history.Tool{Name: strings.Trim(item.Server+"/"+item.Tool, "/"), Status: toolStatus(item.Status)}
		if len(item.Arguments) > 0 {
			tool.Arguments = text(compactJSON(item.Arguments), limit)
		}
		if len(item.Result) > 0 {
			tool.Result = text(compactJSON(item.Result), limit)
		} else if len(item.Error) > 0 {
			tool.Result = text(compactJSON(item.Error), limit)
		}
		return history.Item{ID: item.ID, Kind: history.KindTool, Tool: tool, At: millisTime(item.StartedAtMs)}, true
	}
	tool := &history.Tool{Name: item.Type, Status: toolStatus(item.Status), Arguments: text(string(item.Raw), limit)}
	return history.Item{ID: item.ID, Kind: history.KindTool, Tool: tool}, true
}

// Item returns one item whole, or history.ItemTooLarge when its native record
// is larger than budget bytes.
func (r *Reader) Item(ctx context.Context, target history.Target, turnKey, itemID string, budget int64) (history.Item, error) {
	source, running := r.source(target.BindingID)
	if !running {
		return history.Item{}, ErrWorkerNotRunning
	}
	if budget <= 0 {
		return history.Item{}, errors.New("an item budget is required")
	}
	cursor := ""
	for {
		page, err := source.ListItems(ctx, target.NativeSessionID, turnKey, cursor, itemPageSize)
		if err != nil {
			return history.Item{}, err
		}
		for _, row := range page.Items {
			if row.Item.ID != itemID {
				continue
			}
			if size := int64(len(row.Item.Raw)); size > budget {
				return history.Item{}, history.ItemTooLarge{Bytes: size, Budget: budget}
			}
			converted, ok := convertItem(row.Item, int(budget))
			if !ok {
				return history.Item{}, history.ErrItemNotFound
			}
			if converted.At == nil {
				converted.At = millisTime(row.StartedAtMs)
			}
			return converted, nil
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	// A running command is not stored yet; it exists only as a live item.
	for _, item := range runningItems(source.LiveItems(target.NativeSessionID))[turnKey] {
		if item.ID != itemID {
			continue
		}
		if size := int64(len(item.Raw)); size > budget {
			return history.Item{}, history.ItemTooLarge{Bytes: size, Budget: budget}
		}
		converted, _ := convertItem(item, int(budget))
		converted.Live = true
		converted.Tool.Status = "running"
		return converted, nil
	}
	return history.Item{}, history.ErrItemNotFound
}

// Find looks for the input key (a userMessage clientId), newest first, and
// stops after the first turn that started before since.
func (r *Reader) Find(ctx context.Context, target history.Target, key string, since time.Time) (history.Finding, error) {
	source, running := r.source(target.BindingID)
	if !running {
		return history.Finding{Unavailable: notRunning()}, nil
	}
	if key == "" {
		return history.Finding{}, errors.New("a key is required")
	}
	cursor := ""
	for first := true; ; first = false {
		page, err := source.ListTurns(ctx, target.NativeSessionID, cursor, findPageSize, codex.ItemsFull)
		if err != nil {
			if ctx.Err() == nil && codex.IsThreadNotFound(err) {
				return history.Finding{Gone: true}, nil
			}
			unavailable, err := failure(ctx, err)
			return history.Finding{Unavailable: unavailable}, err
		}
		if first && len(page.Turns) == 0 {
			var unavailable *history.Unavailable
			var err error
			page, unavailable, err = r.loadAndList(ctx, source, target.NativeSessionID, findPageSize, "find")
			if errors.Is(err, errGone) {
				return history.Finding{Gone: true}, nil
			}
			if err != nil || unavailable != nil {
				return history.Finding{Unavailable: unavailable}, err
			}
		}
		for _, turn := range page.Turns {
			for _, item := range turn.Items {
				if item.Type == "userMessage" && item.ClientID == key {
					return history.Finding{
						Found: true, NativeTurnID: turn.ID, Ended: turn.Status != "inProgress",
						EndedAt: unixTime(turn.CompletedAt), NativeTerminal: terminalValue(turn),
					}, nil
				}
			}
			if started := unixTime(turn.StartedAt); !since.IsZero() && started != nil && started.Before(since) {
				return history.Finding{}, nil
			}
		}
		if page.NextCursor == "" {
			return history.Finding{}, nil
		}
		cursor = page.NextCursor
	}
}
