// Package opencodehist reads a managed OpenCode worker's conversation from the
// worker's own live server. It never starts a server and never opens the
// harness's database file, which also holds credentials.
//
// The server lists a session's message records newest first. A record is one
// of: user (a submitted prompt), assistant (text and tool calls), idle (the
// agent loop went idle, with an outcome), and other kinds this reader ignores.
// A turn is the run of records from the first user record after one idle
// record up to and including the next idle record. One idle can close several
// user inputs (queued or steered ones), and then the turn lists every input.
//
// Partial turns. Records arrive newest first, so the closing idle of a turn is
// seen before its body and its first user record last, and a turn is complete
// only once the next older idle record (or the start of the history) has been
// seen. The reader therefore never emits a turn from a page boundary: it keeps
// reading further records until it has the requested number of complete turns,
// and the cursor it hands out names the closing idle record that begins the
// next turn plus the server cursor of the page that held it. A following page
// re-reads from that server cursor, skips the records newer than that idle
// record, and continues. No turn is split, and none is emitted twice. The
// newest turn may have no closing idle (it is running, or the server died);
// it is complete in the same sense once an older idle is seen.
package opencodehist

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/history"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/opencode"
)

// Notes a turn can carry.
const (
	NoteInputsTogether = "reply_answers_inputs_together"
	NoteNoTerminal     = "no_terminal_record"
)

// fetchRecords is the size of one read of the server. A turn that is larger
// takes several reads; the walk never gives up on a long turn.
var fetchRecords = 50

// Source is the live owned server of one worker. *opencode.Controller
// satisfies it.
type Source interface {
	// Messages reads one page of message records, newest first, from cursor
	// (empty is the newest). An unknown session is opencode.ErrSessionNotFound.
	Messages(ctx context.Context, sessionID, cursor string, limit int) (opencode.MessagePage, error)
	// SessionActive reports whether the session is running a turn now.
	SessionActive(ctx context.Context, sessionID string) (bool, error)
}

// UnavailableError is returned by Item when the history cannot be shown.
type UnavailableError = history.UnavailableError

// Reader implements history.Reader over a worker's live OpenCode server.
type Reader struct {
	source func(bindingID string) (Source, bool)
}

// New returns a reader. source finds the binding's live server; (nil, false)
// means the worker is not running, and then nothing is read.
func New(source func(bindingID string) (Source, bool)) *Reader { return &Reader{source: source} }

var _ history.Reader = (*Reader)(nil)

func notRunning() *history.Unavailable {
	return &history.Unavailable{Code: history.WorkerNotRunning, Summary: "native history available while the worker is running"}
}

func readFailed(err error) *history.Unavailable {
	return &history.Unavailable{Code: history.ReadFailed, Summary: "the OpenCode history could not be read: " + err.Error()}
}

func (r *Reader) open(target history.Target) (Source, *history.Unavailable) {
	if r == nil || r.source == nil {
		return nil, notRunning()
	}
	source, ok := r.source(target.BindingID)
	if !ok || source == nil {
		return nil, notRunning()
	}
	return source, nil
}

// cursor is what Page hands out: the server cursor of the page that held the
// closing idle record of the next turn, and that record's ID.
type cursor struct {
	Page string `json:"c"`
	From string `json:"f"`
}

func encodeCursor(c cursor) string {
	data, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(data)
}

func decodeCursor(text string) (cursor, error) {
	data, err := base64.RawURLEncoding.DecodeString(text)
	var c cursor
	if err != nil || json.Unmarshal(data, &c) != nil || c.From == "" {
		return cursor{}, history.ErrBadCursor
	}
	return c, nil
}

// Page returns up to limit complete turns, newest first.
func (r *Reader) Page(ctx context.Context, target history.Target, at string, limit, previewBytes int) (history.Page, error) {
	source, unavailable := r.open(target)
	if unavailable != nil {
		return history.Page{Unavailable: unavailable}, nil
	}
	if limit <= 0 {
		limit = history.DefaultPageTurns
	}
	limit = min(limit, history.MaxPageTurns)
	start := cursor{}
	if at != "" {
		var err error
		if start, err = decodeCursor(at); err != nil {
			return history.Page{}, err
		}
	}
	walk := newWalker(source, target.NativeSessionID, start)
	activity := &activity{source: source, session: target.NativeSessionID}
	var page history.Page
	for len(page.Turns) < limit {
		group, ok, err := walk.next(ctx)
		if err != nil {
			return failedPage(ctx, err)
		}
		if !ok {
			return page, nil
		}
		if turn, ok := buildTurn(ctx, group, previewBytes, activity); ok {
			page.Turns = append(page.Turns, turn)
		}
	}
	// The cursor names the next turn that has something to show.
	for {
		group, ok, err := walk.next(ctx)
		if err != nil {
			return failedPage(ctx, err)
		}
		if !ok {
			return page, nil
		}
		if renderable(group) {
			page.NextCursor = encodeCursor(cursor{Page: group[0].page, From: group[0].id})
			return page, nil
		}
	}
}

