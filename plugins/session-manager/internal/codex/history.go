package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Item views of thread/turns/list.
const (
	ItemsNotLoaded = "notLoaded"
	ItemsSummary   = "summary"
	ItemsFull      = "full"
)

// LiveNotificationRetention is how many notifications (of every method, all
// threads together) the controller keeps in memory. Live item observations
// older than that, and every observation from before the controller started,
// are not available.
const LiveNotificationRetention = maximumNotifications

// Unsupported is returned when the installed Codex answers method-not-found
// for a paged history method. The caller must not fall back to a whole-history
// read.
type Unsupported struct {
	Method string
	Cause  error
}

func (e *Unsupported) Error() string {
	return fmt.Sprintf("codex %s is not supported by the installed Codex", e.Method)
}
func (e *Unsupported) Unwrap() error { return e.Cause }

// IsThreadNotFound reports whether err is the server positively saying the
// native thread does not exist.
func IsThreadNotFound(err error) bool {
	native, ok := AsControllerError(err)
	if !ok || native.Kind != ErrorRPC {
		return false
	}
	message := strings.ToLower(native.Message)
	return strings.HasPrefix(message, "thread not found") || strings.HasPrefix(message, "no rollout found for thread id")
}

// UserInput is one part of a userMessage.
type UserInput struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// ThreadItem is one native item. Only the fields of the item types the
// history reader renders are decoded; every other type keeps its Type, ID and
// Raw bytes.
type ThreadItem struct {
	Type string
	ID   string
	// userMessage
	ClientID string
	Content  []UserInput
	// agentMessage
	Text  string
	Phase string
	// commandExecution
	Command          string
	CWD              string
	AggregatedOutput *string
	ExitCode         *int
	// commandExecution and mcpToolCall
	Status        string
	StartedAtMs   *int64
	DurationMs    *int64
	Server, Tool  string
	Arguments     json.RawMessage
	Result, Error json.RawMessage
	// Raw is the item exactly as the server sent it.
	Raw json.RawMessage
}

