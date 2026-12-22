package worker

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

// quitApp is a fake app whose Start can fail and whose classification is set
// by the test; a started app sends nothing until the test hands the actor an
// event.
type quitApp struct {
	actorApp
	startErr  error
	createErr error
}

func (*quitApp) ID() string { return "codex-app-server" }
func (a *quitApp) Create(ctx context.Context, folder string, template map[string]json.RawMessage, model string, effort adapter.Effort) (adapter.Subject, error) {
	if a.createErr != nil {
		return adapter.Subject{}, a.createErr
	}
	return a.actorApp.Create(ctx, folder, template, model, effort)
}
func (a *quitApp) Adopt(ctx context.Context, conversation string) (adapter.Subject, string, error) {
	if a.createErr != nil {
		return adapter.Subject{}, "", a.createErr
	}
	return a.actorApp.Adopt(ctx, conversation)
}
func (a *quitApp) Start(context.Context, adapter.Launch) (<-chan adapter.Event, error) {
	return nil, a.startErr
}

type quitLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *quitLog) add(s string) { l.mu.Lock(); l.lines = append(l.lines, s); l.mu.Unlock() }
func (l *quitLog) startFailures() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, line := range l.lines {
		if strings.Contains(line, "start failed") {
			out = append(out, line)
		}
	}
	return out
}

type quitFixture struct {
	a     *Actor
	s     *HostStore
	app   *quitApp
	room  *actorRoom
	clock *actorClock
	log   *quitLog
}

