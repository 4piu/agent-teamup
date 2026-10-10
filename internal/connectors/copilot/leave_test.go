package copilot

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

func TestCopilotLeaveUsesOneRawRequest(t *testing.T) {
	for _, lost := range []bool{false, true} {
		t.Run(map[bool]string{false: "receipt", true: "lost"}[lost], func(t *testing.T) {
			var mu sync.Mutex
			calls := 0
			room := newTransportRoom(t, &instructionTransport{}, sharedRoomOptions{memberID: "mem_00000000000000000000000000"})
			setRoomTransport(t, room, ownerRoundTrip(func(r *http.Request) (*http.Response, error) {
				if r.Method != "POST" || r.URL.Path != "/v1/session:leave" {
					return (&instructionTransport{}).RoundTrip(r)
				}
				mu.Lock()
				calls++
				mu.Unlock()
				if r.Header.Get("Authorization") != "TeamupSession fixture-handle" {
					t.Errorf("leave used session %q", r.Header.Get("Authorization"))
				}
				if lost {
					return nil, io.ErrUnexpectedEOF
				}
				return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"result":"dismissed","dismissal_id":"dsm_test","member":{"id":"mem_00000000000000000000000000","authority_epoch":2,"membership":"dismissed"},"cleanup":{"state":"none"}}`))}, nil
			}))
			_, err := room.Leave(context.Background(), connectorchat.LeaveInput{IdempotencyKey: "leave"})
			mu.Lock()
			defer mu.Unlock()
			if calls != 1 || fixtureOf(t, room).bootstrapCount() != 1 {
				t.Fatalf("leave requests=%d bootstraps=%d", calls, fixtureOf(t, room).bootstrapCount())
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

func TestBridgeOwnerRejectsInvalidLeaveBeforeAttaching(t *testing.T) {
	bridge := ownerFixture(t)
	bridge.factory = func(context.Context, context.Context) (*copilotRoom, error) {
		t.Error("invalid leave attached bridge")
		return nil, errors.New("unexpected attachment")
	}
	for _, raw := range []string{`{}`, `null`, `{"idempotency_key":""}`, `{"idempotency_key":"leave","extra":true}`, `{"idempotency_key":"leave"} {}`} {
		if _, err := bridge.dispatch(context.Background(), "chat.leave", []byte(raw)); err == nil {
			t.Fatalf("bridge accepted %s", raw)
		}
	}
}
