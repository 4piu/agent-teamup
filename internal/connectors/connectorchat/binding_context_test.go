package connectorchat

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestAttachmentSetupCancellationAndLifetime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		lifetime, stop := context.WithCancel(context.Background())
		defer stop()
		call, cancel := context.WithCancel(context.Background())
		setup, err := AttachWithContext(call, lifetime, func(ctx context.Context) (context.Context, error) { return ctx, nil })
		if err != nil {
			t.Fatal(err)
		}
		cancel()
		synctest.Wait()
		if setup.Err() != nil {
			t.Fatal("successful room inherited the completed call's cancellation")
		}
		stop()
		if setup.Err() == nil {
			t.Fatal("room outlived its connector")
		}
	})
}

func TestAttachmentSetupCancelledBeforeHandoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		call, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		var setup context.Context
		_, err := AttachWithContext(call, context.Background(), func(ctx context.Context) (int, error) {
			setup = ctx
			<-ctx.Done()
			return 0, ctx.Err()
		})
		if !errors.Is(err, context.DeadlineExceeded) || setup.Err() == nil {
			t.Fatalf("setup=%v, error=%v", setup.Err(), err)
		}
	})
}
