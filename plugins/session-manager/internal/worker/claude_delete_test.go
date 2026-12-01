package worker

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claudeadapter"
	"github.com/google/uuid"
)

func TestClaudeRemoveUsesStoredFolder(t *testing.T) {
	for _, resumed := range []bool{false, true} {
		name := "normal"
		if resumed {
			name = "pending"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			app := &claudeadapter.Adapter{Project: "/host-root", ConfigDir: t.TempDir()}
			subject := adapter.Subject{Namespace: claudeadapter.Namespace, Value: uuid.NewString()}
			transcript := func(slug string) string {
				path := filepath.Join(app.ConfigDir, "projects", slug, subject.Value+".jsonl")
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("{}\n"), 0600); err != nil {
					t.Fatal(err)
				}
				return path
			}
			w := sampleWorker()
			w.Folder = "/stored/project"
			w.SubjectNamespace = &subject.Namespace
			w.SubjectValue = &subject.Value
			target := transcript("-stored-project")
			other := transcript("-host-root")
			if resumed {
				in := pendingInput("apply_option")
				in.Subject, in.Folder, in.RemoveOption = subject, w.Folder, "delete"
				result, err := resolvePendingEffect(ctx, in, app)
				if err != nil || result.Action != pendingDone {
					t.Fatalf("pending delete result = %+v, err = %v", result, err)
				}
			} else {
				s, _ := openActorStore(t)
				if err := s.save(ctx, &w, nil); err != nil {
					t.Fatal(err)
				}
				room := &actorRoom{}
				a, err := NewActor(ctx, s, w.MemberID, app, room, ActorOptions{AppName: "Claude Code"})
				if err != nil {
					t.Fatal(err)
				}
				defer a.Close()
				c := cmd("remove", "remove")
				c.Args = []byte(`{"conversation":"delete"}`)
				mustEvent(t, a, ActorEvent{Command: &c})
				room.mu.Lock()
				result := room.results[c.ID]
				room.mu.Unlock()
				if result.Outcome != "done" || string(result.Result) != `{"type":"remove","conversation":"deleted"}` {
					t.Fatalf("remove result = %+v", result)
				}
			}
			if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("target under the stored folder still exists: %v", err)
			}
			if _, err := os.Stat(other); err != nil {
				t.Errorf("transcript under the host project: %v", err)
			}
		})
	}
}
