package codex

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

func TestCodexLeaveUsesOneRawRequest(t *testing.T) {
	for _, lost := range []bool{false, true} {
		t.Run(map[bool]string{false: "receipt", true: "lost"}[lost], func(t *testing.T) {
			calls := 0
			room := testHTTPRoom(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Method != "POST" || r.URL.Path != "/v1/session:leave" || r.Header.Get("Authorization") != "TeamupSession session" {
					t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
				}
				if lost {
					return nil, io.ErrUnexpectedEOF
				}
				return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"result":"dismissed","dismissal_id":"dsm_test","member":{"id":"mem_00000000000000000000000000","authority_epoch":2,"membership":"dismissed"},"cleanup":{"state":"none"}}`))}, nil
			})
			room.attachment.MemberID, room.attachment.AuthorityEpoch = "mem_00000000000000000000000000", 1
			room.bootstrapSession = func(context.Context) (*http.Client, bootstrapResponse, error) {
				t.Fatal("leave reconnected")
				return nil, bootstrapResponse{}, nil
			}
			_, err := room.Leave(context.Background(), connectorchat.LeaveInput{IdempotencyKey: "leave"})
			if calls != 1 {
				t.Fatalf("calls=%d", calls)
			}
			if lost {
				if !errors.Is(err, connectorchat.ErrLeaveUnconfirmed) || room.closedErr() != nil {
					t.Fatalf("err=%v closed=%v", err, room.closedErr())
				}
			} else if err != nil || !errors.Is(room.closedErr(), localroom.ErrMemberDismissed) {
				t.Fatalf("err=%v closed=%v", err, room.closedErr())
			}
		})
	}
}
