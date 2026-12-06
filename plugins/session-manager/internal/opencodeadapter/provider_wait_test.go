package opencodeadapter

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/opencode"
)

// AT-403 (host.md O-6): OpenCode builds its model catalog in stages and a
// partial stage can repeat itself, so a settled catalog that lacks the
// worker's provider, while that provider's sign-in is active, is read again
// before the start fails.
func fastProviderWait(t *testing.T, bound time.Duration) {
	t.Helper()
	oldInterval, oldBound := providerWaitInterval, providerWaitBound
	providerWaitInterval, providerWaitBound = time.Millisecond, bound
	t.Cleanup(func() { providerWaitInterval, providerWaitBound = oldInterval, oldBound })
}

var (
	partialCatalog = []opencode.ModelOption{{Model: "other/model"}}
	fullCatalog    = []opencode.ModelOption{{Model: "other/model"}, {Model: "provider/model", Variants: []string{"low"}}}
)

func TestStartReadsAgainWhenTheProvidersModelsAreStillMissingWhileSignedIn(t *testing.T) {
	for _, partialReads := range []int{0, 1, 3, 40} {
		f := newFake()
		fastProviderWait(t, 5*time.Second)
		f.models, f.credentialActive = partialCatalog, true // the settled catalog is the partial stage
		for i := 0; i < partialReads; i++ {
			f.reads = append(f.reads, partialCatalog)
		}
		f.reads = append(f.reads, fullCatalog)
		a := fakeAdapter(t, f)
		_, err := a.Start(context.Background(), launch())
		if err != nil {
			t.Fatalf("%d partial re-reads: %v", partialReads, err)
		}
		_ = a.Stop(context.Background(), launch().Subject)
		if f.readCalls != partialReads+1 {
			t.Fatalf("%d partial re-reads: %d reads made, the first read with the provider is the answer", partialReads, f.readCalls)
		}
	}
}

func TestStartFailsAsBeforeWhenTheProviderStaysAbsentToTheBound(t *testing.T) {
	f := newFake()
	fastProviderWait(t, 200*time.Millisecond)
	f.models, f.credentialActive = partialCatalog, true
	f.reads = [][]opencode.ModelOption{partialCatalog}
	a := fakeAdapter(t, f)
	started := time.Now()
	_, err := a.Start(context.Background(), launch())
	if err == nil || err.Error() != "OpenCode's provider models are unavailable." || a.Classify(err) != adapter.Recoverable {
		t.Fatalf("error = %v, class %v", err, a.Classify(err))
	}
	if elapsed := time.Since(started); f.readCalls == 0 || elapsed < 200*time.Millisecond || elapsed >= 600*time.Millisecond {
		t.Fatalf("%d re-reads in %s, want the 200 ms bound", f.readCalls, elapsed)
	}
}

func TestStartDoesNotWaitWithoutAStoredSignInOrWhenTheProviderIsThere(t *testing.T) {
	f := newFake()
	fastProviderWait(t, 5*time.Second)
	f.models, f.credentialActive = partialCatalog, false
	a := fakeAdapter(t, f)
	if _, err := a.Start(context.Background(), launch()); a.Classify(err) != adapter.AuthRequired || f.readCalls != 0 {
		t.Fatalf("no sign-in: error %v, %d re-reads", err, f.readCalls)
	}
	f = newFake() // the provider is in the settled catalog
	a = fakeAdapter(t, f)
	if _, err := a.Start(context.Background(), launch()); err != nil || f.readCalls != 0 {
		t.Fatalf("provider present: error %v, %d re-reads", err, f.readCalls)
	}
	_ = a.Stop(context.Background(), launch().Subject)
}

func TestStartKeepsItsOldFailureWhenARereadFailsOrTheDeadlineIsNear(t *testing.T) {
	f := newFake()
	fastProviderWait(t, 5*time.Second)
	f.models, f.credentialActive, f.readErr = partialCatalog, true, errors.New("OpenCode API request failed")
	a := fakeAdapter(t, f)
	if _, err := a.Start(context.Background(), launch()); err == nil || err.Error() != "OpenCode's provider models are unavailable." {
		t.Fatalf("re-read failure: %v", err)
	}
	f = newFake()
	f.models, f.credentialActive = partialCatalog, true
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	a = fakeAdapter(t, f)
	started := time.Now()
	if _, err := a.Start(ctx, launch()); err == nil || time.Since(started) > time.Second {
		t.Fatalf("near deadline: %v after %s", err, time.Since(started))
	}
}

// The read that words a failed start waits the same way.
func TestCapabilitiesForModelReadsAgainForTheWorkersProvider(t *testing.T) {
	f := newFake()
	fastProviderWait(t, 5*time.Second)
	f.models, f.credentialActive = partialCatalog, true
	f.reads = [][]opencode.ModelOption{partialCatalog, partialCatalog, fullCatalog}
	a := fakeAdapter(t, f)
	caps, err := a.CapabilitiesForModel(context.Background(), "provider/model")
	if err != nil || len(caps.Models) != 2 || f.readCalls != 3 {
		t.Fatalf("models %v, %d re-reads, error %v", caps.Models, f.readCalls, err)
	}
	f = newFake() // plain Capabilities has no worker model, so it never waits
	f.models, f.credentialActive = partialCatalog, true
	if caps, err = fakeAdapter(t, f).Capabilities(context.Background()); err != nil || len(caps.Models) != 1 || f.readCalls != 0 {
		t.Fatalf("plain: models %v, %d re-reads, error %v", caps.Models, f.readCalls, err)
	}
}
