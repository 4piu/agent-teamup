package webui

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestBrowserTabAdmissionOrdersWithRevocation(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, revokeFirst := range []bool{false, true} {
			t.Run(fmt.Sprintf("stream=%v/revokeFirst=%v", stream, revokeFirst), func(t *testing.T) {
				l, cookie, _ := activatedTestLauncher(newCoreClient("unused", nil))
				req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:12345/api/v1/events", nil)
				req.AddCookie(cookie)
				grant, ok := l.authorizeBrowser(httptest.NewRecorder(), req, false, true)
				if !ok {
					t.Fatal("authorization failed")
				}
				defer grant.done()
				l.renewTab("other-browser", testTabID, testLoadID)
				otherKey := tabLeaseKey("other-browser", testTabID, testLoadID)
				otherLease := l.tabLeases[otherKey]
				revoke := func() {
					l.authMu.Lock()
					l.trust.Clients = nil
					l.denyLocked(testClientID, nil)
					l.authMu.Unlock()
				}
				if revokeFirst {
					revoke()
				}
				release, admitted := l.admitBrowserTab(grant, testTabID, testLoadID, stream)
				defer release()
				if admitted == revokeFirst {
					t.Fatalf("admitted=%v after revokeFirst=%v", admitted, revokeFirst)
				}
				if !revokeFirst {
					revoke()
				}
				if l.liveTabs != 1 || len(l.tabLeases) != 1 || l.tabLeases[otherKey] != otherLease {
					t.Fatalf("revocation changed other browser or retained revoked lease: live=%d leases=%d", l.liveTabs, len(l.tabLeases))
				}
				if stream && grant.ctx.Err() == nil {
					t.Fatal("revoked stream not canceled")
				}
			})
		}
	}
}

func TestTrustedBrowserTabAdmissionAfterLeaseLapse(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%v", stream), func(t *testing.T) {
			l, cookie, _ := activatedTestLauncher(newCoreClient("unused", nil))
			req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:12345/api/v1/events", nil)
			req.AddCookie(cookie)
			grant, ok := l.authorizeBrowser(httptest.NewRecorder(), req, false, true)
			if !ok {
				t.Fatal("authorization failed")
			}
			defer grant.done()
			// A lease can lapse while this browser remains trusted and activated.
			l.renewTab(testClientID, testTabID, testLoadID)
			l.cancelTabLeases(testClientID)
			release, admitted := l.admitBrowserTab(grant, testTabID, testLoadID, stream)
			defer release()
			if !admitted || !l.tabLive() || len(l.tabLeases) != 1 || grant.ctx.Err() != nil {
				t.Fatalf("trusted reconnect refused: admitted=%v live=%v leases=%d err=%v", admitted, l.tabLive(), len(l.tabLeases), grant.ctx.Err())
			}
		})
	}
}
