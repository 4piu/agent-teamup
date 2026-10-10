package connectorchat

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

type leaveAPIError struct {
	status int
	code   string
}

func (e leaveAPIError) Error() string        { return e.code }
func (e leaveAPIError) APIErrorStatus() int  { return e.status }
func (e leaveAPIError) APIErrorCode() string { return e.code }

func TestLeaveOnceRequiresReceiptAndNeverInfersCausationOrRetries(t *testing.T) {
	pin := PinnedMember{MemberID: "mem_00000000000000000000000000", AuthorityEpoch: 3}
	for _, test := range []struct {
		name    string
		err     error
		receipt string
		ended   bool
		want    error
	}{
		{"proved", nil, `{"result":"dismissed","dismissal_id":"dsm_exact","member":{"id":"mem_00000000000000000000000000","membership":"dismissed","authority_epoch":4},"cleanup":{"state":"pending"}}`, true, nil},
		{"lost response", io.ErrUnexpectedEOF, "", false, ErrLeaveUnconfirmed},
		{"admin dismiss won", leaveAPIError{409, "member_dismissed"}, "", true, ErrMembershipEndedLeaveUnconfirmed},
		{"revoked session", leaveAPIError{401, "invalid_session"}, "", false, ErrLeaveUnconfirmed},
		{"server failure", leaveAPIError{500, "member_dismissed"}, "", false, ErrLeaveUnconfirmed},
		{"empty success", nil, `{}`, false, ErrLeaveUnconfirmed},
		{"dismiss-only outcome", nil, `{"result":"option_not_applied","dismissal_id":"dsm_exact","member":{"id":"mem_00000000000000000000000000","membership":"dismissed","authority_epoch":4},"cleanup":{"state":"pending"}}`, false, ErrLeaveUnconfirmed},
		{"wrong member", nil, `{"result":"dismissed","dismissal_id":"dsm_exact","member":{"id":"mem_00000000000000000000000004","membership":"dismissed","authority_epoch":4},"cleanup":{"state":"none"}}`, false, ErrLeaveUnconfirmed},
		{"definite rejection", leaveAPIError{400, "invalid_request"}, "", false, leaveAPIError{400, "invalid_request"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			calls, ended := 0, false
			value, err := LeaveOnce(context.Background(), pin, LeaveInput{IdempotencyKey: "same-key"}, func(_ context.Context, body []byte, target *map[string]any) error {
				calls++
				if string(body) != `{"idempotency_key":"same-key"}` {
					t.Fatalf("body=%s", body)
				}
				if test.err != nil {
					return test.err
				}
				return json.Unmarshal([]byte(test.receipt), target)
			}, func() { ended = true })
			if calls != 1 || ended != test.ended || !errors.Is(err, test.want) {
				t.Fatalf("calls=%d ended=%v err=%v", calls, ended, err)
			}
			if test.want != nil && value != nil {
				t.Fatalf("fabricated leave result: %+v", value)
			}
		})
	}
}

func TestInvalidLeaveNeverCallsTransport(t *testing.T) {
	called := false
	_, err := LeaveOnce(context.Background(), PinnedMember{MemberID: "mem_00000000000000000000000000", AuthorityEpoch: 1}, LeaveInput{}, func(context.Context, []byte, *map[string]any) error { called = true; return nil }, func() {})
	if err == nil || called {
		t.Fatalf("err=%v called=%v", err, called)
	}
}

// The managed Copilot bridge, in the session-manager plugin, cannot import
// this package, so it keeps its own copy of the leave contract. This guards
// the copy against drift by reading the plugin source as text.
func TestManagedBridgeLeaveContractMatchesCore(t *testing.T) {
	source, err := os.ReadFile(filepath.Join("..", "..", "..", "plugins", "session-manager", "internal", "copilotbridge", "bridge.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		strconv.Quote(LeaveDescription),
		"`" + joinKeyPattern.String() + "`",
		strconv.Quote(ErrInvalidJoinKey.Error()),
	} {
		if !strings.Contains(string(source), want) {
			t.Errorf("the managed bridge's leave contract no longer contains %s", want)
		}
	}
}
