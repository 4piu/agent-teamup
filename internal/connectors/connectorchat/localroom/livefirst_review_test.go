package localroom

import (
	"context"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"testing"
)

func TestReviewerLiveFirstRefusesMissingAndNullDiscriminators(t *testing.T) {
	cases := map[string]string{
		"missing reset flag":             `{"members":[{"id":"mem_new"}],"runtime":{"state":"ready"}}`,
		"null reset flag":                `{"members":[{"id":"mem_new"}],"runtime":{"state":"ready"},"cursor_reset":null}`,
		"non-reset explicit null cursor": `{"members":[{"id":"mem_new"}],"runtime":{"state":"ready"},"cursor_reset":false,"cursor":null}`,
		"null body":                      `null`,
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			room := &Room{ctx: context.Background(), session: session{generation: 3}, eventCursor: 4, cursorSet: true}
			actor := &deliveryActor{room: room, events: make(chan deliveryEvent, 1)}
			room.delivery = actor
			room.contextSnapshot.Members = []connectorchat.Member{{ID: "mem_old"}}
			err := room.observeEvent(context.Background(), session{generation: 3}, serverEvent{id: "4", kind: "live.snapshot", data: data})
			if err == nil {
				t.Errorf("accepted invalid live snapshot %s", data)
			}
			if len(room.contextSnapshot.Members) != 1 || room.contextSnapshot.Members[0].ID != "mem_old" {
				t.Errorf("invalid snapshot replaced cached members: %+v", room.contextSnapshot.Members)
			}
			if room.eventCursor != 4 || !room.cursorSet {
				t.Errorf("invalid snapshot changed cursor")
			}
			select {
			case <-actor.events:
				t.Error("invalid snapshot woke delivery")
			default:
			}
		})
	}
}

func TestReviewerLiveFirstNonResetPreservesUnsetCursorAndIgnoresStaleGeneration(t *testing.T) {
	for _, stale := range []bool{false, true} {
		t.Run(map[bool]string{false: "current", true: "stale"}[stale], func(t *testing.T) {
			room := &Room{ctx: context.Background(), session: session{generation: 3}, eventCursor: 4, cursorSet: false}
			actor := &deliveryActor{room: room, events: make(chan deliveryEvent, 1)}
			room.delivery = actor
			room.contextSnapshot.Members = []connectorchat.Member{{ID: "mem_old"}}
			gen := uint64(3)
			if stale {
				gen = 2
			}
			source := room.session
			source.generation = gen
			err := room.observeEvent(context.Background(), source, serverEvent{id: "4", kind: "live.snapshot", data: `{"members":[{"id":"mem_new"}],"runtime":{"state":"ready"},"cursor_reset":false}`})
			if err != nil {
				t.Fatal(err)
			}
			want := "mem_new"
			if stale {
				want = "mem_old"
			}
			if len(room.contextSnapshot.Members) != 1 || room.contextSnapshot.Members[0].ID != want {
				t.Errorf("members=%+v", room.contextSnapshot.Members)
			}
			if room.eventCursor != 4 || room.cursorSet {
				t.Errorf("non-reset changed cursor: %d/%v", room.eventCursor, room.cursorSet)
			}
			select {
			case e := <-actor.events:
				if stale || e.kind != "state" {
					t.Errorf("unexpected delivery wake %q", e.kind)
				}
			default:
				if !stale {
					t.Error("current snapshot did not wake delivery")
				}
			}
		})
	}
}
