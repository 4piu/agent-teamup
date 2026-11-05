// Package adapter defines the frozen P6 seam between worker actors and apps.
package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"time"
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
	Subject     Subject
	Folder      string
	Template    map[string]json.RawMessage
	Model       string
	Effort      Effort
	Env         []string
	Autocompact *int64
}

type EventKind int

const (
	Idle EventKind = iota
	Busy
	Exited
	Error
	// Taken reports that the app took the prompt landed with RequestID into a
	// turn (host.md §8). It never repeats for a request.
	Taken
	Limited
	Limits
)

type Event struct {
	Kind      EventKind
	Err       error
	RequestID string
	ResetAt   time.Time
	Windows   []LimitWindow
	RawFrames []json.RawMessage
}

type LimitWindow struct {
	BucketID, BucketLabel, Slot, Kind string
	WindowMinutes                     int
	UsedPercent                       float64
	ResetsAt, ObservedAt              time.Time
	Source                            string
}

type Class int

const (
	Recoverable Class = iota
	AuthRequired
	QuotaExhausted
	SetupRequired
	ConversationUnavailable
)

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

var ErrUnsupported = errors.New("unsupported")

// UserActionError is a step failure the person can resolve; Text is shown
// as the command's failure text instead of the generic one.
type UserActionError struct {
	Text string
	Err  error
}

func (e *UserActionError) Error() string { return e.Err.Error() }
func (e *UserActionError) Unwrap() error { return e.Err }
