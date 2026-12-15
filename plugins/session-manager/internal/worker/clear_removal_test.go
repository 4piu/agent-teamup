package worker

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

type clearRemovalCall struct {
	method, folder string
	subject        adapter.Subject
}

type clearRemovalApp struct {
	*actorApp
	offer     []string
	calls     []clearRemovalCall
	remove    func(context.Context) error
	createErr error
}

func (a *clearRemovalApp) Static() adapter.Capabilities {
	return adapter.Capabilities{RemoveOptions: a.offer}
}

func (a *clearRemovalApp) Create(ctx context.Context, folder string, template map[string]json.RawMessage, model string, effort adapter.Effort) (adapter.Subject, error) {
	if a.createErr != nil {
		return adapter.Subject{}, a.createErr
	}
	return a.actorApp.Create(ctx, folder, template, model, effort)
}

func (a *clearRemovalApp) recordRemoval(ctx context.Context, call clearRemovalCall) error {
	a.calls = append(a.calls, call)
	if a.remove != nil {
		return a.remove(ctx)
	}
	return nil
}

func (a *clearRemovalApp) ArchiveSession(ctx context.Context, subject adapter.Subject) error {
	return a.recordRemoval(ctx, clearRemovalCall{method: "archive", subject: subject})
}

func (a *clearRemovalApp) DeleteSession(ctx context.Context, subject adapter.Subject) error {
	return a.recordRemoval(ctx, clearRemovalCall{method: "delete", subject: subject})
}

type clearFolderRemovalApp struct{ *clearRemovalApp }

func (a *clearFolderRemovalApp) DeleteSessionInFolder(ctx context.Context, subject adapter.Subject, folder string) error {
	return a.recordRemoval(ctx, clearRemovalCall{method: "delete in folder", subject: subject, folder: folder})
}

func newClearStore(t *testing.T) (*HostStore, WorkerRecord) {
	t.Helper()
	s, _ := openActorStore(t)
	w := sampleWorker()
	w.RunSwitch, w.State, w.SubState = "run", "running", stringPtr("idle")
	w.SubjectNamespace, w.SubjectValue = stringPtr("claude"), stringPtr("old")
	w.Folder = t.TempDir()
	if err := s.save(context.Background(), &w, nil); err != nil {
		t.Fatal(err)
	}
	return s, w
}

func newClearActor(t *testing.T, s *HostStore, w WorkerRecord, app adapter.Adapter, room *actorRoom, starts, logs *[]string) *Actor {
	t.Helper()
	a, err := NewActor(context.Background(), s, w.MemberID, app, room, ActorOptions{
		AppName: "Test App",
		Log:     func(line string) { *logs = append(*logs, line) },
		StartApp: func(_ context.Context, worker WorkerRecord) (string, error) {
			*starts = append(*starts, value(worker.SubjectValue))
			return "nonce", nil
		},
		Wait: func(context.Context, time.Duration) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	return a
}

func joinClear(t *testing.T, a *Actor) {
	t.Helper()
	mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: "nonce", RoomJoined: true, Reachable: true}})
}

func TestClearRemovesOldConversationByAdapterOffer(t *testing.T) {
	for _, tc := range []struct {
		name        string
		offer       []string
		folderAware bool
	}{
		{"archive", []string{"keep", "archive", "delete"}, false},
		{"delete in folder", []string{"keep", "delete"}, true},
		{"delete", []string{"keep", "delete"}, false},
		{"keep", []string{"keep"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, w := newClearStore(t)
			fake := &clearRemovalApp{actorApp: &actorApp{}, offer: tc.offer}
			var app adapter.Adapter = fake
			var want []clearRemovalCall
			if tc.name != "keep" {
				want = []clearRemovalCall{{method: tc.name, subject: adapter.Subject{Namespace: "claude", Value: "old"}}}
			}
			if tc.folderAware {
				app = &clearFolderRemovalApp{fake}
				want[0].folder = w.Folder
			}
			room := &actorRoom{}
			var starts, logs []string
			a := newClearActor(t, s, w, app, room, &starts, &logs)
			mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("clear", "clear"))})
			joinClear(t, a)
			if !slices.Equal(fake.calls, want) {
				t.Errorf("removals = %+v, want %+v", fake.calls, want)
			}
			if result := room.results["clear"]; result.Outcome != "done" || result.Text != "" || len(result.Result) != 0 {
				t.Errorf("clear result = %+v, want done without text or result", result)
			}
		})
	}
}

