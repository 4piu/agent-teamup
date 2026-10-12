package codex

import (
	"errors"
	"testing"
)

// The candidate delete classifier matches only the probed answer for the
// exact thread; another thread's, another code's or a transport error is
// never absence.
func TestThreadAbsentMatchesOnlyTheExactProbedAnswer(t *testing.T) {
	const thread = "01a1303f-77b0-7353-9f2c-d9e2a4475319"
	absent := &ControllerError{Kind: ErrorRPC, Method: "thread/read", Code: -32600, Message: "thread not loaded: " + thread}
	if !ThreadAbsent(absent, thread) {
		t.Fatal("the probed answer was not classified")
	}
	for name, err := range map[string]error{
		"other thread": &ControllerError{Kind: ErrorRPC, Method: "thread/read", Code: -32600, Message: "thread not loaded: 01a1303f-0000-7000-8000-000000000000"},
		"other method": &ControllerError{Kind: ErrorRPC, Method: "thread/resume", Code: -32600, Message: "thread not loaded: " + thread},
		"transport":    &ControllerError{Kind: ErrorTransport, Method: "thread/read", Message: "response was lost"},
		"plain":        errors.New("thread not loaded: " + thread),
	} {
		if ThreadAbsent(err, thread) {
			t.Errorf("%s classified as absence", name)
		}
	}
}
