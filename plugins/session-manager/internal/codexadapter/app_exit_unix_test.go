//go:build unix

package codexadapter

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter/adaptertest"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
)

// An app that quits before the handshake makes Start fail with the app's exit.
func TestStartAppQuittingAtOnceReturnsItsExit(t *testing.T) {
	a := &Adapter{Project: adaptertest.Project(t, "/project"), Executable: adaptertest.QuittingApp(t)}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, err := a.Start(ctx, adapter.Launch{Subject: adapter.Subject{Namespace: "codex", Value: "00000000-0000-4000-8000-000000000001"}, Folder: t.TempDir()})
	var exit *adapter.AppExitError
	if !errors.As(err, &exit) {
		t.Fatalf("Start error = %v, want an AppExitError", err)
	}
	if exit.Status != "exit status 1" || exit.Stderr != "line one | refused as root" {
		t.Fatalf("exit = %+v", exit)
	}
}

// The Exited event carries the app's exit when the process ends.
func TestExitedEventCarriesTheAppExit(t *testing.T) {
	n := &exitedNative{fakeNative: &fakeNative{}, exit: &nativeprocess.ProcessExit{Stderr: "refused as root"}}
	err := exitOf(n)
	var exit *adapter.AppExitError
	if !errors.As(err, &exit) || exit.Stderr != "refused as root" || exit.Status != "exit status 0" {
		t.Fatalf("exitOf = %#v", err)
	}
}

type exitedNative struct {
	*fakeNative
	exit *nativeprocess.ProcessExit
}

func (n *exitedNative) Exit() *nativeprocess.ProcessExit { return n.exit }

// A descendant that keeps the error pipe open doesn't hide the exit or delay
// it beyond the drain bound.
func TestStartAppQuittingWithADescendantReturnsItsExitPromptly(t *testing.T) {
	a := &Adapter{Project: adaptertest.Project(t, "/project"), Executable: adaptertest.QuittingAppWithDescendant(t)}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	started := time.Now()
	_, err := a.Start(ctx, adapter.Launch{Subject: adapter.Subject{Namespace: "codex", Value: "00000000-0000-4000-8000-000000000001"}, Folder: t.TempDir()})
	var exit *adapter.AppExitError
	if !errors.As(err, &exit) || exit.Stderr != "line one | refused as root" {
		t.Fatalf("Start error = %v, want the app's exit", err)
	}
	if took := time.Since(started); took > 3*time.Second {
		t.Fatalf("Start returned after %v", took)
	}
}
