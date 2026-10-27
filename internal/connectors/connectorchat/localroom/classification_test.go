package localroom

import (
	"errors"
	"fmt"
	"testing"
)

type adapterAPIError struct {
	status int
	code   string
}

func (failure adapterAPIError) Error() string        { return "adapter API error" }
func (failure adapterAPIError) APIErrorStatus() int  { return failure.status }
func (failure adapterAPIError) APIErrorCode() string { return failure.code }

func TestAttachmentTerminalCauseSharesAdapterSentinels(t *testing.T) {
	for _, test := range []struct {
		code string
		want error
	}{
		{"not_enrolled", ErrNotEnrolled}, {"member_dismissed", ErrMemberDismissed}, {"managed_owned", ErrManagedOwned},
		{"replaced", ErrReplaced}, {"teamup_updated", ErrTeamupUpdated},
	} {
		for _, status := range []int{409, 400, 401, 503} {
			err := fmt.Errorf("wrapped: %w", adapterAPIError{status, test.code})
			if got := APIErrorCode(err); got != test.code {
				t.Fatalf("code = %q", got)
			}
			want := test.want
			if status != 409 {
				want = nil
			}
			if got := AttachmentTerminalCause(err); got != want {
				t.Fatalf("%s/%d: got %v, want %v", test.code, status, got, want)
			}
		}
	}
	if AttachmentTerminalCause(errors.New("HTTP 409 not_enrolled")) != nil {
		t.Fatal("error text was trusted")
	}
	if AttachmentTerminalCause(adapterAPIError{409, "revision_conflict"}) != nil {
		t.Fatal("unrelated conflict was terminal")
	}
}
