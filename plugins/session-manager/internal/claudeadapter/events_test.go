package claudeadapter

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

func TestNativeObservationsNeverWaitForOwningActor(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	out, publish, done := nativeEvents(ctx)
	defer func() { cancel(); <-done }()
	enqueued := make(chan struct{})
	go func() {
		for i := 0; i < 100; i++ {
			publish(adapter.Event{Kind: adapter.Error, Err: fmt.Errorf("native-%d", i)})
		}
		close(enqueued)
	}()
	select {
	case <-enqueued:
	case <-time.After(time.Second):
		t.Fatal("native callback waited for actor")
	}
	for i := 0; i < 100; i++ {
		select {
		case e := <-out:
			if e.Kind != adapter.Error || e.Err.Error() != fmt.Sprintf("native-%d", i) {
				t.Fatal(i, e)
			}
		case <-time.After(time.Second):
			t.Fatal("lost native event", i)
		}
	}
}
