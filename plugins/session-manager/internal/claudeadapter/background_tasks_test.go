package claudeadapter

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
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
	"github.com/google/uuid"
)

// These are the envelope and task-list fields from the two AT-459 probe streams:
// claude-p413-background-turn.jsonl (all frames) and claude-local-stub.jsonl
// (outbound frames only), recorded in dev-notes at c724816.
func TestBackgroundTasksClaudeReplay(t *testing.T) {
	for _, fixture := range []struct {
		path    string
		changes map[int][]int
	}{
		{"testdata/at459-bash.jsonl", map[int][]int{4: {1}, 12: {0}}},
		{"testdata/at459-agent.jsonl", map[int][]int{8: {1}, 22: {0}}},
	} {
		t.Run(fixture.path, func(t *testing.T) {
			project := t.TempDir()
			var opts claude.LaunchOptions
			a := &Adapter{Project: adaptertest.Project(t, project), ConfigDir: t.TempDir(), Launch: func(_ context.Context, o claude.LaunchOptions) (Native, error) {
				opts = o
				return &fakeNative{done: make(chan struct{})}, nil
			}}
			subject := adapter.Subject{Namespace: Namespace, Value: uuid.NewString()}
			events, err := a.Start(context.Background(), adapter.Launch{Subject: subject, Folder: project})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = a.Stop(context.Background(), subject) })
			file, err := os.Open(fixture.path)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()

			scanner := bufio.NewScanner(file)
			for line := 1; scanner.Scan(); line++ {
				opts.Frame(json.RawMessage(scanner.Bytes()))
				// A marker on the same relay lets us check each frame's events.
				const marker = "replay-frame"
				opts.Idle(marker, "")
				timeout := time.NewTimer(time.Second)
				var counts []int
			frame:
				for {
					select {
					case e := <-events:
						if e.Kind == adapter.Idle && e.RequestID == marker {
							break frame
						}
						if e.Kind == adapter.BackgroundTasks {
							counts = append(counts, e.BackgroundTasks)
						}
					case <-timeout.C:
						t.Fatalf("line %d: event relay did not reach marker", line)
					}
				}
				timeout.Stop()
				if want := fixture.changes[line]; !slices.Equal(counts, want) {
					t.Errorf("line %d: count changes %v, want %v", line, counts, want)
				}
			}
			if err := scanner.Err(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
