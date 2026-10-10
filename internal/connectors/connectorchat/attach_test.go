package connectorchat

import (
	"context"
	"errors"
	"testing"
	"time"
)

var errAbsent = errors.New("not running")
var errRefused = errors.New("refused")

func TestAttachWhenRunningWaitsPassivelyUntilSuccess(t *testing.T) {
	attempts := 0
	err := AttachWhenRunning(context.Background(), func(ctx context.Context) error {
		attempts++
		if !IsPassive(ctx) {
			t.Fatal("startup attach was not passive")
		}
		if attempts < 3 {
			return errAbsent
		}
		return nil
	}, func(err error) bool { return errors.Is(err, errRefused) }, func() time.Duration { return time.Millisecond })
	if err != nil || attempts != 3 {
		t.Fatalf("err=%v attempts=%d", err, attempts)
	}
}

func TestAttachWhenRunningStopsOnRefusalAndCancellation(t *testing.T) {
	attempts := 0
	err := AttachWhenRunning(context.Background(), func(context.Context) error {
		attempts++
		return errRefused
	}, func(err error) bool { return errors.Is(err, errRefused) }, func() time.Duration { return time.Millisecond })
	if !errors.Is(err, errRefused) || attempts != 1 {
		t.Fatalf("refusal: err=%v attempts=%d", err, attempts)
	}
	ctx, cancel := context.WithCancel(context.Background())
	attempts = 0
	done := make(chan error, 1)
	go func() {
		done <- AttachWhenRunning(ctx, func(context.Context) error {
			attempts++
			return errAbsent
		}, func(error) bool { return false }, func() time.Duration { return time.Hour })
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) || attempts != 1 {
			t.Fatalf("cancel: err=%v attempts=%d", err, attempts)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancellation did not end the wait")
	}
}
