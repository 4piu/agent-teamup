package opencodeadapter

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/opencode"
)

// exitFake is a fake app that reports how its process ended once it is done.
type exitFake struct {
	*fakeNative
	exit *nativeprocess.ProcessExit
}

func (f *exitFake) Exit() *nativeprocess.ProcessExit {
	select {
	case <-f.done:
		return f.exit
	default:
		return nil
	}
}

func startExitFake(t *testing.T) (*exitFake, <-chan adapter.Event) {
	t.Helper()
	f := &exitFake{fakeNative: newFake(), exit: &nativeprocess.ProcessExit{Wait: errors.New("exit status 1"), Stderr: "refused as root"}}
	a := &Adapter{Executable: "/fake/opencode", Project: fakeAdapter(t, f.fakeNative).Project, Launch: func(context.Context, opencode.LaunchOptions) (Native, error) { return f, nil }}
	events, err := a.Start(context.Background(), launch())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Stop(context.Background(), launch().Subject) })
	return f, events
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

// The event stream closing before the process's exit is published is still the
// app's exit, with the exit's standard error.
func TestStreamClosingBeforeTheProcessExitIsReportedIsTheExit(t *testing.T) {
	f, events := startExitFake(t)
	f.watchError <- errors.New("stream closed")
	go func() {
		time.Sleep(100 * time.Millisecond)
		f.once.Do(func() { close(f.done) })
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
	f, events := startExitFake(t)
	f.watchError <- errors.New("stream closed")
	if e := nextEnd(t, events); e.Kind != adapter.Error {
		t.Fatalf("event = %+v, want an app error", e)
	}
}

// The error that ended the event stream before it opened stays with the start
// failure, so the app's exit can be recognised behind it.
func TestEventOpenFailureKeepsWhatEndedTheStream(t *testing.T) {
	cause := errors.New("connection reset")
	f := newFake()
	f.ready = false
	f.watchError <- cause
	_, err := fakeAdapter(t, f).Start(context.Background(), launch())
	if !errors.Is(err, errEventOpen) || !errors.Is(err, cause) {
		t.Fatalf("Start error = %v", err)
	}
}
