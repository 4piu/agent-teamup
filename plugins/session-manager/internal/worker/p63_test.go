package worker

import (
	"context"
	"testing"
)

func TestP63UnsupportedRemoveDoesNotStopOrRemove(t *testing.T) {
	ctx := context.Background()
	s, _ := openActorStore(t)
	defer s.Close()
	w := sampleWorker()
	w.State = "stopped"
	w.RunSwitch = "stopped"
	room := &actorRoom{}
	app := &actorApp{}
	a, err := NewReservedActor(ctx, s, w, app, room, ActorOptions{AppName: "OpenCode"})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	c := cmd("no-archive", "remove")
	c.Args = []byte(`{"conversation":"archive"}`)
	v := mustEvent(t, a, ActorEvent{Command: &c})
	if v.Worker.State != "stopped" {
		t.Fatalf("unsupported remove changed worker: %+v", v)
	}
	room.mu.Lock()
	defer room.mu.Unlock()
	o := room.results[c.ID]
	if o.Outcome != "refused" || o.Text != "OpenCode can't archive a conversation from Teamup." {
		t.Fatalf("outcome=%+v", o)
	}
}
