package codex

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/roomtest"
)

func TestCodexLeaveUsesOneRawRequest(t *testing.T) {
	for _, lost := range []bool{false, true} {
		t.Run(map[bool]string{false: "receipt", true: "lost"}[lost], func(t *testing.T) {
			wire := roomtest.NewWire()
			wire.Set("room", "POST", "/v1/sessions/agent", roomtest.Reply{Status: 201, Body: `{"room_instructions":` + codexEmptyRoomPolicyJSON + `,"session_handle":"ses_new","member":{"id":"mem_00000000000000000000000000","authority_epoch":1}}`})
			reply := roomtest.Reply{Status: 200, Body: `{"result":"dismissed","dismissal_id":"dsm_test","member":{"id":"mem_00000000000000000000000000","authority_epoch":2,"membership":"dismissed"},"cleanup":{"state":"none"}}`}
			if lost {
				reply.Err = io.ErrUnexpectedEOF
			}
			wire.Set("room", "POST", "/v1/session:leave", reply)
			room := testSharedCodexRoom(t, wire, nil)
			_, err := room.Leave(context.Background(), connectorchat.LeaveInput{IdempotencyKey: "leave"})
			if wire.Count("room", "POST", "/v1/session:leave") != 1 || wire.Count("room", "POST", "/v1/sessions/agent") != 1 {
				t.Fatal("leave retried or reattached")
			}
			for _, request := range wire.Requests() {
				if request.Path == "/v1/session:leave" && request.Authorization != "TeamupSession ses_new" {
					t.Fatalf("leave session = %q", request.Authorization)
				}
			}
			if lost {
				if !errors.Is(err, connectorchat.ErrLeaveUnconfirmed) || room.TerminalCause() != nil {
					t.Fatalf("err=%v cause=%v", err, room.TerminalCause())
				}
			} else if err != nil || !errors.Is(room.TerminalCause(), localroom.ErrMemberDismissed) {
				t.Fatalf("err=%v cause=%v", err, room.TerminalCause())
			}
		})
	}
}
