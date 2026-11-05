package webui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestOneStreamLeaseLiveness(t *testing.T) {
	scheduler := &tabTestScheduler{}
	l := &launcher{options: Options{TabLease: time.Minute, AfterFunc: scheduler.afterFunc, ShutdownTimeout: time.Second}, tabConnected: make(chan struct{}, 1)}
	if l.tabLive() {
		t.Fatal("live before a lease")
	}
	l.renewTab(testClientID, testTabID, testLoadID)
	if !l.tabLive() {
		t.Fatal("taking a lease did not make the tab live")
	}
	select {
	case <-l.tabConnected:
	default:
		t.Fatal("taking lease did not wake activity")
	}
	old := scheduler.timers[0]
	l.renewTab(testClientID, testTabID, testLoadID)
	old.callback()
	if !l.tabLive() || len(l.tabLeases) != 1 {
		t.Fatal("stale expiry retired renewed lease")
	}
	_, release := l.claimTabStream(context.Background(), testClientID, testTabID, testLoadID)
	release()
	if !l.tabLive() {
		t.Fatal("disconnect retired unexpired lease")
	}
	l.cancelTabLeases(testClientID)
	if l.tabLive() {
		t.Fatal("revocation left a live lease")
	}
}

func TestOneStreamRemovedPresenceRoute(t *testing.T) {
	l := &launcher{}
	recorder := httptest.NewRecorder()
	l.serveAuthenticated(recorder, httptest.NewRequest(http.MethodGet, "/browser-presence", nil), "/browser-presence")
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("presence status = %d", recorder.Code)
	}
}
