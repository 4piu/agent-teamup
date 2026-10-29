package localroom

import (
	"context"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

func TestDeliveryHintRequiresAddressedTrueAndMissingBitIsDiagnostic(t *testing.T) {
	for _, tc := range []struct{ body, want string }{
		{`{"event_type":"message.accepted","resource_type":"message","addressed":true}`, "hint"},
		{`{"event_type":"message.accepted","resource_type":"message","addressed":false}`, ""},
		{`{"event_type":"message.accepted","resource_type":"message"}`, "schema"},
		{`{"event_type":"message.read_state.updated","resource_type":"message","addressed":true}`, ""},
	} {
		room := &Room{ctx: context.Background(), fenced: make(chan struct{}), session: session{generation: 1}}
		a := &deliveryActor{room: room, events: make(chan deliveryEvent, 2)}
		room.delivery = a
		if err := room.observeEvent(room.ctx, room.session, serverEvent{kind: "durable.event", id: "1", data: tc.body}); err != nil {
			t.Fatal(err)
		}
		select {
		case e := <-a.events:
			if e.kind != tc.want {
				t.Fatalf("event %q want %q", e.kind, tc.want)
			}
		default:
			if tc.want != "" {
				t.Fatalf("missing %q", tc.want)
			}
		}
	}
}

func TestDeliveryOwnLiveMemberPauseUsesOrdinaryMemberDocument(t *testing.T) {
	room := &Room{ctx: context.Background(), fenced: make(chan struct{}), session: session{generation: 1}, attachment: connectorchat.Attachment{MemberID: "own"}}
	a := &deliveryActor{room: room, events: make(chan deliveryEvent, 1)}
	room.delivery = a
	err := room.observeEvent(room.ctx, room.session, serverEvent{kind: "live.member", data: `{"id":"own","kind":"agent","membership":"active","mail_paused":true}`})
	if err != nil || !connectorchat.MailPaused(room) {
		t.Fatalf("pause=%v err=%v", connectorchat.MailPaused(room), err)
	}
	if e := <-a.events; e.kind != "state" {
		t.Fatal(e.kind)
	}
}
