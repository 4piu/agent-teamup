package manager

import (
	"context"
	"runtime"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/turnlog"
)

// heldFinder blocks every scan until the scan's context is cancelled, as a reader that is still reading when shutdown comes.
type heldFinder struct {
	entered  chan struct{}
	scans    int
	canceled chan struct{}
}

func (f *heldFinder) Find(context.Context, turnlog.Turn) (turnlog.Finding, error) {
	return turnlog.Finding{}, context.Canceled
}

func (f *heldFinder) FindMany(ctx context.Context, _ []turnlog.Turn) (map[string]turnlog.FindResult, error) {
	f.scans++
	f.entered <- struct{}{}
	<-ctx.Done()
	close(f.canceled)
	return nil, ctx.Err()
}

// C-2: shutdown cancels a reconcile that is still reading, waits for it within its bound, leaves nothing running, and no
// reconcile starts afterwards.
func TestShutdownCancelsAndWaitsForTheHeldReconcileAndRefusesNewOnes(t *testing.T) {
	manager, bindingID := spawnedCodex(t)
	manager.waitBackground()
	openRecord(t, manager, bindingID)
	held := &heldFinder{entered: make(chan struct{}, 4), canceled: make(chan struct{})}
	manager.SetTurnReaders(turnlog.Reconciliation{Finders: map[string]turnlog.Finder{"codex-app-server": held}})
	before := runtime.NumGoroutine()
	manager.settleTurnLogAfterAcquire()
	select {
	case <-held.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the reconcile never reached the reader")
	}
	if manager.settles.running() != 1 {
		t.Fatalf("tracked reconciles = %d, want 1", manager.settles.running())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	started := time.Now()
	if err := manager.CloseOwned(ctx); err != nil {
		t.Fatalf("CloseOwned = %v", err)
	}
	if waited := time.Since(started); waited > 2*time.Second {
		t.Fatalf("CloseOwned took %v for a held reconcile", waited)
	}
	select {
	case <-held.canceled:
	default:
		t.Fatal("the held reader was not cancelled")
	}
	if manager.settles.running() != 0 {
		t.Fatalf("tracked reconciles after shutdown = %d", manager.settles.running())
	}
	// Nothing starts after shutdown.
	manager.settleTurnLogAfterAcquire()
	manager.waitBackground()
	if manager.settles.running() != 0 || held.scans != 1 {
		t.Fatalf("a reconcile started after shutdown: running=%d scans=%d", manager.settles.running(), held.scans)
	}
	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > before && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if after := runtime.NumGoroutine(); after > before {
		t.Fatalf("goroutines before %d, after %d: the reconcile outlived the manager", before, after)
	}
}

// Close gives up when its own bound ends, instead of waiting for work that ignores cancellation.
func TestSettleTrackerCloseIsBoundedByItsContext(t *testing.T) {
	var tracker settleTracker
	release := make(chan struct{})
	if !tracker.start(func(context.Context) { <-release }) {
		t.Fatal("the first reconcile was refused")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := tracker.close(ctx); err == nil {
		t.Fatal("close returned before the work ended")
	}
	if tracker.start(func(context.Context) {}) {
		t.Fatal("work was admitted after close")
	}
	close(release)
}
