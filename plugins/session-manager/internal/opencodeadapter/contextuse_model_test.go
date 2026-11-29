package opencodeadapter

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/opencode"
)

type contextSwitchNative struct {
	*fakeNative
	confirmed *opencode.ModelRef
	err       error
}

func (n *contextSwitchNative) SwitchModel(context.Context, string, opencode.ModelRef) (opencode.Session, error) {
	return opencode.Session{Model: n.confirmed}, n.err
}

func TestContextuseWindowUsesConfirmedModel(t *testing.T) {
	for _, tc := range []struct {
		name      string
		confirmed *opencode.ModelRef
		fail      bool
		want      int64
	}{
		{"confirmed differs from request", &opencode.ModelRef{ProviderID: "provider", ID: "next"}, false, 128000},
		{"confirmed model absent from launch catalog", &opencode.ModelRef{ProviderID: "provider", ID: "uncatalogued"}, false, 0},
		{"confirmed model unknown", nil, false, 0},
		{"rejected switch retains current window", nil, true, 64000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old, next := int64(64000), int64(128000)
			n := &contextSwitchNative{fakeNative: newFake(), confirmed: tc.confirmed}
			if tc.fail {
				n.err = errors.New("switch refused")
			}
			a := &Adapter{native: n, contextWindow: &old, contextWindows: map[string]*int64{"provider/model": &old, "provider/next": &next}}
			err := a.SetModel(context.Background(), adapter.Subject{Value: sid}, "provider/model", nil)
			if (err != nil) != tc.fail {
				t.Fatal(err)
			}
			var got *adapter.ContextUsage
			a.observe(nil, func(e adapter.Event) {
				if e.Kind == adapter.Context {
					got = e.Context
				}
			}, opencode.ExecutionEvent{Kind: opencode.EventFrame, SessionID: sid, Raw: json.RawMessage(`{"type":"session.step.ended","data":{"tokens":{"input":1234,"cache":{"read":0,"write":0}}}}`)})
			if got == nil {
				t.Fatal("no context")
			}
			if tc.want == 0 {
				if got.WindowTokens != nil {
					t.Fatal("inherited another model window", *got.WindowTokens)
				}
			} else if got.WindowTokens == nil || *got.WindowTokens != tc.want {
				t.Fatalf("context=%+v; want window %d", got, tc.want)
			}
		})
	}
}
