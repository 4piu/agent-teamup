// Package turnlog holds the shapes of the manager's turn log: one metadata
// record per native prompt submission, written where the submission crosses
// the manager's driver or bridge. It never carries prompt or reply text; a
// direct message's payload lives in the store only while its delivery is
// pending or uncertain.
package turnlog

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"
)

// Trigger says where a submission came from.
type Trigger string

const (
	TriggerWake       Trigger = "wake"
	TriggerDirect     Trigger = "direct"
	TriggerOnboarding Trigger = "onboarding"
)

// State is the turn record's position in its state machine.
type State string

const (
	StatePending               State = "pending"
	StateSubmitted             State = "submitted"
	StateEnded                 State = "ended"
	StateRejected              State = "rejected"
	StateCancelledBeforeSubmit State = "cancelled_before_submit"
)

// Terminal reports whether no further transition can happen except pruning.
func (state State) Terminal() bool {
	return state == StateEnded || state == StateRejected || state == StateCancelledBeforeSubmit
}

// Disposition is how an ended turn finished.
type Disposition string

const (
	Completed      Disposition = "completed"
	Failed         Disposition = "failed"
	Cancelled      Disposition = "cancelled"
	TimedOut       Disposition = "timed_out"
	ConnectionLost Disposition = "connection_lost"
	Unmapped       Disposition = "unmapped"
)

// Valid reports whether the value is one of the six dispositions.
func (disposition Disposition) Valid() bool {
	switch disposition {
	case Completed, Failed, Cancelled, TimedOut, ConnectionLost, Unmapped:
		return true
	}
	return false
}

// Rejection reasons the manager itself records. A native or validation code
// is stored as the code the manager got.
const (
	ReasonCancelled     = "cancelled"
	ReasonWorkerRemoved = "worker_removed"
	// ReasonBusy is a harness's definite answer that it was running a turn.
	ReasonBusy = "native_busy"
)

// DeliveryUncertain is the error recorded on a submission whose native
// effect cannot be told after a restart. Only the same proven-idempotent ID
// may be sent again automatically (see the reconciler).
const DeliveryUncertain = "delivery_uncertain"

// Attempt states of a direct message's payload.
const (
	AttemptQueued     = "queued"
	AttemptAttempting = "attempting"
	AttemptAdmitted   = "admitted"
	AttemptUncertain  = "uncertain"
)

// ControlEvent is a control that acted on a turn that was still open.
type ControlEvent struct {
	Kind   string    `json:"kind"`
	At     time.Time `json:"at"`
	Result string    `json:"result"`
}

// Turn is one turn record. It has no prompt or reply text.
type Turn struct {
	Seq                   int64
	TurnID                string
	BindingID             string
	MemberID              string
	AdapterID             string
	NativeSessionID       string
	Trigger               Trigger
	DirectMessageID       string
	NativeInputID         string
	OnboardingCorrelation string
	AuthorMemberID        string
	TextSHA256            string
	TextBytes             int64
	NativeKey             string
	NativeTurnID          string
	SteeredInto           string
	ControlEvents         []ControlEvent
	State                 State
	Disposition           Disposition
	NativeTerminal        string
	Error                 string
	RejectReason          string
	CreatedAt             time.Time
	SubmittedAt           *time.Time
	StartedAt             *time.Time
	EndedAt               *time.Time
}

// Submission is a native prompt submission that is about to cross (or has
// crossed) the driver boundary. The text is digested by the caller's helper;
// the record never holds it.
type Submission struct {
	BindingID             string
	NativeSessionID       string
	Trigger               Trigger
	NativeInputID         string
	OnboardingCorrelation string
	// NativeKey is the per-harness correlation key derived from the input
	// ID: Codex and OpenCode and Copilot use their own keys, Claude its
	// command UUID.
	NativeKey  string
	TextSHA256 string
	TextBytes  int64
}

// Digest returns the lowercase SHA-256 hex digest and byte size of a text.
func Digest(text string) (string, int64) {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:]), int64(len(text))
}

// Terminal is the native end of a turn, with the mapped disposition.
type Terminal struct {
	Disposition    Disposition
	NativeTerminal string
	Error          string
	At             time.Time
}

// Recorder is what a driver or bridge writes to. A nil Recorder records
// nothing. Every method is safe to call more than once for the same turn.
type Recorder interface {
	// Submit records a submission as `submitted` before the native call and
	// returns its turn ID. A repeat of the same input returns the same turn.
	Submit(ctx context.Context, submission Submission) (turnID string, err error)
	// Admit records the native turn ID once the harness definitely took the
	// submission, and when the turn started.
	Admit(ctx context.Context, turnID, nativeTurnID string, at time.Time) error
	// Started records that the manager observed the turn running, with no
	// claim that the harness admitted it (an ACP prompt has no admission
	// before its result). It makes the turn the worker's active turn.
	Started(ctx context.Context, turnID string, at time.Time) error
	// Reject records that the submission definitely had no native effect.
	Reject(ctx context.Context, turnID, reason string) error
	// Uncertain keeps the turn submitted and records the fault.
	Uncertain(ctx context.Context, turnID, message string) error
	// End records the native terminal value.
	End(ctx context.Context, turnID string, terminal Terminal) error
	// Control appends a control event to the worker's active turn: the one
	// running now, and any submission that joined it. A queued, stale or
	// uncertain record is not the active turn and gets nothing.
	Control(ctx context.Context, bindingID, kind, result string) error
	// ControlTurn appends a control event to one named turn the caller knows
	// to be the one it acted on.
	ControlTurn(ctx context.Context, turnID, kind, result string) error
}