func failedPage(ctx context.Context, err error) (history.Page, error) {
	if ctx.Err() != nil {
		return history.Page{}, ctx.Err()
	}
	if errors.Is(err, history.ErrBadCursor) {
		return history.Page{}, err
	}
	if errors.Is(err, opencode.ErrSessionNotFound) {
		return history.Page{Unavailable: &history.Unavailable{Code: history.ReadFailed, Summary: "the native OpenCode session no longer exists"}}, nil
	}
	return history.Page{Unavailable: readFailed(err)}, nil
}

// Item returns one item whole. An item ID is a record ID, optionally followed
// by "/" and the item's place in the record.
func (r *Reader) Item(ctx context.Context, target history.Target, turnKey, itemID string, budget int64) (history.Item, error) {
	source, unavailable := r.open(target)
	if unavailable != nil {
		return history.Item{}, UnavailableError{Unavailable: *unavailable}
	}
	walk := newWalker(source, target.NativeSessionID, cursor{})
	for {
		group, ok, err := walk.next(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return history.Item{}, ctx.Err()
			}
			if errors.Is(err, opencode.ErrSessionNotFound) {
				return history.Item{}, history.ErrItemNotFound
			}
			return history.Item{}, UnavailableError{Unavailable: *readFailed(err)}
		}
		if !ok {
			return history.Item{}, history.ErrItemNotFound
		}
		if turnKeyOf(group) != turnKey {
			continue
		}
		for _, item := range buildItems(group, math.MaxInt32) {
			if item.ID != itemID {
				continue
			}
			if size := itemBytes(item); budget > 0 && size > budget {
				return history.Item{}, history.ItemTooLarge{Bytes: size, Budget: budget}
			}
			return item, nil
		}
		return history.Item{}, history.ErrItemNotFound
	}
}

func itemBytes(item history.Item) int64 {
	var size int64
	if item.Text != nil {
		size += item.Text.Bytes
	}
	if item.Tool != nil {
		if item.Tool.Arguments != nil {
			size += item.Tool.Arguments.Bytes
		}
		if item.Tool.Result != nil {
			size += item.Tool.Result.Bytes
		}
	}
	return size
}

// Find looks for the user message whose ID is key, newest first, no further
// back than since.
func (r *Reader) Find(ctx context.Context, target history.Target, key string, since time.Time) (history.Finding, error) {
	source, unavailable := r.open(target)
	if unavailable != nil {
		return history.Finding{Unavailable: unavailable}, nil
	}
	walk := newWalker(source, target.NativeSessionID, cursor{})
	for {
		group, ok, err := walk.next(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return history.Finding{}, ctx.Err()
			}
			if errors.Is(err, opencode.ErrSessionNotFound) {
				return history.Finding{Gone: true}, nil
			}
			return history.Finding{Unavailable: readFailed(err)}, nil
		}
		if !ok {
			return history.Finding{}, nil
		}
		for _, rec := range group {
			if rec.kind == "user" && rec.id == key {
				return finding(group), nil
			}
		}
		if !since.IsZero() && group[0].at != nil && group[0].at.Before(since) {
			return history.Finding{}, nil
		}
	}
}

func finding(group []record) history.Finding {
	found := history.Finding{Found: true}
	if group[0].kind == "idle" {
		found.Ended, found.EndedAt, found.NativeTerminal = true, group[0].at, group[0].outcome
	}
	return found
}

// record is the part of a message record this reader uses. Everything else in
// the record, and every record kind it does not know, is ignored.
type record struct {
	id      string
	kind    string
	at      *time.Time
	text    string
	outcome string
	finish  string
	failure *failure
	content []json.RawMessage
	// page is the server cursor of the page that held the record.
	page string
}

type failure struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

func (f *failure) text() string {
	if f == nil {
		return ""
	}
	if f.Message == "" {
		return f.Type
	}
	return f.Message
}

