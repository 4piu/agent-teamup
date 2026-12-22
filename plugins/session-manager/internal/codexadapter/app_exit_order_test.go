package codexadapter

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter/adaptertest"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
)

// streamFailingNative is a fake app whose notification stream fails at once and
// that reports how its process ended once it is done.
type streamFailingNative struct {
	*fakeNative
	once sync.Once
	exit *nativeprocess.ProcessExit
}

func (n *streamFailingNative) WaitNotificationAfter(context.Context, uint64) (codex.Notification, error) {
	return codex.Notification{}, errors.New("socket closed")
}
func (n *streamFailingNative) Exit() *nativeprocess.ProcessExit {
	select {
	case <-n.done:
		return n.exit
	default:
		return nil
	}
}
func (n *streamFailingNative) end() { n.once.Do(func() { close(n.done) }) }

func startStreamFailing(t *testing.T) (*streamFailingNative, <-chan adapter.Event) {
	t.Helper()
	n := &streamFailingNative{fakeNative: fake(), exit: &nativeprocess.ProcessExit{Wait: errors.New("exit status 1"), Stderr: "refused as root"}}
	a := &Adapter{Project: adaptertest.Project(t, "/project"), Launch: func(context.Context, codex.LaunchOptions) (Native, error) { return n, nil }}
	events, err := a.Start(context.Background(), adapter.Launch{Subject: adapter.Subject{Namespace: "codex", Value: threadID}, Folder: "/worker"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		n.end()
		_ = a.Stop(context.Background(), adapter.Subject{Namespace: "codex", Value: threadID})
	})
	return n, events
}

func nextEnd(t *testing.T, events <-chan adapter.Event) adapter.Event {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case e := <-events:
			if e.Kind == adapter.Exited || e.Kind == adapter.Error {
				return e
			}
		case <-timeout:
			t.Fatal("no end event")
		}
	}
}

// The notification stream failing before the process's exit is published is
// still the app's exit, with the exit's standard error.
func TestStreamFailingBeforeTheProcessExitIsReportedIsTheExit(t *testing.T) {
	n, events := startStreamFailing(t)
	go func() {
		time.Sleep(100 * time.Millisecond)
		n.end()
	}()
	e := nextEnd(t, events)
	var exit *adapter.AppExitError
	if e.Kind != adapter.Exited || !errors.As(e.Err, &exit) || exit.Stderr != "refused as root" {
		t.Fatalf("event = %+v", e)
	}
}

// A stream that fails while the process stays alive is an app error.
func TestStreamFailingWhileTheProcessIsAliveIsAnAppError(t *testing.T) {
	defer func(d time.Duration) { adapter.ExitSettleBound = d }(adapter.ExitSettleBound)
	adapter.ExitSettleBound = 50 * time.Millisecond
	_, events := startStreamFailing(t)
	if e := nextEnd(t, events); e.Kind != adapter.Error {
		t.Fatalf("event = %+v, want an app error", e)
	}
}
