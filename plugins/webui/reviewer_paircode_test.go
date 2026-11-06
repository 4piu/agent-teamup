package webui

import (
	"crypto/rand"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type reviewerPaircodeEntropy struct {
	ready chan struct{}
	armed atomic.Bool
}

func (entropy *reviewerPaircodeEntropy) Read(buffer []byte) (int, error) {
	n, err := rand.Read(buffer)
	if entropy.armed.Swap(false) {
		close(entropy.ready)
	}
	return n, err
}

func TestReviewerPaircodeLifetimeStartsWhenSuccessorIssued(t *testing.T) {
	clock := newTestClock()
	entropy := &reviewerPaircodeEntropy{ready: make(chan struct{})}
	running := startTestLauncher(t, newCoreFixture(t), Options{Now: clock.Now, Entropy: entropy})
	cookie, csrf := signInBrowser(t, running)
	clock.Advance(9 * time.Minute)
	code := currentPairingCode(running)
	// A concurrent config writer holds the same lock as trustTransaction.
	running.instance.configMu.Lock()
	var once sync.Once
	unlock := func() { once.Do(running.instance.configMu.Unlock) }
	defer unlock()
	entropy.armed.Store(true)
	done := make(chan *http.Response, 1)
	go func() { done <- pairRequest(t, nil, running, "Delayed pairing", code) }()
	select {
	case <-entropy.ready:
	case <-time.After(2 * time.Second):
		t.Fatal("pairing did not prepare its successor")
	}
	select {
	case response := <-done:
		response.Body.Close()
		t.Fatal("pairing completed while the config write lock was held")
	default:
	}
	// Elapsed time during the blocked commit, without a wall-clock sleep.
	clock.Advance(5 * time.Second)
	unlock()
	response := <-done
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("pair = %d", response.StatusCode)
	}
	_, view := settingsRequest(t, running, cookie, csrf, http.MethodGet, "/pairing-code", "")
	wantExpiry := clock.Now().Add(10 * time.Minute).Format(time.RFC3339Nano)
	if view["expires_at"] != wantExpiry || view["remaining_ms"] != float64((10*time.Minute).Milliseconds()) {
		t.Fatalf("newly issued successor has shortened lifetime: got %v; want expiry %s, remaining_ms 600000", view, wantExpiry)
	}
}

func TestReviewerPaircodeMidwindowExpiryPreservesFailures(t *testing.T) {
	clock := newTestClock()
	running := startTestLauncher(t, newCoreFixture(t), Options{Now: clock.Now})
	cookie, csrf := signInBrowser(t, running)
	clock.Advance(9 * time.Minute)
	_ = pairTestBrowser(t, running, "Late pairing")
	clock.Advance(9 * time.Minute)
	for range 3 {
		if status, _ := pairStatusCode(t, running, "!"); status != http.StatusForbidden {
			t.Fatalf("wrong attempt: %d", status)
		}
	}
	oldCode := currentPairingCode(running)
	clock.Advance(time.Minute)
	_, view := settingsRequest(t, running, cookie, csrf, http.MethodGet, "/pairing-code", "")
	if view["code"] == oldCode || view["failed_attempts"] != float64(3) {
		t.Fatalf("code expiry must renew only code, preserving three guesses: %v", view)
	}
	newCode := view["code"]
	clock.Advance(time.Minute)
	_, view = settingsRequest(t, running, cookie, csrf, http.MethodGet, "/pairing-code", "")
	if view["code"] != newCode || view["failed_attempts"] != float64(0) {
		t.Fatalf("window reset must clear guesses without changing new code: %v", view)
	}
}
