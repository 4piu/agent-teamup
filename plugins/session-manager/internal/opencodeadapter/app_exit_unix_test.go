//go:build unix

package opencodeadapter

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter/adaptertest"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
)

// An app that quits before it serves makes Start fail with the app's exit.
func TestStartAppQuittingAtOnceReturnsItsExit(t *testing.T) {
	a := &Adapter{Project: adaptertest.Project(t, "/project"), Executable: adaptertest.QuittingApp(t)}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	folder := t.TempDir()
	_, err := a.Start(ctx, adapter.Launch{Subject: adapter.Subject{Namespace: "opencode", Value: "ses_1"}, Folder: folder})
	var exit *adapter.AppExitError
	if !errors.As(err, &exit) {
		t.Fatalf("Start error = %v, want an AppExitError", err)
	}
	if exit.Status != "exit status 1" || exit.Stderr != "line one | refused as root" {
		t.Fatalf("exit = %+v", exit)
	}
}

type exitedNative struct {
	Native
	exit *nativeprocess.ProcessExit
}

func (n exitedNative) Exit() *nativeprocess.ProcessExit { return n.exit }

// The Exited event carries the app's exit when the process ends.
func TestExitedEventCarriesTheAppExit(t *testing.T) {
	err := exitOf(exitedNative{exit: &nativeprocess.ProcessExit{Wait: errors.New("exit status 1"), Stderr: "refused as root"}})
	var exit *adapter.AppExitError
	if !errors.As(err, &exit) || exit.Status != "exit status 1" || exit.Stderr != "refused as root" {
		t.Fatalf("exitOf = %#v", err)
	}
}

// A descendant that keeps the output pipes open doesn't hide the exit or delay
// it beyond the drain bound.
func TestStartAppQuittingWithADescendantReturnsItsExitPromptly(t *testing.T) {
	a := &Adapter{Project: adaptertest.Project(t, "/project"), Executable: adaptertest.QuittingAppWithDescendant(t)}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	started := time.Now()
	_, err := a.Start(ctx, adapter.Launch{Subject: adapter.Subject{Namespace: "opencode", Value: "ses_1"}, Folder: t.TempDir()})
	var exit *adapter.AppExitError
	if !errors.As(err, &exit) || exit.Stderr != "line one | refused as root" {
		t.Fatalf("Start error = %v, want the app's exit", err)
	}
	if took := time.Since(started); took > 3*time.Second {
		t.Fatalf("Start returned after %v", took)
	}
}