// Safe lets a caller treat a nil Recorder as one that records nothing.
func Safe(recorder Recorder) Recorder {
	if recorder == nil {
		return nopRecorder{}
	}
	return recorder
}

type nopRecorder struct{}

func (nopRecorder) Submit(context.Context, Submission) (string, error)        { return "", nil }
func (nopRecorder) Admit(context.Context, string, string, time.Time) error    { return nil }
func (nopRecorder) Started(context.Context, string, time.Time) error          { return nil }
func (nopRecorder) Reject(context.Context, string, string) error              { return nil }
func (nopRecorder) Uncertain(context.Context, string, string) error           { return nil }
func (nopRecorder) End(context.Context, string, Terminal) error               { return nil }
func (nopRecorder) Control(context.Context, string, string, string) error     { return nil }
func (nopRecorder) ControlTurn(context.Context, string, string, string) error { return nil }

const idAlphabet = "0123456789abcdefghjkmnpqrstvwxyz"

// NewID returns prefix_<26 characters>: a 128-bit random value in Teamup's
// Crockford encoding, whose two padding bits are zero (so the final symbol is
// one of 0 4 8 c g m r w).
func NewID(prefix string) (string, error) {
	var entropy [16]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return "", errors.New("generate identifier")
	}
	// 130 bits: the 128-bit value followed by two zero bits.
	out := make([]byte, 26)
	bits := 0
	var accumulator uint32
	index := 0
	for _, b := range entropy {
		accumulator = accumulator<<8 | uint32(b)
		bits += 8
		for bits >= 5 {
			out[index] = idAlphabet[(accumulator>>(bits-5))&0x1f]
			index++
			bits -= 5
		}
	}
	// The last 3 data bits plus two zero bits.
	out[index] = idAlphabet[(accumulator<<(5-bits))&0x1f]
	return prefix + "_" + string(out), nil
}

// ValidID reports whether value is prefix_<26> with the canonical padding.
func ValidID(prefix, value string) bool {
	if len(value) != len(prefix)+27 || value[:len(prefix)+1] != prefix+"_" {
		return false
	}
	for _, character := range value[len(prefix)+1:] {
		if !containsRune(idAlphabet, character) {
			return false
		}
	}
	return containsRune("048cgmrw", rune(value[len(value)-1]))
}

func containsRune(set string, r rune) bool {
	for _, c := range set {
		if c == r {
			return true
		}
	}
	return false
}

// SessionState is what the native history says about the recorded session.
type SessionState string

const (
	SessionPresent  SessionState = "present"
	SessionGone     SessionState = "gone"
	SessionReplaced SessionState = "replaced"
	SessionUnknown  SessionState = "unknown"
)

// Finding is a reader's answer for one turn's native key.
type Finding struct {
	Found        bool
	NativeTurnID string
	// Terminal is set when the native history shows the turn's end; nil
	// means found but not (yet) ended.
	Terminal *Terminal
	Session  SessionState
	// AbsorbedInto is the key of the running native turn that took this command into itself, when the history shows the
	// key only that way. The record then settles with that turn.
	AbsorbedInto string
}

// Finder looks for a recorded turn's native key in its recorded native
// session. An error means "could not tell": nothing is settled on it.
type Finder interface {
	Find(ctx context.Context, turn Turn) (Finding, error)
}

// ManyFinder is a Finder that can look up several turn records of one native session in a single scan. It answers by
// turn ID; a turn it cannot tell about is missing from the map, or its entry is the error.
type ManyFinder interface {
	Finder
	FindMany(ctx context.Context, turns []Turn) (map[string]FindResult, error)
}

// FindResult is one record's answer from FindMany: a finding, or the reason the reader could not tell.
type FindResult struct {
	Finding Finding
	Err     error
}

// ResendOutcome is the result of sending a kept payload again.
type ResendOutcome int

const (
	ResendAdmitted ResendOutcome = iota + 1
	ResendRejected
	ResendUncertain
)

// Resender sends a kept direct message again with the same native ID. Only a
// harness whose duplicate ID is proven idempotent (OpenCode) has one.
type Resender interface {
	Resend(ctx context.Context, turn Turn, text string) (outcome ResendOutcome, nativeTurnID, detail string, err error)
}

// Reconciliation names the readers a restart uses, by adapter ID.
type Reconciliation struct {
	Finders   map[string]Finder
	Resenders map[string]Resender
}

// ReconcileReport counts what a restart settled.
type ReconcileReport struct {
	Settled, Ended, Resent, Uncertain, Cancelled int
}
