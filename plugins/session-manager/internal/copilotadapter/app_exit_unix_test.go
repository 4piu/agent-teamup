//go:build unix

package copilotadapter

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/acp"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter/adaptertest"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
)

// An app that quits before the handshake makes Start fail with the app's exit.
func TestStartAppQuittingAtOnceReturnsItsExit(t *testing.T) {
	a := &Adapter{Project: copilotToolsProject(t), Executable: adaptertest.QuittingApp(t)}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	folder := t.TempDir()
	_, err := a.Start(ctx, adapter.Launch{Subject: adapter.Subject{Namespace: "copilot", Value: ownedID}, Folder: folder})
	var exit *adapter.AppExitError
	if !errors.As(err, &exit) {
		t.Fatalf("Start error = %v, want an AppExitError", err)
	}
	if exit.Status != "exit status 1" || exit.Stderr != "line one | refused as root" {
		t.Fatalf("exit = %+v", exit)
	}
}

// Teamup's tools for Copilot ending first is reported as that, without the
// tools' own standard error (it already goes to the host's log).
func TestToolChildEndingFirstIsTheExit(t *testing.T) {
	project := t.TempDir()
	bin := filepath.Join(project, ".teamup", "programs", "core", "teamup-core")
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	const script = "#!/bin/sh\nprintf '%s\\n' '{\"url\":\"http://127.0.0.1:12345/mcp\"}'\nsleep 0.3\nexit 2\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	a := &Adapter{Project: project, Executable: "/fake", Launch: helperLauncher(t, true, filepath.Join(project, "acp.jsonl"))}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	subject := adapter.Subject{Namespace: "copilot", Value: ownedID}
	events, err := a.Start(ctx, adapter.Launch{Subject: subject, Folder: project})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Stop(context.Background(), subject)
	takeEvent(t, events, adapter.Idle)
	for {
		select {
		case e := <-events:
			if e.Kind != adapter.Exited {
				continue
			}
			var exit *adapter.AppExitError
			if !errors.As(e.Err, &exit) || exit.Status != "Teamup's tools for Copilot ended: exit status 2" || exit.Stderr != "" {
				t.Fatalf("Exited error = %#v", e.Err)
			}
			return
		case <-time.After(10 * time.Second):
			t.Fatal("no Exited event")
		}
	}
}

// A descendant that keeps the output pipes open doesn't hide the exit or delay
// it beyond the drain bound.
func TestStartAppQuittingWithADescendantReturnsItsExitPromptly(t *testing.T) {
	a := &Adapter{Project: copilotToolsProject(t), Executable: adaptertest.QuittingAppWithDescendant(t)}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	started := time.Now()
	_, err := a.Start(ctx, adapter.Launch{Subject: adapter.Subject{Namespace: "copilot", Value: ownedID}, Folder: t.TempDir()})
	var exit *adapter.AppExitError
	if !errors.As(err, &exit) || exit.Stderr != "line one | refused as root" {
		t.Fatalf("Start error = %v, want the app's exit", err)
	}
	if took := time.Since(started); took > 3*time.Second {
		t.Fatalf("Start returned after %v", took)
	}
}

// lateApp is Copilot's process having ended first, with its output still
// draining when the tools end: its done closes only after the tools' exit.
type lateApp struct {
	Native
	done chan struct{}
	at   time.Time
}

func (l *lateApp) Done() <-chan struct{}      { return l.done }
func (l *lateApp) EndedAt() (time.Time, bool) { return l.at, true }
func (l *lateApp) Exit() *nativeprocess.ProcessExit {
	select {
	case <-l.done:
	default:
		return nil // published only when the output drain completes
	}
	return &nativeprocess.ProcessExit{Wait: errors.New("exit status 7"), Stderr: "refused as root"}
}

// Copilot ending first is its exit, even when the tools end before its output
// has drained.
func TestAppEndingBeforeTheToolsIsTheExit(t *testing.T) {
	project := t.TempDir()
	bin := filepath.Join(project, ".teamup", "programs", "core", "teamup-core")
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	const script = "#!/bin/sh\nprintf '%s\\n' '{\"url\":\"http://127.0.0.1:12345/mcp\"}'\nsleep 0.3\nexit 2\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	inner := helperLauncher(t, true, filepath.Join(project, "acp.jsonl"))
	late := &lateApp{done: make(chan struct{}), at: time.Unix(0, 1)}
	launch := func(ctx context.Context, o acp.LaunchOptions) (Native, error) {
		n, err := inner(ctx, o)
		if err != nil {
			return nil, err
		}
		late.Native = n
		time.AfterFunc(700*time.Millisecond, func() { close(late.done) })
		return late, nil
	}
	a := &Adapter{Project: project, Executable: "/fake", Launch: launch}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	subject := adapter.Subject{Namespace: "copilot", Value: ownedID}
	events, err := a.Start(ctx, adapter.Launch{Subject: subject, Folder: project})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Stop(context.Background(), subject)
	takeEvent(t, events, adapter.Idle)
	for {
		select {
		case e := <-events:
			if e.Kind != adapter.Exited {
				continue
			}
			var exit *adapter.AppExitError
			if !errors.As(e.Err, &exit) || exit.Status != "exit status 7" || exit.Stderr != "refused as root" {
				t.Fatalf("Exited error = %#v", e.Err)
			}
			return
		case <-time.After(10 * time.Second):
			t.Fatal("no Exited event")
		}
	}
}

// With both exits ready, the recorded order decides, whichever notification
// the observer happened to take.
func TestBothExitsReadyFollowTheRecordedOrder(t *testing.T) {
	toolsEnd := time.Now()
	for _, c := range []struct {
		name      string
		appEndsAt time.Time
		want      string
	}{
		{"app first", toolsEnd.Add(-time.Second), "exit status 7"},
		{"tools first", toolsEnd.Add(time.Second), "Teamup's tools for Copilot ended: exit status 2"},
	} {
		t.Run(c.name, func(t *testing.T) {
			app := &lateApp{done: make(chan struct{}), at: c.appEndsAt}
			close(app.done)
			child := &toolChild{done: make(chan struct{}), endedAt: toolsEnd, waitErr: errors.New("exit status 2")}
			close(child.done)
			var exit *adapter.AppExitError
			if !errors.As(whoEnded(app, child), &exit) || exit.Status != c.want {
				t.Fatalf("exit = %+v, want %q", exit, c.want)
			}
		})
	}
}
