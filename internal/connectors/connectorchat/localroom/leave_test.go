package localroom

import (
	"context"
	"errors"
	"io"
	"net/http"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

func TestRoomLeaveBypassesReconnectAndFencesOnlyOnEvidence(t *testing.T) {
	for _, lost := range []bool{true, false} {
		t.Run(map[bool]string{true: "lost", false: "receipt"}[lost], func(t *testing.T) {
			calls := 0
			room := testRoom(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.Method != http.MethodPost || r.URL.Path != "/v1/session:leave" || r.Header.Get("Authorization") != "TeamupSession ses_test" {
					t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
				}
				calls++
				if lost {
					return nil, io.ErrUnexpectedEOF
				}
				return responseWith(200, `{"result":"dismissed","dismissal_id":"dsm_test","member":{"id":"mem_00000000000000000000000000","authority_epoch":2,"membership":"dismissed"},"cleanup":{"state":"none"}}`), nil
			})})
			room.attachment.MemberID = "mem_00000000000000000000000000"
			room.connectSession = func(context.Context, Options) (*http.Client, error) {
				t.Fatal("leave retried through reconnect")
				return nil, nil
			}
			_, err := room.Leave(context.Background(), connectorchat.LeaveInput{IdempotencyKey: "leave"})
			if calls != 1 {
				t.Fatalf("calls=%d", calls)
			}
			if lost {
				if !errors.Is(err, connectorchat.ErrLeaveUnconfirmed) || room.closedErr() != nil {
					t.Fatalf("lost err=%v closed=%v", err, room.closedErr())
				}
			} else if err != nil || !errors.Is(room.closedErr(), ErrMemberDismissed) {
				t.Fatalf("proved err=%v closed=%v", err, room.closedErr())
			}
		})
	}
}