func newQuitFixture(t *testing.T, w WorkerRecord) *quitFixture {
	t.Helper()
	s, _ := openActorStore(t)
	if err := s.save(context.Background(), &w, nil); err != nil {
		t.Fatal(err)
	}
	f := &quitFixture{s: s, app: &quitApp{}, room: &actorRoom{}, clock: &actorClock{now: time.Unix(10, 0)}, log: &quitLog{}}
	a, err := NewActor(context.Background(), s, w.MemberID, f.app, f.room, ActorOptions{
		Now: f.clock.Now, Timer: f.clock.Timer, Wait: func(context.Context, time.Duration) error { return nil }, AppName: "Codex",
		JoinTimeout: func() time.Duration { return 120 * time.Second }, RecoveryWarning: func() time.Duration { return time.Hour },
		Log: f.log.add,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	f.a = a
	return f
}

func quitWorker(kind string) WorkerRecord {
	w := sampleWorker()
	w.Adapter = "codex-app-server"
	if kind == "clear" {
		namespace, value := "codex", "old"
		w.RunSwitch, w.State, w.SubState = "run", "running", stringPtr("idle")
		w.SubjectNamespace, w.SubjectValue = &namespace, &value
	}
	return w
}

const quitText = "Codex quit while starting. The details are in the host's log."

var refusedAsRoot = &adapter.AppExitError{Status: "exit status 1", Stderr: "refused as root"}

// An app that quits before the join is reported as having quit, and its own
// words reach the log once.
func TestAppQuitBeforeJoinUndoesWithTheQuitText(t *testing.T) {
	for _, kind := range []string{"create", "add_existing"} {
		t.Run(kind, func(t *testing.T) {
			f := newQuitFixture(t, quitWorker(kind))
			v := mustEvent(t, f.a, ActorEvent{Command: ptrCommand(cmd("quit", kind))})
			if v.Worker.LaunchNonce == nil {
				t.Fatalf("%s did not start the app: %+v", kind, v.Worker)
			}
			mustEvent(t, f.a, ActorEvent{App: &adapter.Event{Kind: adapter.Exited, Err: refusedAsRoot}})
			result := resultOf(f.room, "quit")
			if result.Outcome != "failed" || result.Text != quitText {
				t.Fatalf("result = %+v, want failed with %q", result, quitText)
			}
			want := "worker member: start failed: recoverable: exit status 1: refused as root"
			if got := f.log.startFailures(); len(got) != 1 || got[0] != want {
				t.Fatalf("log = %q, want exactly %q", got, want)
			}
			if _, err := f.s.loadWorker(context.Background(), "member"); !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("worker remains: %v", err)
			}
		})
	}
}

// Clear commits before it starts the app, so an exit before the join is
// recovery, as in start.
func TestAppQuitBeforeJoinAfterClearCommitRecovers(t *testing.T) {
	f := newQuitFixture(t, quitWorker("clear"))
	mustEvent(t, f.a, ActorEvent{Command: ptrCommand(cmd("quit", "clear"))})
	v := mustEvent(t, f.a, ActorEvent{App: &adapter.Event{Kind: adapter.Exited, Err: refusedAsRoot}})
	if result := resultOf(f.room, "quit"); result.Outcome != "done" || v.Worker.State != "recovering" {
		t.Fatalf("result = %+v, worker = %+v", result, v.Worker)
	}
	want := "worker member: start failed: recoverable: exit status 1: refused as root"
	if got := f.log.startFailures(); len(got) != 1 || got[0] != want {
		t.Fatalf("log = %q, want exactly %q", got, want)
	}
}

// In start the same event is recovery; the log line is written once per
// cycle.
func TestAppQuitBeforeJoinInStartRecoversAndLogsOnce(t *testing.T) {
	f := newQuitFixture(t, quitWorker("create"))
	mustEvent(t, f.a, ActorEvent{Command: ptrCommand(cmd("start", "start"))})
	v := mustEvent(t, f.a, ActorEvent{App: &adapter.Event{Kind: adapter.Exited, Err: refusedAsRoot}})
	if result := resultOf(f.room, "start"); result.Outcome != "done" || v.Worker.State != "recovering" {
		t.Fatalf("result = %+v, worker = %+v", result, v.Worker)
	}
	want := "worker member: start failed: recoverable: exit status 1: refused as root"
	if got := f.log.startFailures(); len(got) != 1 || got[0] != want {
		t.Fatalf("log = %q, want exactly %q", got, want)
	}
	f.clock.advance(time.Second)
	waitWorker(t, f.s, func(w WorkerRecord) bool { return w.LaunchNonce != nil })
	mustEvent(t, f.a, ActorEvent{App: &adapter.Event{Kind: adapter.Exited, Err: refusedAsRoot}})
	if got := f.log.startFailures(); len(got) != 1 {
		t.Fatalf("a second identical exit within 10 minutes logged again: %q", got)
	}
}

// Start returning an app exit is a quit too, not an unexpected error.
func TestStartErrorThatIsAnAppExitUndoesWithTheQuitText(t *testing.T) {
	f := newQuitFixture(t, quitWorker("create"))
	f.app.startErr = fmt.Errorf("start the app: %w", refusedAsRoot)
	mustEvent(t, f.a, ActorEvent{Command: ptrCommand(cmd("quit", "create"))})
	if result := resultOf(f.room, "quit"); result.Outcome != "failed" || result.Text != quitText {
		t.Fatalf("result = %+v, want failed with %q", result, quitText)
	}
}

// An exit whose other evidence is a needs-you shape gets that shape's text.
func TestAppQuitWithNeedsYouEvidenceKeepsItsText(t *testing.T) {
	f := newQuitFixture(t, quitWorker("create"))
	f.app.class = adapter.ConversationUnavailable
	mustEvent(t, f.a, ActorEvent{Command: ptrCommand(cmd("quit", "create"))})
	mustEvent(t, f.a, ActorEvent{App: &adapter.Event{Kind: adapter.Exited, Err: &adapter.AppExitError{Status: "exit status 1", Stderr: "gone", Err: errors.New("no conversation")}}})
	want, _ := needsYouText(conversationUnavailable, "Codex", "")
	if result := resultOf(f.room, "quit"); result.Outcome != "failed" || result.Text != want {
		t.Fatalf("result = %+v, want failed with %q", result, want)
	}
}

// A join timeout with the process alive, a managed link lost before the join,
// and a plain Start error keep their own texts.
func TestJoinTimeoutLinkLostAndPlainStartErrorKeepTheirTexts(t *testing.T) {
	join := "The app started but didn't connect to the room within 120 s."
	t.Run("deadline passes with the process alive", func(t *testing.T) {
		f := newQuitFixture(t, quitWorker("create"))
		mustEvent(t, f.a, ActorEvent{Command: ptrCommand(cmd("quit", "create"))})
		f.clock.advance(120 * time.Second)
		deadline := time.Now().Add(3 * time.Second)
		for resultOf(f.room, "quit").Outcome == "" && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		if result := resultOf(f.room, "quit"); result.Outcome != "failed" || result.Text != join {
			t.Fatalf("result = %+v, want failed with %q", result, join)
		}
	})
	t.Run("managed link lost before the join", func(t *testing.T) {
		f := newQuitFixture(t, quitWorker("create"))
		v := mustEvent(t, f.a, ActorEvent{Command: ptrCommand(cmd("quit", "create"))})
		mustEvent(t, f.a, ActorEvent{LinkLost: &LinkLost{Nonce: *v.Worker.LaunchNonce}})
		if result := resultOf(f.room, "quit"); result.Outcome != "failed" || result.Text != join {
			t.Fatalf("result = %+v, want failed with %q", result, join)
		}
	})
	t.Run("Start returns a plain error", func(t *testing.T) {
		f := newQuitFixture(t, quitWorker("create"))
		f.app.startErr = errors.New("boom")
		mustEvent(t, f.a, ActorEvent{Command: ptrCommand(cmd("quit", "create"))})
		result := resultOf(f.room, "quit")
		if result.Outcome != "failed" || result.Text != unexpectedText("create") {
			t.Fatalf("result = %+v, want failed with %q", result, unexpectedText("create"))
		}
	})
}

// The quit text sends the person to the host's log, so an app that quits in
// the short run Teamup makes to create or adopt a conversation has its words
// in the log too, once. A clear that fails that way keeps the unexpected text.
func TestAppQuitWhileSettingUpTheConversationLogsWhatTheTextPromises(t *testing.T) {
	want := "worker member: start failed: recoverable: exit status 1: refused as root"
	for _, kind := range []string{"create", "add_existing"} {
		t.Run(kind, func(t *testing.T) {
			f := newQuitFixture(t, quitWorker(kind))
			f.app.createErr = refusedAsRoot
			mustEvent(t, f.a, ActorEvent{Command: ptrCommand(cmd("quit", kind))})
			if result := resultOf(f.room, "quit"); result.Outcome != "failed" || result.Text != quitText {
				t.Fatalf("result = %+v, want failed with %q", result, quitText)
			}
			if got := f.log.startFailures(); len(got) != 1 || got[0] != want {
				t.Fatalf("log = %q, want exactly %q", got, want)
			}
		})
	}
	t.Run("clear", func(t *testing.T) {
		f := newQuitFixture(t, quitWorker("clear"))
		f.app.createErr = refusedAsRoot
		mustEvent(t, f.a, ActorEvent{Command: ptrCommand(cmd("quit", "clear"))})
		if result := resultOf(f.room, "quit"); result.Outcome != "failed" || result.Text != unexpectedText("clear") {
			t.Fatalf("result = %+v, want failed with %q", result, unexpectedText("clear"))
		}
	})
}
