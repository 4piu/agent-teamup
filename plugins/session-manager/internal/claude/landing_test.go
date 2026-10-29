package claude

import (
	"context"
	"testing"
	"time"
)

func TestManagedLandingBusyPrecedesImmediateNativeResult(t *testing.T) {
	busy, release := make(chan struct{}), make(chan struct{})
	events := make(chan string, 2)
	p := newPipedClaude(t, func(c *Controller) {
		c.managed = true
		c.observe = func(kind string, _ error) {
			if kind == "busy" {
				close(busy)
				<-release
			}
			events <- kind
		}
	})
	landed := make(chan error, 1)
	go func() { landed <- p.Land(context.Background(), "11111111-1111-4111-8111-111111111111", "one prompt") }()
	waitFor(t, func() bool { return len(p.drain(t)) > 0 })
	select {
	case <-busy:
	case <-time.After(time.Second):
		t.Fatal("write did not report Busy")
	}
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	if _, err := p.answers.Write([]byte(`{"type":"result","session_id":"` + scriptedSession + `","is_error":false}` + "\n")); err != nil {
		t.Fatal(err)
	}
	select {
	case kind := <-events:
		t.Fatal("result overtook completed input write", kind)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	if err := <-landed; err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"busy", "idle"} {
		select {
		case got := <-events:
			if got != want {
				t.Fatal(got, want)
			}
		case <-time.After(time.Second):
			t.Fatal("missing", want)
		}
	}
	if p.Activity() != ActivityIdle {
		t.Fatal(p.Activity())
	}
}
