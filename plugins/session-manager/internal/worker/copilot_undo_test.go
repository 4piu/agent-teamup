package worker

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

func TestCopilotUndoDeletesNewConversation(t *testing.T) {
	newSubject := adapter.Subject{Namespace: "copilot", Value: "new"}
	oldSubject := adapter.Subject{Namespace: "copilot", Value: "old"}
	for _, kind := range []string{"create", "clear"} {
		t.Run(kind, func(t *testing.T) {
			ctx := context.Background()
			store, _ := openActorStore(t)
			w := sampleWorker()
			w.Adapter = "copilot-acp"
			app := &copilotUndoApp{newSubject: newSubject}
			room := &actorRoom{}
			const rebindRefusal = "Another agent is already on this conversation."
			if kind == "clear" {
				w.RunSwitch, w.State, w.SubState = "run", "running", stringPtr("idle")
				w.SubjectNamespace, w.SubjectValue = &oldSubject.Namespace, &oldSubject.Value
				app.running = oldSubject
				// Clear only rolls back before its rebind commits.
				room.reportErr = &teamup.ResponseError{Status: 409, Code: "subject_conflict", Message: rebindRefusal}
			}
			if err := store.save(ctx, &w, nil); err != nil {
				t.Fatal(err)
			}
			const joinBound = time.Hour
			a, err := NewActor(ctx, store, w.MemberID, app, room, ActorOptions{
				AppName:     "Copilot",
				JoinTimeout: func() time.Duration { return joinBound },
				Wait:        func(context.Context, time.Duration) error { return nil },
			})
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close()

			view := mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("undo-copilot", kind))})
			wantText := rebindRefusal
			if kind == "create" {
				if view.Worker.LaunchNonce == nil {
					t.Fatal("Create did not start the new conversation")
				}
				mustEvent(t, a, ActorEvent{LinkLost: &LinkLost{Nonce: *view.Worker.LaunchNonce}})
				wantText = joinFailureText(joinBound)
			}
			result := resultOf(room, "undo-copilot")
			if result.Outcome != "failed" || result.Text != wantText {
				t.Fatalf("result = %+v, want only the operation failure %q", result, wantText)
			}
			if len(app.deleted) != 1 || app.deleted[0] != newSubject {
				t.Fatalf("deleted %v, want exactly the new conversation %v", app.deleted, newSubject)
			}
			if kind == "clear" && app.running != oldSubject {
				t.Fatalf("Clear rollback left %v running, want the previous conversation %v", app.running, oldSubject)
			}
		})
	}
}

type copilotUndoApp struct {
	actorApp
	newSubject adapter.Subject
	running    adapter.Subject
	deleted    []adapter.Subject
}

func (*copilotUndoApp) ID() string { return "copilot-acp" }

func (a *copilotUndoApp) Create(context.Context, string, map[string]json.RawMessage, string, adapter.Effort) (adapter.Subject, error) {
	return a.newSubject, nil
}

func (a *copilotUndoApp) Start(_ context.Context, launch adapter.Launch) (<-chan adapter.Event, error) {
	a.running = launch.Subject
	return nil, nil
}

func (a *copilotUndoApp) Stop(_ context.Context, subject adapter.Subject) error {
	if a.running == subject {
		a.running = adapter.Subject{}
	}
	return nil
}

func (a *copilotUndoApp) DeleteSession(_ context.Context, subject adapter.Subject) error {
	if a.running == subject {
		return errors.New("the conversation is still running")
	}
	a.deleted = append(a.deleted, subject)
	return nil
}
