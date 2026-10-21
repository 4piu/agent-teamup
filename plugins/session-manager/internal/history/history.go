// Package history reads a managed worker's native conversation history, one
// reader per harness, and describes it in one shape. It never copies a
// transcript: a reader looks at the harness's own record when asked, and what
// it cannot show is reported as unavailable, never as empty.
package history

import (
	"context"
	"errors"
	"time"
	"unicode/utf8"
)

const (
	// DefaultPageTurns and MaxPageTurns bound one page of turns; the maximum is
	// the measured read cost bound.
	DefaultPageTurns = 20
	MaxPageTurns     = 50
	// DefaultPreviewBytes cuts an item's text in a page.
	DefaultPreviewBytes = 16 << 10
)

// Target names the native conversation a reader looks at.
type Target struct {
	BindingID       string
	AdapterID       string
	NativeSessionID string
}

// Why a history cannot be shown.
const (
	// WorkerNotRunning: the history is read through the worker's live server.
	WorkerNotRunning = "worker_not_running"
	// NotLoaded: the harness has the conversation but has not loaded it.
	NotLoaded = "history_not_loaded"
	// UnsupportedVersion: the installed harness lacks the paged read.
	UnsupportedVersion = "unsupported_version"
	// FileMissing: the harness's history file is not there.
	FileMissing = "history_file_missing"
	// ReadFailed: the read itself failed.
	ReadFailed = "read_failed"
)

// Unavailable says a history cannot be shown, and why. The merged view shows
// it in place of the missing turns (never as an empty conversation).
type Unavailable struct {
	Code    string `json:"code"`
	Summary string `json:"summary"`
}

// Excerpt is text cut at a byte bound on a character boundary. Bytes is the
// full size, so a reader of the page knows how much was left out.
type Excerpt struct {
	Text      string `json:"text"`
	Truncated bool   `json:"truncated"`
	Bytes     int64  `json:"bytes"`
}

