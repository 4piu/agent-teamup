//go:build unix

package claude

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter/adaptertest"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
)

// A process that writes to its standard error and quits reports its status
// and what it wrote, once the error has been read to its end.
func TestProcessExitCarriesStatusAndStderr(t *testing.T) {
	got := make(chan error, 1)
	controller, err := Launch(context.Background(), LaunchOptions{
		Executable: adaptertest.QuittingApp(t), Directory: privateDir(t), CloseGrace: time.Second,
		Observe: func(kind string, err error) {
			if kind == "exited" {
				got <- err
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer controller.Close(context.Background())
	select {
	case err := <-got:
		var exit *nativeprocess.ProcessExit
		if !errors.As(err, &exit) || exit.Wait == nil || exit.Wait.Error() != "exit status 1" || exit.Stderr != "line one\n\nrefused as root\n" {
			t.Fatalf("exited error = %#v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no exit")
	}
}

// A descendant that keeps the output pipes open must not delay the report of
// the exit beyond the drain bound, and what was written is still reported.
func TestProcessExitIsReportedPromptlyWhileADescendantHoldsThePipes(t *testing.T) {
	got := make(chan error, 1)
	started := time.Now()
	controller, err := Launch(context.Background(), LaunchOptions{
		Executable: adaptertest.QuittingAppWithDescendant(t), Directory: privateDir(t), CloseGrace: time.Second,
		Observe: func(kind string, err error) {
			if kind == "exited" {
				got <- err
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer controller.Close(context.Background())
	select {
	case err := <-got:
		var exit *nativeprocess.ProcessExit
		if !errors.As(err, &exit) || exit.Wait == nil || exit.Wait.Error() != "exit status 1" || exit.Stderr != "line one\n\nrefused as root\n" {
			t.Fatalf("exited error = %#v", err)
		}
		if took := time.Since(started); took > 2500*time.Millisecond {
			t.Fatalf("the exit was reported after %v", took)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no exit")
	}
}
