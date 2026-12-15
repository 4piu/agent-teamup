//go:build acceptance

package worker

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

type scaleArchiveApp struct {
	actorApp
	archived   []adapter.Subject
	archiveErr error
	killMarker string
}

func (a *scaleArchiveApp) ID() string { return "codex-app-server" }
func (a *scaleArchiveApp) Static() adapter.Capabilities {
	return adapter.Capabilities{RemoveOptions: []string{"keep", "archive", "delete"}}
}
func (a *scaleArchiveApp) Capabilities(context.Context) (adapter.Capabilities, error) {
	return a.Static(), nil
}
func (a *scaleArchiveApp) Create(context.Context, string, map[string]json.RawMessage, string, adapter.Effort) (adapter.Subject, error) {
	return adapter.Subject{Namespace: "codex", Value: "new"}, nil
}
func (a *scaleArchiveApp) ArchiveSession(_ context.Context, s adapter.Subject) error {
	a.archived = append(a.archived, s)
	if a.killMarker != "" {
		if e := os.WriteFile(a.killMarker, []byte(s.Value), 0600); e != nil {
			panic(e)
		}
		syscall.Kill(os.Getpid(), syscall.SIGKILL)
		select {}
	}
	return a.archiveErr
}
func scaleArchiveWorker() WorkerRecord {
	w := sampleWorker()
	w.Adapter = "codex-app-server"
	w.SubjectNamespace = stringPtr("codex")
	w.SubjectValue = stringPtr("old")
	w.RunSwitch = "run"
	w.State = "running"
	w.SubState = stringPtr("idle")
	return w
}
func scaleActor(t *testing.T, s *HostStore, app *scaleArchiveApp, room *actorRoom, logs *[]string) *Actor {
	t.Helper()
	a, e := NewActor(context.Background(), s, "member", app, room, ActorOptions{AppName: "Codex", StartApp: func(context.Context, WorkerRecord) (string, error) { return "nonce", nil }, Wait: func(context.Context, time.Duration) error { return nil }, Log: func(line string) { *logs = append(*logs, line) }})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(a.Close)
	return a
}
func TestWorkerRecoversFromArchiveFailureAndInterruptedPendingReplay(t *testing.T) {
	t.Run("archive-error-continues", func(t *testing.T) {
		s, _ := openActorStore(t)
		w := scaleArchiveWorker()
		if e := s.save(context.Background(), &w, nil); e != nil {
			t.Fatal(e)
		}
		app := &scaleArchiveApp{archiveErr: errors.New("fixture archive denied")}
		room := &actorRoom{}
		var logs []string
		a := scaleActor(t, s, app, room, &logs)
		mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("clear", "clear"))})
		mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: "nonce", RoomJoined: true, Reachable: true}})
		if room.results["clear"].Outcome != "done" {
			t.Fatalf("clear must finish despite archive failure: %+v", room.results)
		}
		if len(app.archived) != 1 || app.archived[0].Value != "old" {
			t.Errorf("archive must target old snapshot once: %+v", app.archived)
		}
		if got, want := room.results["clear"].Text, "Codex couldn't remove the old conversation; it was kept."; got != want {
			t.Errorf("clear result text = %q, want %q", got, want)
		}
		want := "Couldn't remove Codex's old conversation old: fixture archive denied."
		found := false
		for _, line := range logs {
			if line == want {
				found = true
			}
		}
		if !found {
			t.Errorf("missing exact failure log %q; got %q", want, logs)
		}
	})
	t.Run("killed-pending-replay", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "host.sqlite3")
		marker := filepath.Join(dir, "entered")
		child := exec.Command(os.Args[0], "-test.run=^TestSCALEHOSTArchiveCrashChild$")
		child.Env = append(os.Environ(), "SCALE_ARCHIVE_STORE="+path, "SCALE_ARCHIVE_MARKER="+marker)
		output, e := child.CombinedOutput()
		if e == nil {
			t.Fatalf("host fixture never reached archive pending boundary before normal exit: %s", output)
		}
		if raw, e := os.ReadFile(marker); e != nil || string(raw) != "old" {
			t.Fatalf("fixture must be killed inside old-thread archive: %q %v child=%s", raw, e, output)
		}
		s, e := OpenHostStore(context.Background(), path, "room", "host")
		if e != nil {
			t.Fatal(e)
		}
		defer s.Close()
		op, e := s.loadOperation(context.Background(), "member")
		if e != nil {
			t.Fatal(e)
		}
		pending := false
		for _, step := range op.Steps {
			if step.Step == "remove_old" && step.Status == "pending" {
				pending = true
			}
		}
		if !pending {
			t.Fatalf("crash did not preserve pending archive: %+v", op)
		}
		app := &scaleArchiveApp{}
		room := &actorRoom{}
		var logs []string
		a := scaleActor(t, s, app, room, &logs)
		mustEvent(t, a, ActorEvent{Connected: true})
		v := mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: "nonce", RoomJoined: true, Reachable: true}})
		if len(app.archived) != 1 || app.archived[0].Value != "old" {
			t.Errorf("restart archive must run once on old subject: %+v", app.archived)
		}
		if v.OperationID != "" || room.results["clear"].Outcome != "done" {
			t.Fatalf("clear left pending after restart: %+v results=%+v logs=%s", v, room.results, strings.Join(logs, "\n"))
		}
	})
}
func TestSCALEHOSTArchiveCrashChild(t *testing.T) {
	path := os.Getenv("SCALE_ARCHIVE_STORE")
	if path == "" {
		t.Skip("subprocess fixture only")
	}
	s, e := OpenHostStore(context.Background(), path, "room", "host")
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	w := scaleArchiveWorker()
	if e = s.save(context.Background(), &w, nil); e != nil {
		t.Fatal(e)
	}
	app := &scaleArchiveApp{killMarker: os.Getenv("SCALE_ARCHIVE_MARKER")}
	room := &actorRoom{}
	var logs []string
	a := scaleActor(t, s, app, room, &logs)
	mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("clear", "clear"))})
	mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: "nonce", RoomJoined: true, Reachable: true}})
}
