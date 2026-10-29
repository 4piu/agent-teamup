package codex

import (
	"context"
	"errors"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
)

type passiveStartupDriver struct{}

func (passiveStartupDriver) Execute(context.Context, string, string, string) (ManagedDriverResponse, error) {
	return ManagedDriverResponse{}, errors.New("not used")
}

func (passiveStartupDriver) ManagedBootstrapContext(context.Context) (connectorchat.ManagedContext, error) {
	return (fakeManagedDriver{}).ManagedBootstrapContext(context.Background())
}

// Both managed and BYOC constructors retry on-demand discovery, even with passive setup.
func TestCodexConstructorsRetryEnsureUntilCanceled(t *testing.T) {
	for _, mode := range []string{"managed", "prepared-passive", "byoc"} {
		t.Run(mode, func(t *testing.T) {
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

				go func() {
					var err error
					switch mode {
					case "managed":
						room, e := newLocalRoomWithManagedDriverAndProfile(ctx, testThreadID, "true", passiveStartupDriver{}, codexBYOCProfile())
						err = e
						if room != nil {
							err = errors.New("failed managed constructor returned a room")
						}
					case "prepared-passive":
						room, e := newPreparedRoom(connectorchat.Passive(ctx), ctx, testThreadID, "true", "")
						err = e
						if room != nil {
							err = errors.New("failed prepared constructor returned a room")
						}
					case "byoc":
						room, e := newLocalRoom(ctx, testThreadID, "true", "")
						err = e
						if room != nil {
							err = errors.New("failed BYOC constructor returned a room")
						}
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