func parseRecord(raw json.RawMessage, page string) (record, bool) {
	var wire struct {
		ID      string `json:"id"`
		Type    string `json:"type"`
		Text    string `json:"text"`
		Outcome string `json:"outcome"`
		Finish  string `json:"finish"`
		Time    struct {
			Created int64 `json:"created"`
		} `json:"time"`
		Error   *failure          `json:"error"`
		Content []json.RawMessage `json:"content"`
	}
	if json.Unmarshal(raw, &wire) != nil || wire.ID == "" || wire.Type == "" {
		return record{}, false
	}
	rec := record{id: wire.ID, kind: wire.Type, text: wire.Text, outcome: wire.Outcome, finish: wire.Finish, failure: wire.Error, content: wire.Content, page: page}
	if wire.Time.Created > 0 {
		at := time.UnixMilli(wire.Time.Created).UTC()
		rec.at = &at
	}
	return rec, true
}

// walker yields the groups of records between idle records, newest first.
// A group is a closing idle record followed by the records older than it, up
// to (not including) the next older idle record. The first group of a walk
// from the newest record has no idle record when the turn is unfinished.
type walker struct {
	source  Source
	session string

	fetchFrom string // server cursor of the next read
	exhausted bool
	skipTo    string // records newer than this ID are dropped
	buffer    []record
	current   []record
}

func newWalker(source Source, session string, start cursor) *walker {
	return &walker{source: source, session: session, fetchFrom: start.Page, skipTo: start.From}
}

func (w *walker) pop(ctx context.Context) (record, bool, error) {
	for len(w.buffer) == 0 {
		if w.exhausted {
			return record{}, false, nil
		}
		page, err := w.source.Messages(ctx, w.session, w.fetchFrom, fetchRecords)
		if err != nil {
			return record{}, false, err
		}
		for _, raw := range page.Records {
			if rec, ok := parseRecord(raw, w.fetchFrom); ok {
				w.buffer = append(w.buffer, rec)
			}
		}
		if page.Next == "" || len(page.Records) == 0 {
			w.exhausted = true
		}
		w.fetchFrom = page.Next
		if w.skipTo != "" {
			// Drop the records newer than the cursor's idle record; newer
			// records may have been added since the cursor was issued, which
			// only moves the record further down this or a later page.
			for i, rec := range w.buffer {
				if rec.id == w.skipTo {
					w.buffer, w.skipTo = w.buffer[i:], ""
					break
				}
			}
			if w.skipTo != "" {
				w.buffer = nil
				if w.exhausted {
					return record{}, false, history.ErrBadCursor
				}
			}
		}
	}
	rec := w.buffer[0]
	w.buffer = w.buffer[1:]
	return rec, true, nil
}

// next returns the next group, newest first, or false at the oldest record.
func (w *walker) next(ctx context.Context) ([]record, bool, error) {
	for {
		rec, ok, err := w.pop(ctx)
		if err != nil {
			return nil, false, err
		}
		if !ok {
			group := w.current
			w.current = nil
			return group, len(group) > 0, nil
		}
		if rec.kind != "idle" {
			w.current = append(w.current, rec)
			continue
		}
		group := w.current
		w.current = []record{rec}
		if len(group) > 0 {
			return group, true, nil
		}
	}
}

// renderable reports whether a group holds a conversation: a user or an
// assistant record. Marker records alone (a model switch) are not a turn.
func renderable(group []record) bool {
	for _, rec := range group {
		if rec.kind == "user" || rec.kind == "assistant" {
			return true
		}
	}
	return false
}

// turnKeyOf is the ID of the first user record of the group, or of its first
// assistant record when the harness began the turn itself.
func turnKeyOf(group []record) string {
	key := ""
	for _, rec := range group { // newest first, so the last match is the oldest
		if rec.kind == "user" {
			key = rec.id
		}
	}
	if key != "" {
		return key
	}
	for _, rec := range group {
		if rec.kind == "assistant" {
			key = rec.id
		}
	}
	return key
}

// activity asks the server once, and only when a turn without a closing idle
// record needs it, whether the session is running.
type activity struct {
	source  Source
	session string
	asked   bool
	active  bool
	known   bool
}

func (a *activity) running(ctx context.Context) (active, known bool) {
	if !a.asked {
		a.asked = true
		value, err := a.source.SessionActive(ctx, a.session)
		a.active, a.known = value, err == nil
	}
	return a.active, a.known
}

func buildTurn(ctx context.Context, group []record, preview int, activity *activity) (history.Turn, bool) {
	if !renderable(group) {
		return history.Turn{}, false
	}
	turn := history.Turn{Key: turnKeyOf(group), Items: buildItems(group, preview)}
	chronological := make([]record, len(group))
	for i, rec := range group {
		chronological[len(group)-1-i] = rec
	}
	users := 0
	for _, rec := range chronological {
		if rec.kind != "user" {
			continue
		}
		users++
		turn.Inputs = append(turn.Inputs, history.Input{Keys: []string{rec.id}, At: rec.at})
	}
	if users == 0 {
		turn.Inputs = []history.Input{{Keys: []string{}, Self: true}}
	}
	if users > 1 {
		turn.Notes = append(turn.Notes, NoteInputsTogether)
	}
	for _, rec := range chronological {
		if rec.at != nil && (rec.kind == "user" || rec.kind == "assistant") {
			turn.StartedAt = rec.at
			break
		}
	}
	if group[0].kind == "idle" {
		turn.EndedAt, turn.NativeTerminal = group[0].at, group[0].outcome
		return turn, true
	}
	if active, known := activity.running(ctx); known {
		if active {
			turn.Running = true
		} else {
			turn.Notes = append(turn.Notes, NoteNoTerminal)
		}
	}
	return turn, true
}

