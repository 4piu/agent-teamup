package webui

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type onestreamHeldBody struct {
	entered chan struct{}
	release chan struct{}
	input   io.Reader
	started bool
}

func (b *onestreamHeldBody) Read(p []byte) (int, error) {
	if !b.started {
		b.started = true
		close(b.entered)
		<-b.release
	}
	return b.input.Read(p)
}
func TestReviewerOnestreamRevocationDuringRenewal(t *testing.T) {
	for _, late := range []bool{false, true} {
		name := "renewal before revocation"
		if late {
			name = "revocation before renewal body"
		}
		t.Run(name, func(t *testing.T) {
			l, cookie, _ := activatedTestLauncher(newCoreClient("unused", nil))
			l.renewTab(testClientID, testTabID, testLoadID)
			body := &onestreamHeldBody{entered: make(chan struct{}), release: make(chan struct{}), input: strings.NewReader(`{"tab":"` + testTabID + `","load":"` + testLoadID + `"}`)}
			req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:12345/browser-session:alive", body)
			req.AddCookie(cookie)
			req.Header.Set("Origin", "http://127.0.0.1:12345")
			req.Header.Set("X-Teamup-CSRF", "csrf")
			req.Header.Set("Content-Type", "application/json")
			done := make(chan struct{})
			rec := httptest.NewRecorder()
			go func() { defer close(done); l.browserSessionAlive(rec, req) }()
			select {
			case <-body.entered:
			case <-time.After(time.Second):
				t.Fatal("renewal never reached body after authorization")
			}
			revoke := func() { l.authMu.Lock(); l.trust.Clients = nil; l.denyLocked(testClientID, nil); l.authMu.Unlock() }
			if late {
				revoke()
			} else {
				close(body.release)
				<-done
			}
			if late {
				close(body.release)
				<-done
			} else {
				revoke()
			}
			l.mu.Lock()
			leases := len(l.tabLeases)
			l.mu.Unlock()
			t.Logf("after revocation and renewal: live=%v leases=%d renewal_status=%d", l.tabLive(), leases, rec.Code)
			if l.tabLive() {
				t.Fatal("revoked client's already-authorized renewal resurrected room liveness")
			}
		})
	}
}
