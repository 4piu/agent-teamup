// Package turnlogtest holds an in-memory turnlog.Recorder for tests.
package turnlogtest

import (
	"context"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/turnlog"
)

// FakeRecorder is an in-memory Recorder for tests of the boundaries that
// write to one. Its Calls keep the order in which the boundary wrote.
type FakeRecorder struct {
	mu        sync.Mutex
	Calls     []string
	Turns     map[string]*FakeTurn
	SubmitErr error
	OnSubmit  func()
	order     []string
	changed   chan struct{}
}

// FakeTurn is what the fake recorded for one turn.
type FakeTurn struct {
	Submission   turnlog.Submission
	NativeTurnID string
	Started      bool
	State        string
	Reason       string
	Message      string
	Terminal     *turnlog.Terminal
}

func NewFakeRecorder() *FakeRecorder {
	return &FakeRecorder{Turns: map[string]*FakeTurn{}, changed: make(chan struct{}, 64)}
}

func (f *FakeRecorder) note(call string) {
	f.Calls = append(f.Calls, call)
	select {
	case f.changed <- struct{}{}:
	default:
	}
}

func (f *FakeRecorder) Submit(_ context.Context, sub turnlog.Submission) (string, error) {
	f.mu.Lock()
	if f.SubmitErr != nil {
		err := f.SubmitErr
		f.mu.Unlock()
		return "", err
	}
	id := "trn_fake" + string(rune('a'+len(f.order)))
	f.order = append(f.order, id)
	f.Turns[id] = &FakeTurn{Submission: sub, State: "submitted"}
	f.note("submit")
	hook := f.OnSubmit
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	return id, nil
}

func (f *FakeRecorder) Admit(_ context.Context, id, nativeTurnID string, at time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	turn := f.Turns[id]
	turn.NativeTurnID = nativeTurnID
	turn.Started = turn.Started || !at.IsZero()
	f.note("admit")
	return nil
}

func (f *FakeRecorder) Reject(_ context.Context, id, reason string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Turns[id].State, f.Turns[id].Reason = "rejected", reason
	f.note("reject")
	return nil
}

func (f *FakeRecorder) Uncertain(_ context.Context, id, message string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Turns[id].Message = message
	f.note("uncertain")
	return nil
}

func (f *FakeRecorder) End(_ context.Context, id string, terminal turnlog.Terminal) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Turns[id].State, f.Turns[id].Terminal = "ended", &terminal
	f.note("end")
	return nil
}

func (f *FakeRecorder) Control(_ context.Context, _, kind, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("control:" + kind)
	return nil
}

// Only returns a copy of the single recorded turn, nil when there is not
// exactly one.
func (f *FakeRecorder) Only() *FakeTurn {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.order) != 1 {
		return nil
	}
	copied := *f.Turns[f.order[0]]
	if copied.Terminal != nil {
		terminal := *copied.Terminal
		copied.Terminal = &terminal
	}
	return &copied
}

// WaitFor blocks until the fake has seen the call or the wait expires.
func (f *FakeRecorder) WaitFor(call string, wait time.Duration) bool {
	deadline := time.After(wait)
	for {
		f.mu.Lock()
		for _, c := range f.Calls {
			if c == call {
				f.mu.Unlock()
				return true
			}
		}
		f.mu.Unlock()
		select {
		case <-f.changed:
		case <-deadline:
			return false
		}
	}
}

// Snapshot returns a copy of the call order.
func (f *FakeRecorder) Snapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.Calls...)
}

func (f *FakeRecorder) ControlTurn(_ context.Context, _, kind, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("controlturn:" + kind)
	return nil
}

func (f *FakeRecorder) Started(_ context.Context, id string, _ time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Turns[id].Started = true
	f.note("start")
	return nil
}