// NewExcerpt cuts text to at most limit bytes (zero means the default).
func NewExcerpt(text string, limit int) Excerpt {
	if limit <= 0 {
		limit = DefaultPreviewBytes
	}
	excerpt := Excerpt{Text: text, Bytes: int64(len(text))}
	if len(text) <= limit {
		return excerpt
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	excerpt.Text, excerpt.Truncated = text[:cut], true
	return excerpt
}

// ItemKind is what an item shows.
type ItemKind string

const (
	KindPrompt    ItemKind = "prompt"
	KindAssistant ItemKind = "assistant"
	KindTool      ItemKind = "tool"
	KindError     ItemKind = "error"
	KindCancelled ItemKind = "cancelled"
	// KindEmptyReply is a reply the harness recorded with no text and no tool
	// call. Derived reports whether the harness itself says so (false) or the
	// reader inferred it from a missing record (true).
	KindEmptyReply ItemKind = "empty_reply"
)

// Tool is one tool call with its arguments and result.
type Tool struct {
	Name string `json:"name"`
	// Status is running, completed, failed or unknown, as the harness records it.
	Status    string   `json:"status"`
	Arguments *Excerpt `json:"arguments,omitempty"`
	Result    *Excerpt `json:"result,omitempty"`
	ExitCode  *int     `json:"exit_code,omitempty"`
}

// Item is one thing that happened inside a native turn.
type Item struct {
	// ID is stable inside the native history; Item reads one whole by it.
	ID   string     `json:"id"`
	Kind ItemKind   `json:"kind"`
	At   *time.Time `json:"at,omitempty"`
	Text *Excerpt   `json:"text,omitempty"`
	// DisplayText is the manager's bounded presentation of a correlated
	// direct prompt. Text remains the native record for audit/item reads.
	DisplayText     *Excerpt `json:"display_text,omitempty"`
	HeaderUnmatched bool     `json:"header_unmatched,omitempty"`
	Tool            *Tool    `json:"tool,omitempty"`
	// Live marks an item that exists only as a live observation, not yet in
	// the stored history.
	Live bool `json:"live,omitempty"`
	// Derived marks a fact the reader inferred rather than read.
	Derived bool `json:"derived,omitempty"`
}

// Input is one submission that began, or joined, a native turn. Keys are every
// identifier the history carries for it that a turn record may have recorded
// (a Teamup input ID, a command UUID, a message ID, a direct-message ID).
type Input struct {
	Keys []string   `json:"keys"`
	At   *time.Time `json:"at,omitempty"`
	// Self marks a turn the harness started itself (a scheduled task), which
	// the manager did not submit.
	Self bool `json:"self,omitempty"`
}

// Turn is one native turn, newest page first.
type Turn struct {
	// Key is stable inside the native history (a Codex turn ID, a Claude
	// command UUID, a Copilot interaction ID, an OpenCode message ID).
	Key string `json:"key"`
	// NativeTurnID is the harness's own turn ID where it has one.
	NativeTurnID string     `json:"native_turn_id,omitempty"`
	Inputs       []Input    `json:"inputs"`
	Items        []Item     `json:"items"`
	StartedAt    *time.Time `json:"started_at,omitempty"`
	EndedAt      *time.Time `json:"ended_at,omitempty"`
	// Running is true when the history shows the turn unfinished.
	Running bool `json:"running"`
	// NativeTerminal is the harness's own end value when its history keeps one.
	NativeTerminal string `json:"native_terminal,omitempty"`
	// Notes are labels the view shows: derived_boundary, reply_answers_inputs_together.
	Notes []string `json:"notes,omitempty"`
	// OmittedItems is how many of the turn's earlier items the page leaves out because the turn alone does not fit
	// the result limit. Zero (absent) means every item is shown.
	OmittedItems int `json:"omitted_items,omitempty"`
}

// Page is one page of turns, newest first.
type Page struct {
	Turns      []Turn
	NextCursor string
	// Unavailable is set instead of Turns when the history cannot be shown.
	Unavailable *Unavailable
}

// ManyFinder is a reader that answers several keys of one session from a single scan of its history.
type ManyFinder interface {
	FindMany(ctx context.Context, target Target, keys []string, since time.Time) (map[string]Finding, error)
}

// Finding is a reader's answer for one native key.
type Finding struct {
	// Found is false only when the reader looked through the history it was
	// able to read and the key is not there. Cannot tell is Unavailable.
	Found        bool
	NativeTurnID string
	// AbsorbedInto is the key of the running turn that took this command into itself, when the history shows the key only as
	// a command absorbed mid-turn rather than as a turn of its own. Ended and EndedAt are then the absorbing turn's.
	AbsorbedInto string
	// Ended and EndedAt are set when the history shows the turn finished.
	Ended   bool
	EndedAt *time.Time
	// NativeTerminal is the raw end value when the history keeps one.
	NativeTerminal string
	// Gone is true when the harness positively reports the native session no
	// longer exists.
	Gone        bool
	Unavailable *Unavailable
}

var (
	// ErrItemNotFound: the item is not in the native history.
	ErrItemNotFound = errors.New("item not found")
	// ErrBadCursor: a cursor this reader did not issue.
	ErrBadCursor = errors.New("invalid cursor")
)

// UnavailableError is returned by Item (and may be by Page) when the history
// cannot be read at all; it carries the reason the view shows.
type UnavailableError struct{ Unavailable }

func (e UnavailableError) Error() string { return "history unavailable: " + e.Code }

// ItemTooLarge is returned by Item when the whole item exceeds the budget; the
// reply says so and gives the size.
type ItemTooLarge struct{ Bytes, Budget int64 }

func (e ItemTooLarge) Error() string { return "the item is larger than the response budget" }

// Reader reads one harness's native history. A reader never starts a server
// or a process to read.
type Reader interface {
	// Page returns up to limit turns, newest first, continuing from cursor
	// (empty starts at the newest). previewBytes cuts item text.
	Page(ctx context.Context, target Target, cursor string, limit, previewBytes int) (Page, error)
	// Item returns one item whole. It fails with ItemTooLarge when the item
	// is larger than budget bytes.
	Item(ctx context.Context, target Target, turnKey, itemID string, budget int64) (Item, error)
	// Find looks for a native key, newest first, no further back than since
	// (zero scans the whole history the reader can reach).
	Find(ctx context.Context, target Target, key string, since time.Time) (Finding, error)
}