func buildItems(group []record, preview int) []history.Item {
	var items []history.Item
	failed := false
	for i := len(group) - 1; i >= 0; i-- {
		rec := group[i]
		switch rec.kind {
		case "user":
			items = append(items, history.Item{ID: rec.id, Kind: history.KindPrompt, At: rec.at, Text: excerpt(rec.text, preview)})
		case "assistant":
			var more []history.Item
			more, failed = assistantItems(rec, preview, failed)
			items = append(items, more...)
		case "idle":
			if rec.outcome == "failed" && rec.failure != nil && !failed {
				items = append(items, history.Item{ID: rec.id + "/error", Kind: history.KindError, At: rec.at, Text: excerpt(rec.failure.text(), preview)})
			}
		}
	}
	return items
}

func assistantItems(rec record, preview int, failed bool) ([]history.Item, bool) {
	var items []history.Item
	for index, raw := range rec.content {
		var block struct {
			Type  string          `json:"type"`
			Text  string          `json:"text"`
			Name  string          `json:"name"`
			State json.RawMessage `json:"state"`
			Time  struct {
				Created int64 `json:"created"`
			} `json:"time"`
		}
		if json.Unmarshal(raw, &block) != nil {
			continue
		}
		id := rec.id + "/" + strconv.Itoa(index)
		switch block.Type {
		case "text":
			if block.Text != "" {
				items = append(items, history.Item{ID: id, Kind: history.KindAssistant, At: rec.at, Text: excerpt(block.Text, preview)})
			}
		case "tool":
			at := rec.at
			if block.Time.Created > 0 {
				created := time.UnixMilli(block.Time.Created).UTC()
				at = &created
			}
			items = append(items, history.Item{ID: id, Kind: history.KindTool, At: at, Tool: toolOf(block.Name, block.State, preview)})
		}
	}
	switch {
	case rec.failure != nil || rec.finish == "error":
		kind := history.KindError
		if rec.failure != nil && rec.failure.Type == "aborted" {
			kind = history.KindCancelled
		}
		item := history.Item{ID: rec.id + "/error", Kind: kind, At: rec.at}
		if rec.failure != nil {
			item.Text = excerpt(rec.failure.text(), preview)
		}
		items = append(items, item)
		if kind == history.KindError {
			failed = true
		}
	case len(rec.content) == 0 && rec.finish == "stop":
		items = append(items, history.Item{ID: rec.id + "/empty", Kind: history.KindEmptyReply, At: rec.at})
	}
	return items, failed
}

func toolOf(name string, raw json.RawMessage, preview int) *history.Tool {
	var state struct {
		Status   string            `json:"status"`
		Input    json.RawMessage   `json:"input"`
		Content  []json.RawMessage `json:"content"`
		Error    *failure          `json:"error"`
		Metadata struct {
			Exit *int `json:"exit"`
		} `json:"metadata"`
	}
	_ = json.Unmarshal(raw, &state)
	tool := &history.Tool{Name: name, ExitCode: state.Metadata.Exit}
	switch state.Status {
	case "running", "completed":
		tool.Status = state.Status
	case "error":
		tool.Status = "failed"
	default:
		tool.Status = "unknown"
	}
	if len(state.Input) > 0 && string(state.Input) != "null" {
		var compact bytes.Buffer
		text := string(state.Input)
		if json.Compact(&compact, state.Input) == nil {
			text = compact.String()
		}
		tool.Arguments = excerpt(text, preview)
	}
	var result strings.Builder
	for _, part := range state.Content {
		var piece struct {
			Text string `json:"text"`
		}
		if json.Unmarshal(part, &piece) == nil {
			result.WriteString(piece.Text)
		}
	}
	if result.Len() == 0 && state.Error != nil {
		result.WriteString(state.Error.text())
	}
	if result.Len() > 0 {
		tool.Result = excerpt(result.String(), preview)
	}
	return tool
}

func excerpt(text string, limit int) *history.Excerpt {
	value := history.NewExcerpt(text, limit)
	return &value
}
