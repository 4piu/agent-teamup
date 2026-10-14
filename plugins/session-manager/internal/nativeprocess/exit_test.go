package nativeprocess

import (
	"errors"
	"testing"
	"time"
)

// An unbuffered wait holds PublishExit at its send until the receiver is
// released, so done must already be closed at that point. The reverse order
// would block before done and never close it.
func TestPublishExitClosesDoneBeforeWaitIsReceived(t *testing.T) {
	done := make(chan struct{})
	wait := make(chan error)
	exitErr := errors.New("exit status 3")
	published := make(chan struct{})
	go func() {
		PublishExit(done, wait, exitErr)
		close(published)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("done was not closed while the wait receiver was held")
	}
	if got := <-wait; got != exitErr {
		t.Fatalf("wait=%v, want %v", got, exitErr)
	}
	if _, open := <-wait; open {
		t.Fatal("wait was not closed after its result")
	}
	<-published
}

func TestPublishExitBufferedWait(t *testing.T) {
	done := make(chan struct{})
	wait := make(chan error, 1)
	PublishExit(done, wait, nil)
	select {
	case <-done:
	default:
		t.Fatal("done was not closed when PublishExit returned")
	}
	if got, open := <-wait; got != nil || !open {
		t.Fatalf("wait=%v open=%v, want nil result", got, open)
	}
	if _, open := <-wait; open {
		t.Fatal("wait was not closed after its result")
	}
}