func TestClearCompletesWhenOldConversationRemovalFails(t *testing.T) {
	for _, tc := range []struct {
		name   string
		remove func(context.Context) error
		detail string
	}{
		{"error", func(context.Context) error { return errors.New("delete refused\nadditional detail\rretry failed") }, `delete refused\nadditional detail\rretry failed`},
		{"timeout", func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		}, context.DeadlineExceeded.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, w := newClearStore(t)
			room := &actorRoom{}
			var starts, logs []string
			fake := &clearRemovalApp{actorApp: &actorApp{}, offer: []string{"keep", "delete"}, remove: tc.remove}
			a := newClearActor(t, s, w, fake, room, &starts, &logs)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if _, err := a.Handle(ctx, ActorEvent{Command: ptrCommand(cmd("clear", "clear"))}); err != nil {
				t.Fatal(err)
			}
			joinClear(t, a)
			if got := room.results["clear"]; got.Outcome != "done" || got.Text != "Test App couldn't remove the old conversation; it was kept." || len(got.Result) != 0 {
				t.Errorf("clear result = %+v", got)
			}
			if want := "Couldn't remove Test App's old conversation old: " + tc.detail + "."; !slices.Contains(logs, want) {
				t.Errorf("logs = %q, want line %q", logs, want)
			}
			if !slices.Equal(starts, []string{"new"}) {
				t.Errorf("started conversations = %q, want [new]", starts)
			}
		})
	}
}

func TestClearRetriesInterruptedOldConversationRemovalAfterRestart(t *testing.T) {
	ctx := context.Background()
	s, w := newClearStore(t)
	room := &actorRoom{}
	var starts, logs []string
	entered := make(chan struct{})
	app := &clearRemovalApp{actorApp: &actorApp{}, offer: []string{"keep", "delete"}, remove: func(ctx context.Context) error {
		close(entered)
		<-ctx.Done()
		return ctx.Err()
	}}
	a := newClearActor(t, s, w, app, room, &starts, &logs)
	reply, err := a.post(ctx, ActorEvent{Command: ptrCommand(cmd("clear", "clear"))})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case got := <-reply:
		t.Fatalf("clear returned without entering removal: %+v", got)
	case <-time.After(5 * time.Second):
		t.Fatal("clear did not reach removal")
	}
	a.Close()
	op, err := s.loadOperation(ctx, w.MemberID)
	if err != nil || op.Commit.State != "committed" || len(op.Steps) == 0 {
		t.Fatalf("after host stopped: %+v, %v", op, err)
	}
	step := op.Steps[len(op.Steps)-1]
	if step.Step != "remove_old" || step.Status != "pending" {
		t.Fatalf("after host stopped, last step = %+v", step)
	}
	app.remove = nil
	a = newClearActor(t, s, w, app, room, &starts, &logs)
	mustEvent(t, a, ActorEvent{Connected: true})
	joinClear(t, a)
	want := clearRemovalCall{method: "delete", subject: adapter.Subject{Namespace: "claude", Value: "old"}}
	if !slices.Equal(app.calls, []clearRemovalCall{want, want}) || room.results["clear"].Outcome != "done" || room.results["clear"].Text != "" {
		t.Fatalf("removals = %+v, result = %+v", app.calls, room.results["clear"])
	}
}

func TestClearLeavesOldConversationWhenCreateFails(t *testing.T) {
	s, w := newClearStore(t)
	room := &actorRoom{}
	var starts, logs []string
	app := &clearRemovalApp{actorApp: &actorApp{}, offer: []string{"keep", "archive", "delete"}, createErr: errors.New("create refused")}
	a := newClearActor(t, s, w, app, room, &starts, &logs)
	view := mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("clear", "clear"))})
	if len(app.calls) != 0 || room.rebinds != 0 || value(view.Worker.SubjectValue) != "old" || room.results["clear"].Outcome != "failed" {
		t.Fatalf("removals = %+v, rebinds = %d, worker = %+v, result = %+v", app.calls, room.rebinds, view.Worker, room.results["clear"])
	}
}

func TestClearKeepsConfirmedRemovalWhenItsDeadlineExpires(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		app := &clearRemovalApp{actorApp: &actorApp{}, offer: []string{"delete"}, remove: func(ctx context.Context) error {
			// The native removal succeeded, but the adapter returned after teardown.
			<-ctx.Done()
			return nil
		}}
		a := &Actor{app: app, options: ActorOptions{AppName: "Test App"}}
		op := operationRecord{Snapshot: json.RawMessage(`{"subject":{"namespace":"claude","value":"old"}}`)}
		warning, err := a.removeOldConversation(context.Background(), op, ".")
		if warning != nil || err != nil {
			t.Fatalf("confirmed removal produced a warning %q or error %v", value(warning), err)
		}
	})
}
