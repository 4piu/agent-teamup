package nativeprocess

import (
	"errors"
	"fmt"
	"testing"
)

func TestLaunchFailureProofDoesNotInferAbsenceFromAnError(t *testing.T) {
	cause := errors.New("launch failed")
	identity := Identity{PID: 100, GroupID: 100, StartTicks: 23, BootID: "boot"}
	for _, test := range []struct {
		name         string
		err          error
		never, known bool
	}{
		{"generic", cause, false, false},
		{"no start", WrapLaunchError(cause, false, Identity{}), true, false},
		{"started but unobserved", WrapLaunchError(cause, true, Identity{}), false, false},
		{"exact started identity", WrapLaunchError(cause, true, identity), false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			wrapped := fmt.Errorf("caller: %w", test.err)
			if !errors.Is(wrapped, cause) || NeverStarted(wrapped) != test.never {
				t.Fatalf("proof changed through wrapping: %v", wrapped)
			}
			got, ok := FailedLaunchIdentity(wrapped)
			if ok != test.known || (ok && got != identity) {
				t.Fatalf("identity=%+v known=%v", got, ok)
			}
		})
	}
	if WrapLaunchError(nil, false, Identity{}) != nil || NeverStarted(nil) {
		t.Fatal("successful launch acquired failure evidence")
	}
}