func (item *ThreadItem) UnmarshalJSON(data []byte) error {
	var wire struct {
		Type             string          `json:"type"`
		ID               string          `json:"id"`
		ClientID         *string         `json:"clientId"`
		Content          []UserInput     `json:"content"`
		Text             *string         `json:"text"`
		Phase            *string         `json:"phase"`
		Command          *string         `json:"command"`
		CWD              *string         `json:"cwd"`
		AggregatedOutput *string         `json:"aggregatedOutput"`
		ExitCode         *int            `json:"exitCode"`
		Status           *string         `json:"status"`
		StartedAtMs      *int64          `json:"startedAtMs"`
		DurationMs       *int64          `json:"durationMs"`
		Server           *string         `json:"server"`
		Tool             *string         `json:"tool"`
		Arguments        json.RawMessage `json:"arguments"`
		Result           json.RawMessage `json:"result"`
		Error            json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	text := func(value *string) string {
		if value == nil {
			return ""
		}
		return *value
	}
	present := func(raw json.RawMessage) json.RawMessage {
		if len(raw) == 0 || string(raw) == "null" {
			return nil
		}
		return raw
	}
	*item = ThreadItem{
		Type: wire.Type, ID: wire.ID, ClientID: text(wire.ClientID), Content: wire.Content,
		Text: text(wire.Text), Phase: text(wire.Phase), Command: text(wire.Command), CWD: text(wire.CWD),
		AggregatedOutput: wire.AggregatedOutput, ExitCode: wire.ExitCode, Status: text(wire.Status),
		StartedAtMs: wire.StartedAtMs, DurationMs: wire.DurationMs, Server: text(wire.Server), Tool: text(wire.Tool),
		Arguments: present(wire.Arguments), Result: present(wire.Result), Error: present(wire.Error),
		Raw: append(json.RawMessage(nil), data...),
	}
	return nil
}

// NativeTurn is one turn of thread/turns/list. Times are unix seconds, nil
// while the turn has not started or finished.
type NativeTurn struct {
	ID          string          `json:"id"`
	Status      string          `json:"status"`
	Error       json.RawMessage `json:"error"`
	StartedAt   *int64          `json:"startedAt"`
	CompletedAt *int64          `json:"completedAt"`
	ItemsView   string          `json:"itemsView"`
	Items       []ThreadItem    `json:"items"`
}

// FailureInfo returns the message and codexErrorInfo kind of a failed turn.
func (turn NativeTurn) FailureInfo() (message, kind string) {
	return Turn{Error: turn.Error}.FailureInfo()
}

// TurnPage is one native page of turns; NextCursor is empty after the last.
type TurnPage struct {
	Turns      []NativeTurn
	NextCursor string
}

// TurnItem is one thread/items/list row.
type TurnItem struct {
	TurnID        string     `json:"turnId"`
	Item          ThreadItem `json:"item"`
	StartedAtMs   *int64     `json:"startedAtMs"`
	CompletedAtMs *int64     `json:"completedAtMs"`
}

// ItemPage is one native page of items; NextCursor is empty after the last.
type ItemPage struct {
	Items      []TurnItem
	NextCursor string
}

// ListTurns reads one page of a thread's turns, newest first. It never
// resumes or loads the thread, so a thread the server has not loaded answers
// an empty page (see ThreadStatus). limit must be positive; view is one of
// ItemsNotLoaded, ItemsSummary, ItemsFull. The installed Codex lacking the
// method yields *Unsupported.
func (c *Controller) ListTurns(ctx context.Context, threadID, cursor string, limit int, view string) (TurnPage, error) {
	if !canonicalID.MatchString(threadID) {
		return TurnPage{}, errors.New("invalid exact thread ID")
	}
	if limit < 1 {
		return TurnPage{}, errors.New("turn page limit must be positive")
	}
	if view != ItemsNotLoaded && view != ItemsSummary && view != ItemsFull {
		return TurnPage{}, errors.New("unknown items view")
	}
	params := map[string]any{"threadId": threadID, "limit": limit, "sortDirection": "desc", "itemsView": view}
	if cursor != "" {
		params["cursor"] = cursor
	}
	var response struct {
		Data       []NativeTurn `json:"data"`
		NextCursor *string      `json:"nextCursor"`
	}
	if err := c.call(ctx, "thread/turns/list", params, &response, false); err != nil {
		return TurnPage{}, unsupportedOr(err, "thread/turns/list")
	}
	if response.Data == nil {
		return TurnPage{}, &ControllerError{Kind: ErrorProtocol, Method: "thread/turns/list", Message: "the turn page has no data", DefiniteNoEffect: true}
	}
	for _, turn := range response.Data {
		if turn.ID == "" || turn.Status == "" {
			return TurnPage{}, &ControllerError{Kind: ErrorProtocol, Method: "thread/turns/list", Message: "the turn page contains an invalid turn", DefiniteNoEffect: true}
		}
	}
	page := TurnPage{Turns: response.Data}
	if response.NextCursor != nil {
		page.NextCursor = *response.NextCursor
	}
	return page, nil
}

// ListItems reads one page of a turn's items, newest first. It never resumes
// or loads the thread. limit must be positive.
func (c *Controller) ListItems(ctx context.Context, threadID, turnID, cursor string, limit int) (ItemPage, error) {
	if !canonicalID.MatchString(threadID) {
		return ItemPage{}, errors.New("invalid exact thread ID")
	}
	if turnID == "" {
		return ItemPage{}, errors.New("turn ID is required")
	}
	if limit < 1 {
		return ItemPage{}, errors.New("item page limit must be positive")
	}
	params := map[string]any{"threadId": threadID, "turnId": turnID, "limit": limit, "sortDirection": "desc"}
	if cursor != "" {
		params["cursor"] = cursor
	}
	var response struct {
		Data       []TurnItem `json:"data"`
		NextCursor *string    `json:"nextCursor"`
	}
	if err := c.call(ctx, "thread/items/list", params, &response, false); err != nil {
		return ItemPage{}, unsupportedOr(err, "thread/items/list")
	}
	if response.Data == nil {
		return ItemPage{}, &ControllerError{Kind: ErrorProtocol, Method: "thread/items/list", Message: "the item page has no data", DefiniteNoEffect: true}
	}
	page := ItemPage{Items: response.Data}
	if response.NextCursor != nil {
		page.NextCursor = *response.NextCursor
	}
	return page, nil
}

// ThreadStatus reads the thread's metadata without its turns and returns the
// server's status type: notLoaded, idle, active or systemError. It does not
// resume or load the thread.
func (c *Controller) ThreadStatus(ctx context.Context, threadID string) (string, error) {
	thread, err := c.Read(ctx, threadID, false)
	if err != nil {
		return "", err
	}
	return thread.Status.Type, nil
}

func unsupportedOr(err error, method string) error {
	if native, ok := AsControllerError(err); ok && native.Kind == ErrorRPC && native.Code == -32601 {
		return &Unsupported{Method: method, Cause: err}
	}
	return err
}

// LiveItem is one item/started or item/completed notification.
type LiveItem struct {
	Sequence uint64
	// Method is item/started or item/completed.
	Method   string
	ThreadID string
	TurnID   string
	// Item is empty (Type "") when the notification carried no decodable item.
	Item ThreadItem
}

// LiveItems returns, oldest first, the item/started and item/completed
// notifications still retained for threadID. The controller retains the last
// LiveNotificationRetention notifications of all kinds and threads in memory;
// older ones, and any from before this controller started, are gone. It is
// read-only and does not consume anything from the notification stream.
func (c *Controller) LiveItems(threadID string) []LiveItem {
	c.mu.Lock()
	defer c.mu.Unlock()
	var items []LiveItem
	for _, event := range c.notificationHistory {
		if event.Method != "item/started" && event.Method != "item/completed" {
			continue
		}
		var params struct {
			ThreadID string          `json:"threadId"`
			TurnID   string          `json:"turnId"`
			Item     json.RawMessage `json:"item"`
		}
		if json.Unmarshal(event.Params, &params) != nil || params.ThreadID != threadID {
			continue
		}
		live := LiveItem{Sequence: event.Sequence, Method: event.Method, ThreadID: params.ThreadID, TurnID: params.TurnID}
		if len(params.Item) > 0 {
			_ = json.Unmarshal(params.Item, &live.Item)
		}
		items = append(items, live)
	}
	return items
}

// ErrNotLoadable reports a thread this controller never started or resumed, so
// it holds no settings to load it with.
var ErrNotLoadable = errors.New("the thread was not started or resumed by this controller")

// LoadThread loads a thread the server has unloaded, with exactly the settings
// this controller started or resumed it with, so nothing about the thread's
// behaviour changes. It starts no process and no turn. It is the way to make
// the server answer a history read for a thread that is not loaded.
func (c *Controller) LoadThread(ctx context.Context, threadID string) error {
	c.mu.Lock()
	options, ok := c.loadable[threadID]
	c.mu.Unlock()
	if !ok {
		return ErrNotLoadable
	}
	options.Config = copyConfig(options.Config)
	_, err := c.Resume(ctx, options)
	return err
}
