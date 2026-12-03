package worker

import (
	"context"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

func TestManagedLimitResumePolicy(t *testing.T) {
	for _, policy := range []string{"always", "mail", "never"} {
		for _, waiting := range []bool{false, true} {
			name := policy + "/empty"
			if waiting {
				name = policy + "/mail"
			}
			t.Run(name, func(t *testing.T) {
				actor, store, app, _, clock := autoresumeActor(t, runningLimitWorker(), func(options *ActorOptions) {
					options.LimitResumePolicy = func() string { return policy }
				})
				view := mustEvent(t, actor, ActorEvent{App: &adapter.Event{Kind: adapter.Limited}})
				if (view.Worker.ResumesAtUS == nil) != (policy == "never") {
					t.Fatalf("initial resume time: %#v", view.Worker.ResumesAtUS)
				}
				// A stale launch may not report the current worker's mail.
				mustEvent(t, actor, ActorEvent{LimitMailNonce: "stale"})
				if waiting {
					mustEvent(t, actor, ActorEvent{LimitMailNonce: "nonce"})
				}
				clock.advance(time.Minute)
				view = mustEvent(t, actor, ActorEvent{LimitResume: true})
				automatic := policy == "always" || policy == "mail" && waiting
				if automatic {
					if view.Worker.State != "running" {
						t.Fatalf("expected resume: %+v", view.Worker)
					}
				} else {
					persisted, err := store.loadWorker(context.Background(), view.Worker.MemberID)
					if err != nil || persisted.State != "limited" || persisted.ResumesAtUS != nil {
						t.Fatalf("expected manual retry: %+v, %v", persisted, err)
					}
					app.mu.Lock()
					notes := len(app.notes)
					app.mu.Unlock()
					if notes != 0 {
						t.Fatalf("automatic note count=%d, want 0", notes)
					}
					view = mustEvent(t, actor, ActorEvent{LimitResumeManual: true})
					if view.Worker.State != "running" {
						t.Fatalf("manual retry did not resume: %+v", view.Worker)
					}
				}
				app.mu.Lock()
				defer app.mu.Unlock()
				if len(app.notes) != 1 || app.notes[0] != limitResumeNote {
					t.Fatalf("resume notes: %v", app.notes)
				}
			})
		}
	}
}
