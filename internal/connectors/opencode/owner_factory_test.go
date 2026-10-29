package opencode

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

type discoveryCounts struct{ probes, ensures atomic.Int32 }

func countDiscovery(t *testing.T) *discoveryCounts {
	t.Helper()
	counts := &discoveryCounts{}
	restore := localroom.ReplaceDiscoveryForTest(
		func(context.Context, string) (runtimecore.Status, error) {
			counts.probes.Add(1)
			return runtimecore.Status{}, runtimecore.ErrNotRunning
		},
		func(context.Context, string) (runtimecore.Status, error) {
			counts.ensures.Add(1)
			return runtimecore.Status{}, errors.New("ensure refused in test")
		})
	t.Cleanup(restore)
	return counts
}

// Initial attachment uses Ensure even when the owner's setup is passive.
func TestNewBYOCRoomRetriesEnsureUntilCanceled(t *testing.T) {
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

				setup := ctx
				if passive {
					setup = connectorchat.Passive(ctx)
				}
				go func() {
					room, err := newBYOCRoom(setup, ctx, testSessionID, "")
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

// Startup through the real factory retries Ensure while the room is down, and
// Close cancels that initial connection attempt.
func TestOwnerStartupThroughRealFactoryRetriesEnsure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		counts := countDiscovery(t)
		owner := newBYOCOwner(context.Background(), testSessionID, func(setup, lifetime context.Context) (ownedRoom, error) {
			room, err := newBYOCRoom(setup, lifetime, testSessionID, "")
			if err != nil {
				return nil, err
			}
			return room, nil
		}, func(context.Context, string) (localroom.JoinResult, error) {
			return localroom.JoinResult{}, errors.New("unexpected enrollment")
		})
		defer owner.Close(context.Background())
		owner.start()
		synctest.Wait()
		if counts.probes.Load() != 0 || counts.ensures.Load() != 1 {
			t.Fatalf("initial startup: probes=%d ensures=%d", counts.probes.Load(), counts.ensures.Load())
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if counts.probes.Load() != 0 || counts.ensures.Load() != 2 {
			t.Fatalf("startup retry: probes=%d ensures=%d", counts.probes.Load(), counts.ensures.Load())
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := owner.Close(ctx); err != nil {
			t.Fatalf("Close did not end startup: %v", err)
		}
		synctest.Wait()
	})
}
