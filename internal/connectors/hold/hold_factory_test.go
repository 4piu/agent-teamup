package hold

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
)

// Initial attachment uses Ensure even when the owner's setup is passive.
func TestNewBYOCHoldRoomRetriesEnsureUntilCanceled(t *testing.T) {
	for _, passive := range []bool{true, false} {
		name := "use"
		if passive {
			name = "passive"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {

				var probes, ensures atomic.Int32
				restore := localroom.ReplaceDiscoveryForTest(
					func(context.Context, string) (runtimecore.Status, error) {
						probes.Add(1)
						return runtimecore.Status{}, runtimecore.ErrNotRunning
					},
					func(context.Context, string) (runtimecore.Status, error) {
						ensures.Add(1)
						return runtimecore.Status{}, errors.New("discovery unavailable in test")
					})
				defer restore()
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				done := make(chan error, 1)

				options := localroom.Options{
					Profile: connectorchat.Profile{AdapterID: "teamup.fixture", AdapterVersion: "1", SubjectNamespace: "fixture/v1", DisplayPrefix: "Fixture", Description: "Fixture conversation"},
					Subject: "123e4567-e89b-12d3-a456-426614174000", NativeSupport: connectorchat.NativeSupport{Queue: true},
				}
				setup := ctx
				if passive {
					setup = connectorchat.Passive(ctx)
				}
				go func() {
					room, err := newBYOCHoldRoom(setup, ctx, options)
					if room != nil {
						err = errors.New("failed constructor returned a room")
					}
					done <- err
				}()

				synctest.Wait()
				if probes.Load() != 0 || ensures.Load() != 1 {
					t.Fatalf("first attach: probes=%d ensures=%d", probes.Load(), ensures.Load())
				}
				select {
				case err := <-done:
					t.Fatalf("returned after first discovery failure: %v", err)
				default:
				}
				time.Sleep(time.Second)
				synctest.Wait()
				if probes.Load() != 0 || ensures.Load() != 2 {
					t.Fatalf("retry after 1s: probes=%d ensures=%d", probes.Load(), ensures.Load())
				}
				cancel()
				synctest.Wait()
				select {
				case err := <-done:
					if !errors.Is(err, context.Canceled) {
						t.Fatalf("cancel: %v", err)
					}
				default:
					t.Fatal("constructor did not stop on cancellation")
				}
			})
		})
	}
}
