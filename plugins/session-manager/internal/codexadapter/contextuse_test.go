package codexadapter

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter/adaptertest"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"testing"
	"time"
)

func TestContextuseCodexRecordedFrames(t *testing.T) {
	h := startHarness(t, codex.RateLimitsRead{}, nil)
	for _, tc := range []struct {
		last   string
		window string
		used   int64
		clear  bool
	}{
		{`{"totalTokens":15704,"inputTokens":15687,"cachedInputTokens":8064,"cacheWriteInputTokens":0,"outputTokens":17,"reasoningOutputTokens":9}`, "258400", 15704, false},
		{`{"inputTokens":0,"totalTokens":17726,"cachedInputTokens":0,"cacheWriteInputTokens":0,"outputTokens":0,"reasoningOutputTokens":0}`, "258400", 0, true},
		{`{"totalTokens":15704,"inputTokens":15687}`, "258400", 15704, false},
		{`{"totalTokens":13904,"inputTokens":13899}`, "null", 13904, false},
	} {
		h.send("thread/tokenUsage/updated", fmt.Sprintf(`{"threadId":%q,"turnId":%q,"tokenUsage":{"total":{"totalTokens":29608},"last":%s,"modelContextWindow":%s}}`, threadID, turnID, tc.last, tc.window))
		// The sentinel makes a missing context observation fail without a timeout.
		h.send("turn/started", startedParams())
		got := h.next()
		if got.Kind != adapter.Context {
			t.Fatalf("missing context event: %+v", got)
		}
		if tc.clear {
			if got.Context != nil {
				t.Fatal(got.Context)
			}
		} else {
			if got.Context == nil || got.Context.UsedTokens != tc.used {
				t.Fatalf("context=%+v", got.Context)
			}
			if tc.window == "null" {
				if got.Context.WindowTokens != nil {
					t.Fatal(got.Context)
				}
			} else if got.Context.WindowTokens == nil || *got.Context.WindowTokens != 258400 {
				t.Fatal(got.Context)
			}
		}
		if h.next().Kind != adapter.Busy {
			t.Fatal("lost sentinel")
		}
	}
}

type contextResumeNative struct{ *notifyingNative }

func (n *contextResumeNative) Resume(ctx context.Context, o codex.ResumeOptions) (codex.ControllerObservation, error) {
	n.notices <- codex.Notification{Sequence: 1, Method: "thread/tokenUsage/updated", Params: json.RawMessage(fmt.Sprintf(`{"threadId":%q,"tokenUsage":{"last":{"totalTokens":15704,"inputTokens":15687},"modelContextWindow":258400}}`, threadID))}
	return n.fakeNative.Resume(ctx, o)
}
func TestContextuseCodexResumeAlreadyQueuedFrame(t *testing.T) {
	n := &contextResumeNative{&notifyingNative{fakeNative: fake(), notices: make(chan codex.Notification, 1)}}
	a := &Adapter{Project: adaptertest.Project(t, "/project"), Launch: func(context.Context, codex.LaunchOptions) (Native, error) { return n, nil }}
	l := adapter.Launch{Subject: adapter.Subject{Namespace: "codex", Value: threadID}, Folder: "/folder"}
	events, err := a.Start(context.Background(), l)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Stop(context.Background(), l.Subject)
	for i := 0; i < 2; i++ {
		select {
		case e := <-events:
			if e.Kind == adapter.Context {
				if e.Context == nil || e.Context.UsedTokens != 15704 {
					t.Fatal(e.Context)
				}
				return
			}
		case <-time.After(time.Second):
			t.Fatal("lost resume context")
		}
	}
	t.Fatal("resume context never arrived")
}
