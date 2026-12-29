// Package adapter defines the interface between worker actors and apps.
package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
)

type Subject struct{ Namespace, Value string }
type Effort = *string

type Capabilities struct {
	Models             []ModelChoice
	DefaultModel       *string
	DefaultEffort      Effort
	RemoveOptions      []string
	Compact, AbortTurn bool
	ChangeModel        bool
	Autocompact        *AutocompactRange
	Candidates         []Candidate
}
type AutocompactRange struct{ Min, Max int64 }
type ModelChoice struct {
	Model   string
	Efforts []string
}
type Candidate struct{ Conversation, Title, Folder string }

type Launch struct {
	Subject       Subject
	Folder        string
	Template      map[string]json.RawMessage
	Model         string
	Effort        Effort
	Env           []string
	Autocompact   *int64
	ReportProcess func(localruntime.ProcessIdentity) // receives the app identity captured at launch
	UsageFailure  func(error)                        // records a failed model-free usage read without changing worker state
}

func (l Launch) ReportOwnedProcess(native any) {
	if owned, ok := native.(interface{ ProcessIdentity() nativeprocess.Identity }); ok && l.ReportProcess != nil {
		identity := owned.ProcessIdentity()
		if identity.PID > 0 && identity.StartTicks > 0 {
			l.ReportProcess(localruntime.ProcessIdentity{PID: identity.PID, Started: identity.StartTicks})
		}
	}
}

type EventKind int

const (
	Idle EventKind = iota
	Busy
	Exited
	Error
	// Taken reports that the app took the prompt landed with RequestID into a
	// turn. It never repeats for a request.
	Taken
	// Limited reports that the turn just ended because the account is at its
	// usage limit; it replaces the Idle or Error that would end the turn.
	Limited
	// Limits reports the app's usage windows.
	Limits
	// Context replaces the current context observation; nil clears it.
	Context
	Activity // replaces the current activity without changing lifecycle state
	// Dropped reports that the turn ended without taking in the landing with
	// RequestID, so the mail stays unread and goes in a later turn.
	Dropped
	BackgroundTasks // replaces the count of native background tasks
)

type Event struct {
	BackgroundTasks int
	Activity        *string // Activity event: the current one-line native activity.
	Context         *ContextUsage
	// TraceNote on Idle, Limited or Error describes how the turn was judged; the host
	// traces it with worker/request identity without changing lifecycle behavior.
	TraceNote string
	Kind      EventKind
	// Failed marks an Idle that ends a turn the app reported as failed.
	// Err carries the app's error text for the host log.
	Failed    bool
	Err       error
	RequestID string
	// ResetAt is the end of the window that refused a Limited turn; zero when
	// not given.
	ResetAt time.Time
	// Windows is the full current set for Limits, replacing the last one.
	Windows []LimitWindow
	// RawFrames are the app's stream frames after the previous result (or
	// from process start) through this Limited turn's result, in order: at
	// most 256 KiB in all, the oldest dropped first beyond that.
	RawFrames []json.RawMessage
}

type ContextUsage struct {
	UsedTokens   int64
	WindowTokens *int64
}

// LimitWindow is one usage window an app reports.
type LimitWindow struct {
	BucketID      string
	BucketLabel   string
	Slot          string
	Kind          string // "five_hour" | "weekly" | "other"
	WindowMinutes int
	UsedPercent   float64
	ResetsAt      time.Time
	ObservedAt    time.Time
	Source        string
}

type Class int

const (
	Recoverable Class = iota
	AuthRequired
	QuotaExhausted
	SetupRequired
	ConversationUnavailable
	// ModelRefused: the app refused the worker's model (for OpenCode, a model
	// that is not paid for). The person changes the model.
	ModelRefused
)

// ModelRefusedError is an app's refusal of the chosen model; Message is the
// app's own text.
type ModelRefusedError struct{ Message string }

func (e *ModelRefusedError) Error() string { return e.Message }

// MaxCandidatesBound is the most conversations an app lists in a capability
// report, and the default of the max_candidates setting (SCALEHOST).
const MaxCandidatesBound = 200

// CandidateLimit is the number of list entries a read scans: the configured
// max_candidates, or MaxCandidatesBound when none is set.
func CandidateLimit(configured int) int {
	if configured < 1 || configured > MaxCandidatesBound {
		return MaxCandidatesBound
	}
	return configured
}

type Adapter interface {
	Commands(context.Context, Subject) ([]AppCommand, error)
	Send(context.Context, Subject, string) (SendResult, error)
	History(context.Context, Subject, string, HistoryQuery) (HistoryPage, error)
	ID() string
	Capabilities(ctx context.Context) (Capabilities, error)
	Candidates(ctx context.Context) ([]Candidate, error)
	Static() Capabilities
	Create(ctx context.Context, folder string, template map[string]json.RawMessage, model string, effort Effort) (Subject, error)
	Adopt(ctx context.Context, conversation string) (s Subject, folder string, err error)
	Start(ctx context.Context, l Launch) (<-chan Event, error)
	Attach(ctx context.Context, l Launch) (<-chan Event, error)
	Stop(ctx context.Context, s Subject) error
	DeleteSession(ctx context.Context, s Subject) error
	ArchiveSession(ctx context.Context, s Subject) error
	AbortTurn(ctx context.Context, s Subject) error
	Compact(ctx context.Context, s Subject) error
	SetModel(ctx context.Context, s Subject, model string, effort Effort) error
	ReadModel(ctx context.Context, s Subject) (model string, effort Effort, err error)
	Land(ctx context.Context, requestID, prompt string) error
	Classify(err error) Class
}

// ErrSignedOut means the app has no signed-in account and cannot run a turn.
var ErrSignedOut = errors.New("adapter: app is signed out")

var ErrUnsupported = errors.New("unsupported")

// UserActionError is a step failure the person can resolve; Text is shown
// as the command's failure text instead of the generic one.
type UserActionError struct {
	Text string
	Err  error
}

func (e *UserActionError) Error() string { return e.Err.Error() }
func (e *UserActionError) Unwrap() error { return e.Err }
