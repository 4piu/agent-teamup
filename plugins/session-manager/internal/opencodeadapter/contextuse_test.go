package opencodeadapter

import (
	"context"
	"encoding/json"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/opencode"
	"testing"
	"time"
)

func (f *fakeNative) Messages(context.Context, string, string, int) (opencode.MessagePage, error) {
	return opencode.MessagePage{}, nil
}

type contextNative struct {
	*fakeNative
	messages []json.RawMessage
}

func (n *contextNative) Messages(context.Context, string, string, int) (opencode.MessagePage, error) {
	return opencode.MessagePage{Records: n.messages}, nil
}

func TestContextuseOpenCodeLaunchAndStep(t *testing.T) {
	f := newFake()
	window := int64(64000)
	f.models[0].ContextWindow = &window
	n := &contextNative{fakeNative: f, messages: []json.RawMessage{json.RawMessage(`{"id":"msg_1b321e315001cr3fK4OWcqHtAB","type":"assistant","model":{"id":"model","providerID":"provider"},"tokens":{"input":1234,"output":7,"reasoning":0,"cache":{"read":0,"write":0}}}`)}}
	a := fakeAdapter(t, f)
	a.Launch = func(context.Context, opencode.LaunchOptions) (Native, error) { return n, nil }
	l := launch()
	events, err := a.Start(context.Background(), l)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Stop(context.Background(), l.Subject)
	gotContext := func() {
		t.Helper()
		select {
		case e := <-events:
			if e.Kind != adapter.Context || e.Context == nil || e.Context.UsedTokens != 1234 || e.Context.WindowTokens == nil || *e.Context.WindowTokens != 64000 {
				t.Fatalf("context event=%+v value=%+v", e, e.Context)
			}
		case <-time.After(time.Second):
			t.Fatal("no context event")
		}
	}
	event(t, events, adapter.Idle)
	gotContext()
	event(t, events, adapter.Limits)
	f.events <- opencode.ExecutionEvent{SessionID: sid, Kind: opencode.EventFrame, Raw: json.RawMessage(`{"id":"evt_1b321e32400169kNcDtVjmyquK","created":1794006704931,"type":"session.step.ended","data":{"sessionID":"` + sid + `","assistantMessageID":"msg_1b321e315001cr3fK4OWcqHtAB","finish":"stop","rawFinish":"stop","tokens":{"input":1234,"output":7,"reasoning":0,"cache":{"read":0,"write":0}},"cost":0}}`)}
	gotContext()
}

func TestContextuseOpenCodeCacheTokensAndUnknownWindow(t *testing.T) {
	raw := json.RawMessage(`{"type":"session.step.ended","data":{"tokens":{"input":1234,"output":7,"reasoning":999,"cache":{"read":2345,"write":3456}}}}`)
	got := openCodeStepContext(raw, nil)
	if got == nil || got.UsedTokens != 7035 || got.WindowTokens != nil {
		t.Fatalf("context=%+v", got)
	}
	if openCodeMessageContext(json.RawMessage(`{"type":"user","tokens":{"input":99,"cache":{"read":0,"write":0}}}`), nil) != nil {
		t.Fatal("user message supplied context")
	}
}
