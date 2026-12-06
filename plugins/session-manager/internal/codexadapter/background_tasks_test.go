package codexadapter

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter/adaptertest"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
)

// Replays the relevant notifications from codex-wire.jsonl in the AT-459
// probe (dev-notes c724816). The detached shell launcher counts only until its
// own completion, before the longer command and background agent start.
func TestBackgroundTasksCodexReplay(t *testing.T) {
	const root = "01a23976-4914-7e31-8c97-901b1b06e9d7"
	n := &notifyingNative{fakeNative: fake(), notices: make(chan codex.Notification, 32)}
	n.thread.ID = root
	a := &Adapter{Project: adaptertest.Project(t, "/project"), Launch: func(context.Context, codex.LaunchOptions) (Native, error) { return n, nil }}
	subject := adapter.Subject{Namespace: "codex", Value: root}
	events, err := a.Start(context.Background(), adapter.Launch{Subject: subject, Folder: "/folder"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Stop(context.Background(), subject) })
	file, err := os.Open("testdata/at459-wire.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var record struct {
			Line  uint64
			Frame codex.Notification
		}
		if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
			t.Fatal(err)
		}
		record.Frame.Sequence = record.Line
		n.notices <- record.Frame
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	// A root event after the recording drains every preceding notification.
	n.notices <- codex.Notification{Sequence: 109, Method: "turn/started", Params: json.RawMessage(`{"threadId":"` + root + `","turn":{"id":"marker","status":"inProgress"}}`)}
	type observation struct {
		kind  adapter.EventKind
		count int
	}
	want := []observation{
		{adapter.Idle, 0}, {adapter.Busy, 0},
		{adapter.BackgroundTasks, 1}, {adapter.BackgroundTasks, 0},
		{adapter.BackgroundTasks, 1}, {adapter.BackgroundTasks, 2},
		{adapter.Idle, 0},
		{adapter.BackgroundTasks, 1}, {adapter.BackgroundTasks, 0},
		{adapter.Busy, 0},
	}
	var got []observation
	busy := 0
	timeout := time.NewTimer(2 * time.Second)
	defer timeout.Stop()
	for {
		select {
		case e := <-events:
			switch e.Kind {
			case adapter.BackgroundTasks, adapter.Idle, adapter.Busy:
				got = append(got, observation{e.Kind, e.BackgroundTasks})
			case adapter.Error, adapter.Exited:
				t.Fatalf("unexpected lifecycle event: %+v", e)
			}
			if e.Kind == adapter.Busy {
				busy++
				if busy == 2 {
					if !slices.Equal(got, want) {
						t.Fatalf("observations = %v, want %v", got, want)
					}
					return
				}
			}
		case <-timeout.C:
			t.Fatalf("no marker; got %v, want %v", got, want)
		}
	}
}

func TestBackgroundTasksCodexChildCompletionOrder(t *testing.T) {
	const root = "root"
	spawn := func(statusA, statusB string) string {
		return `{"item":{"type":"collabAgentToolCall","id":"spawn","tool":"spawnAgent","status":"completed","receiverThreadIds":["a","b"],"agentsStates":{"a":{"status":"` + statusA + `"},"b":{"status":"` + statusB + `"}}}}`
	}
	var tracker backgroundTasks
	for _, step := range []struct {
		method, thread, params string
		want                   int
	}{
		{"turn/completed", "a", `{"turn":{"status":"completed"}}`, 0},
		{"item/completed", root, spawn("running", "pendingInit"), 1},
		{"turn/completed", "unrelated", `{"turn":{"status":"completed"}}`, 1},
		{"turn/completed", "b", `{"turn":{"status":"interrupted"}}`, 0},
		{"item/completed", root, spawn("running", "pendingInit"), 0},
	} {
		tracker.observe(codex.Notification{Method: step.method, Params: json.RawMessage(step.params)}, root, step.thread)
		if got := tracker.count(); got != step.want {
			t.Fatalf("%s on %s: count = %d, want %d", step.method, step.thread, got, step.want)
		}
	}
	for _, terminal := range []string{"completed", "interrupted", "errored", "shutdown", "notFound"} {
		tracker := backgroundTasks{}
		tracker.observe(codex.Notification{Method: "item/completed", Params: json.RawMessage(spawn(terminal, "pendingInit"))}, root, root)
		if _, pending := tracker.children["a"]; pending || tracker.count() != 1 {
			t.Errorf("spawn state %q: pending children = %v, want only b", terminal, tracker.children)
		}
	}
}
