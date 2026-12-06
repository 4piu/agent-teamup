package opencodeadapter

import (
	"context"
	"encoding/json"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/opencode"
	"testing"
	"time"
)

type reviewerContextModelNative struct {
	*fakeNative
	modelReads int
}

func (n *reviewerContextModelNative) ListModels(ctx context.Context) ([]opencode.ModelOption, error) {
	n.modelReads++
	return n.fakeNative.ListModels(ctx)
}

func TestReviewerContextuseWindowFollowsModelChange(t *testing.T) {
	for _, known := range []bool{true, false} {
		t.Run(map[bool]string{true: "known", false: "unknown"}[known], func(t *testing.T) {
			f := newFake()
			oldWindow, newWindow := int64(64000), int64(128000)
			f.models[0].ContextWindow = &oldWindow
			var nextWindow *int64
			if known {
				nextWindow = &newWindow
			}
			f.models = append(f.models, opencode.ModelOption{Model: "provider/next", ContextWindow: nextWindow})
			n := &reviewerContextModelNative{fakeNative: f}
			a := fakeAdapter(t, f)
			a.Launch = func(context.Context, opencode.LaunchOptions) (Native, error) { return n, nil }
			l := launch()
			events, err := a.Start(context.Background(), l)
			if err != nil {
				t.Fatal(err)
			}
			defer a.Stop(context.Background(), l.Subject)
			event(t, events, adapter.Idle)
			event(t, events, adapter.Limits)
			if err := a.SetModel(context.Background(), l.Subject, "provider/next", nil); err != nil {
				t.Fatal(err)
			}
			f.events <- opencode.ExecutionEvent{Kind: opencode.EventFrame, SessionID: sid, Raw: json.RawMessage(`{"type":"session.step.ended","data":{"tokens":{"input":1234,"cache":{"read":0,"write":0}}}}`)}
			select {
			case got := <-events:
				if got.Kind != adapter.Context || got.Context == nil || got.Context.UsedTokens != 1234 {
					t.Fatalf("context=%+v", got)
				}
				window := got.Context.WindowTokens
				if known && (window == nil || *window != newWindow) {
					t.Fatalf("after model switch: window=%v (value %v), want %d", window, func() any {
						if window == nil {
							return nil
						}
						return *window
					}(), newWindow)
				}
				if !known && window != nil {
					t.Fatalf("new model has no context window; inherited old model window %d", *window)
				}
			case <-time.After(time.Second):
				t.Fatal("no context event")
			}
			if n.modelReads != 1 {
				t.Fatalf("catalog read %d times, want once per launch", n.modelReads)
			}
		})
	}
}
