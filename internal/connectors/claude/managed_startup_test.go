package claude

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

// Initial attachment uses on-demand discovery and waits through transient failures.
func TestManagedStartupRetriesEnsureUntilCanceled(t *testing.T) {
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
		managed := connectorchat.ManagedContext{SessionHandle: "private-service-handle", SubjectNamespace: "claude", SubjectValue: testSessionID,
			Owner: connectorchat.ManagedControlOwner{ControlMode: "managed", ServiceID: "session-manager", EnablementRevision: 1, BindingID: testBindingID, AcquisitionID: "one-acquisition", Revision: 1, EffectAuthority: connectorchat.EffectAuthority{CommandID: "cmd_fixture", Epoch: 1}}}
		go func() {
			room, err := NewManagedLocalRoom(ctx, testSessionID, managed)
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
}
