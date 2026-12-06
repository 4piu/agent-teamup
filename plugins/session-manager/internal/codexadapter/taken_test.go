package codexadapter

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter/adaptertest"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
)

func TestUserMessageItemOfOurThreadReportsTheLandingTaken(t *testing.T) {
	n := &notifyingNative{fakeNative: fake(), notices: make(chan codex.Notification)}
	a := &Adapter{Project: adaptertest.Project(t, "/project"), Launch: func(context.Context, codex.LaunchOptions) (Native, error) { return n, nil }}
	l := adapter.Launch{Subject: adapter.Subject{Namespace: "codex", Value: threadID}, Folder: "/folder"}
	events, err := a.Start(context.Background(), l)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Stop(context.Background(), l.Subject)
	next := func() adapter.Event {
		t.Helper()
		select {
		case e := <-events:
			return e
		case <-time.After(time.Second):
			t.Fatal("no native event")
		}
		return adapter.Event{}
	}
	if e := next(); e.Kind != adapter.Idle {
		t.Fatalf("%+v", e)
	}
	item := func(thread, kind, client string) codex.Notification {
		params, _ := json.Marshal(map[string]any{"threadId": thread, "item": map[string]any{"type": kind, "clientId": client}})
		return codex.Notification{Sequence: 1, Method: "item/started", Params: params}
	}
	// None of these is one of our landings in this thread.
	n.notices <- item("another-thread", "userMessage", "r1")
	n.notices <- item(threadID, "agentMessage", "r1")
	n.notices <- item(threadID, "userMessage", "")
	// The barrier: a turn notification is published after the items above were skipped.
	params, _ := json.Marshal(map[string]any{"threadId": threadID, "turn": codex.Turn{ID: turnID}})
	n.notices <- codex.Notification{Sequence: 2, Method: "turn/started", Params: params}
	if e := next(); e.Kind != adapter.Busy {
		t.Fatalf("an unrelated item produced %+v", e)
	}
	n.notices <- item(threadID, "userMessage", "r1")
	if e := next(); e.Kind != adapter.Taken || e.RequestID != "r1" {
		t.Fatalf("%+v", e)
	}
}
