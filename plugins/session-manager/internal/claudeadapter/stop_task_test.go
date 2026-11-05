package claudeadapter

import (
	"context"
	"errors"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
)

type stopNative struct {
	*fakeNative
	err   error
	stops int
}

func (n *stopNative) AbortTurn(context.Context) error { n.stops++; return n.err }

func TestStopTaskOfferedAndNativeOutcomes(t *testing.T) {
	if !new(Adapter).Static().AbortTurn {
		t.Fatal("Claude Stop task is not offered")
	}
	for _, row := range []struct {
		name string
		err  error
		text string
	}{
		{"success", nil, ""},
		{"refused", &claude.ControllerError{Kind: claude.ErrorProtocol, Operation: "interrupt", Message: "not now"}, "Claude Code didn't stop the task: not now."},
		{"timeout", &claude.ControllerError{Kind: claude.ErrorTimeout, Operation: "interrupt", Cause: context.DeadlineExceeded}, "Claude Code didn't confirm that the task stopped."},
	} {
		t.Run(row.name, func(t *testing.T) {
			n := &stopNative{fakeNative: &fakeNative{done: make(chan struct{})}, err: row.err}
			subject := adapter.Subject{Namespace: Namespace, Value: "session"}
			a := &Adapter{native: n, subject: subject}
			err := a.AbortTurn(context.Background(), subject)
			if row.text == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else {
				var action *adapter.UserActionError
				if !errors.As(err, &action) || action.Text != row.text {
					t.Fatalf("error %#v (%v), want %q", action, err, row.text)
				}
			}
			if n.stops != 1 || len(n.calls) != 0 {
				t.Fatalf("interrupts=%d other calls=%v", n.stops, n.calls)
			}
		})
	}
}

func TestStopTaskDoesNotInterruptAnotherSubject(t *testing.T) {
	n := &stopNative{fakeNative: &fakeNative{done: make(chan struct{})}}
	a := &Adapter{native: n, subject: adapter.Subject{Namespace: Namespace, Value: "owned"}}
	if a.AbortTurn(context.Background(), adapter.Subject{Namespace: Namespace, Value: "other"}) == nil || n.stops != 0 {
		t.Fatal("interrupted a different subject")
	}
}
