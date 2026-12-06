package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter/adaptertest"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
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

func TestClaudeCreateUndoDeletesAfterExit(t *testing.T) {
	ctx := t.Context()
	store, _ := openActorStore(t)
	w := sampleWorker()
	w.Folder = t.TempDir()
	if err := store.save(ctx, &w, nil); err != nil {
		t.Fatal(err)
	}

	app := &claudeadapter.Adapter{ConfigDir: t.TempDir(), Project: adaptertest.Project(t, "/host-root")}
	projectSlug := regexp.MustCompile(`[^a-zA-Z0-9]`).ReplaceAllString(w.Folder, "-")
	targetDir := filepath.Join(app.ConfigDir, "projects", projectSlug)
	otherDir := filepath.Join(app.ConfigDir, "projects", "-host-root")
	for _, dir := range []string{targetDir, otherDir} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	native := &claudeUndoNative{done: make(chan struct{})}
	app.Launch = func(_ context.Context, opts claude.LaunchOptions) (claudeadapter.Native, error) {
		// Claude may write its transcript at exit, even if launch never joined.
		native.transcript = filepath.Join(targetDir, opts.ExpectedSessionID+".jsonl")
		return native, os.WriteFile(filepath.Join(otherDir, opts.ExpectedSessionID+".jsonl"), []byte("{}\n"), 0600)
	}

	room := &actorRoom{}
	bound := time.Minute
	a, err := NewActor(ctx, store, w.MemberID, app, room, ActorOptions{
		AppName:     "Claude Code",
		JoinTimeout: func() time.Duration { return bound },
		Wait:        func(context.Context, time.Duration) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()

	c := cmd("create", "create")
	v := mustEvent(t, a, ActorEvent{Command: &c})
	if v.Worker.LaunchNonce == nil || native.transcript == "" {
		t.Fatalf("Create did not reach its launched, unjoined state: %+v", v)
	}
	mustEvent(t, a, ActorEvent{LinkLost: &LinkLost{Nonce: *v.Worker.LaunchNonce}})
	room.mu.Lock()
	result := room.results[c.ID]
	room.mu.Unlock()
	if result.Outcome != "failed" || result.Text != joinFailureText(bound) {
		t.Errorf("Create result = %+v, want only the join failure", result)
	}
	select {
	case <-native.done:
	default:
		t.Error("Claude process did not exit")
	}
	if _, err := os.Stat(native.transcript); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("undo left Claude's exit transcript: %v", err)
	}
	if _, err := os.Stat(filepath.Join(otherDir, filepath.Base(native.transcript))); err != nil {
		t.Errorf("undo touched the transcript outside the worker's folder: %v", err)
	}
}

type claudeUndoNative struct {
	claudeadapter.Native
	done       chan struct{}
	transcript string
}

func (n *claudeUndoNative) Done() <-chan struct{} { return n.done }

func (n *claudeUndoNative) Close(context.Context) error {
	if err := os.WriteFile(n.transcript, []byte("{}\n"), 0600); err != nil {
		return err
	}
	close(n.done)
	return nil
}
