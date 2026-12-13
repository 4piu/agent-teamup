package worker

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

// archiveApp is an app whose Clear archives the conversation it leaves behind.
type archiveApp struct {
	*actorApp
	mu       sync.Mutex
	archived []string
	err      error
	offer    []string
}

func (a *archiveApp) Static() adapter.Capabilities {
	return adapter.Capabilities{RemoveOptions: a.offer}
}
func (a *archiveApp) ArchiveSession(_ context.Context, s adapter.Subject) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.archived = append(a.archived, s.Value)
	return a.err
}

// clearOnce runs a Clear of a running worker whose old conversation is "old" and returns the result and log.
func clearOnce(t *testing.T, app *archiveApp) (ActorView, []string) {
	t.Helper()
	ctx := context.Background()
	s, _ := openActorStore(t)
	w := sampleWorker()
	w.RunSwitch, w.State, w.SubState = "run", "running", stringPtr("idle")
	w.SubjectNamespace, w.SubjectValue = stringPtr("claude"), stringPtr("old")
	if err := s.save(ctx, &w, nil); err != nil {
		t.Fatal(err)
	}
	var logs []string
	options := ActorOptions{AppName: "Codex", Log: func(line string) { logs = append(logs, line) }, StartApp: func(context.Context, WorkerRecord) (string, error) { return "nonce", nil }, Wait: func(context.Context, time.Duration) error { return nil }}
	a, err := NewActor(ctx, s, w.MemberID, app, &actorRoom{}, options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	mustEvent(t, a, ActorEvent{Connected: true})
	if _, err := a.Handle(ctx, ActorEvent{Command: ptrCommand(cmd("clear", "clear"))}); err != nil {
		t.Fatal(err)
	}
	view := mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: "nonce", RoomJoined: true, Reachable: true}})
	return view, logs
}

func TestClearArchivesTheOldConversationWhereTheAppOffersIt(t *testing.T) {
	app := &archiveApp{actorApp: &actorApp{}, offer: []string{"keep", "archive", "delete"}}
	view, logs := clearOnce(t, app)
	if view.OperationID != "" || value(view.Worker.SubjectValue) != "new" || len(app.archived) != 1 || app.archived[0] != "old" || len(logs) != 1 {
		t.Fatal(view, app.archived, logs)
	}
}

func TestClearKeepsTheOldConversationWhereTheAppHasNoArchive(t *testing.T) {
	app := &archiveApp{actorApp: &actorApp{}, offer: []string{"keep"}}
	view, logs := clearOnce(t, app)
	if view.OperationID != "" || len(app.archived) != 0 || len(logs) != 1 {
		t.Fatal(view, app.archived, logs)
	}
}

func TestClearCarriesOnWhenArchivingFails(t *testing.T) {
	app := &archiveApp{actorApp: &actorApp{}, offer: []string{"keep", "archive"}, err: errors.New("thread already archived")}
	view, logs := clearOnce(t, app)
	want := "Couldn't archive Codex's old conversation old: thread already archived."
	if view.OperationID != "" || value(view.Worker.SubjectValue) != "new" || len(logs) != 2 || !strings.Contains(logs[1], want) {
		t.Fatal(view, logs)
	}
}

func TestPendingArchiveOldRunsAgainAfterARestart(t *testing.T) {
	in := pendingEffectInput{Step: journalStep{Step: "archive_old", Status: "pending"}}
	got, err := resolvePendingEffect(context.Background(), in, nil)
	if err != nil || got.Action != pendingNotDone {
		t.Fatal(got, err)
	}
}

// Clear's new conversation is named in the host log with its member, subject and folder.
func TestClearLogsTheConversationItCreated(t *testing.T) {
	app := &archiveApp{actorApp: &actorApp{}, offer: []string{"keep"}}
	_, logs := clearOnce(t, app)
	if want := "worker member: created conversation claude:new in ."; len(logs) != 1 || logs[0] != want {
		t.Fatalf("logs = %q, want one line %q", logs, want)
	}
}

// Create names the conversation it made in the host log, once.
func TestCreateLogsTheConversationItCreated(t *testing.T) {
	ctx := context.Background()
	s, _ := openActorStore(t)
	w := sampleWorker()
	if err := s.save(ctx, &w, nil); err != nil {
		t.Fatal(err)
	}
	var logs []string
	options := ActorOptions{AppName: "Codex", Log: func(line string) { logs = append(logs, line) }, StartApp: func(context.Context, WorkerRecord) (string, error) { return "nonce", nil }, Wait: func(context.Context, time.Duration) error { return nil }}
	a, err := NewActor(ctx, s, w.MemberID, &actorApp{}, &actorRoom{}, options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("create", "create"))})
	if want := "worker member: created conversation claude:new in ."; len(logs) != 1 || logs[0] != want {
		t.Fatalf("logs = %q, want one line %q", logs, want)
	}
}

// A folder name with a line break still gives one log line.
func TestCreateLogLineStaysOneLineForAFolderWithLineBreaks(t *testing.T) {
	ctx := context.Background()
	s, _ := openActorStore(t)
	w := sampleWorker()
	w.Folder = "/work/a\nb\rc"
	if err := s.save(ctx, &w, nil); err != nil {
		t.Fatal(err)
	}
	var logs []string
	options := ActorOptions{AppName: "Codex", Log: func(line string) { logs = append(logs, line) }, StartApp: func(context.Context, WorkerRecord) (string, error) { return "nonce", nil }, Wait: func(context.Context, time.Duration) error { return nil }}
	a, err := NewActor(ctx, s, w.MemberID, &actorApp{}, &actorRoom{}, options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("create", "create"))})
	// Starting in a folder that doesn't exist adds its own line; only ours is judged.
	want := `worker member: created conversation claude:new in /work/a\nb\rc`
	if len(logs) == 0 || logs[0] != want {
		t.Fatalf("logs = %q, want first line %q", logs, want)
	}
}
