package localroom

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func TestTerminalRefusalsKeepCanonicalCodesAfterFencing(t *testing.T) {
	for _, tc := range []struct {
		roomCode, code string
		cause          error
	}{
		{"member_dismissed", "not_a_member", ErrMemberDismissed},
		{"not_a_member", "not_a_member", ErrMemberDismissed},
		{"replaced", "replaced", ErrReplaced},
	} {
		t.Run(tc.roomCode, func(t *testing.T) {
			cause := AttachmentTerminalCause(&apiError{status: 409, code: tc.roomCode})
			if !errors.Is(cause, tc.cause) || APIErrorCode(cause) != tc.code {
				t.Fatalf("terminal cause=%v code=%q; want %q", cause, APIErrorCode(cause), tc.code)
			}
			room := testRoom(nil)
			t.Cleanup(func() { _ = room.Close(context.Background()) })
			room.markFenced(cause)
			if APIErrorCode(room.TerminalCause()) != tc.code {
				t.Fatal("fence lost canonical code")
			}
			err := fmt.Errorf("connector stopped: %w", room.closedErr())
			if !errors.Is(err, errClosed) || !errors.Is(err, tc.cause) || APIErrorCode(err) != tc.code {
				t.Fatalf("wrapped refusal=%v code=%q", err, APIErrorCode(err))
			}
			if cause.Error() != tc.cause.Error() || reconnectable(err) {
				t.Fatal("terminal wording or non-reconnect classification changed")
			}
		})
	}
}
