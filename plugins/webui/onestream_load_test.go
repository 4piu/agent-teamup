package webui

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	loadOne   = "11111111111111111111111111111111"
	loadTwo   = "22222222222222222222222222222222"
	loadThree = "33333333333333333333333333333333"
)

// roomRecorder is a fake room: it hands out one handle per bootstrap and
// records what each handle was used for.
type roomRecorder struct {
	mu         sync.Mutex
	bootstraps []string // tab:load order is not visible to the room; count only
	handles    int
	activity   map[string]int  // handle -> activity posts
	closed     map[string]bool // handle -> DELETE /v1/session seen
	refuseOnce string          // a code answered once to /v1/activity
}

func (room *roomRecorder) RoundTrip(r *http.Request) (*http.Response, error) {
	room.mu.Lock()
	defer room.mu.Unlock()
	w := httptest.NewRecorder()
	handle := strings.TrimPrefix(r.Header.Get("Authorization"), teamupAuthorizationScheme+" ")
	switch {
	case r.URL.Path == "/v1/sessions/operator":
		room.handles++
		room.bootstraps = append(room.bootstraps, fmt.Sprint(room.handles))
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"session_handle":"handle-%d","connection_id":"conn-%d","connector_protocol":1,"session":{"expires_at":"2030-01-01T00:00:00Z"}}`, room.handles, room.handles)
	case r.Method == http.MethodDelete && r.URL.Path == "/v1/session":
		room.closed[handle] = true
		w.WriteHeader(http.StatusNoContent)
	case r.URL.Path == "/v1/activity":
		if room.refuseOnce != "" {
			code := room.refuseOnce
			room.refuseOnce = ""
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = fmt.Fprintf(w, `{"error":{"code":%q}}`, code)
			break
		}
		room.activity[handle]++
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
	return w.Result(), nil
}

func newLoadTestLauncher(t *testing.T) (*launcher, *roomRecorder, *bytes.Buffer) {
	t.Helper()
	room := &roomRecorder{activity: map[string]int{}, closed: map[string]bool{}}
	client := &coreClient{tabs: map[tabLoadKey]*tabConn{}, httpClient: &http.Client{Transport: room}}
	scheduler := &tabTestScheduler{}
	l := &launcher{core: client, options: Options{ActivityInterval: time.Hour, TabLease: 3 * time.Minute, ShutdownTimeout: time.Second, AfterFunc: scheduler.afterFunc},
		tabConnected: make(chan struct{}, 1), activated: map[string]string{testClientID: "csrf"}}
	client.loadEnded = l.loadEnded
	logs := &bytes.Buffer{}
	previous := launcherLog
	launcherLog = logs
	t.Cleanup(func() { launcherLog = previous })
	return l, room, logs
}

// page is one load of a tab: it asks to be admitted, then its first room request
// opens its connection, as the proxy does.
func (l *launcher) page(load string) (admitted bool, err error) {
	grant := &browserGrant{clientID: testClientID, ctx: context.Background()}
	_, admitted = l.admitBrowserTab(grant, testTabID, load, false)
	if !admitted {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(withBrowserConnection(context.Background(), testClientID, testTabID, load), time.Second)
	defer cancel()
	return true, l.core.activity(ctx)
}

// A-1 (OL-1, OL-2): three loads of one tab, the first two pages gone; only the
// newest holds a room session, the older leases end "newer load", and no
// request of an older load opens a connection again.
func TestNewestLoadHoldsTheTabAndOlderLoadsNeverReconnect(t *testing.T) {
	l, room, logs := newLoadTestLauncher(t)
	for _, load := range []string{loadOne, loadTwo, loadThree} {
		if ok, err := l.page(load); !ok || err != nil {
			t.Fatalf("load %s: admitted=%v err=%v", load, ok, err)
		}
	}
	if len(l.tabLeases) != 1 {
		t.Fatalf("%d live leases, want only the newest", len(l.tabLeases))
	}
	if !room.closed["handle-1"] || !room.closed["handle-2"] || room.closed["handle-3"] {
		t.Fatalf("closed connections = %v, want the first two only", room.closed)
	}
	before := room.handles
	// 60 s of the older pages' heartbeats and activity posts, and the newest's.
	for second := 0; second < 60; second += 10 {
		for _, load := range []string{loadOne, loadTwo} {
			if ok, _ := l.page(load); ok {
				t.Fatalf("load %s was admitted after a newer load took the tab", load)
			}
			ctx := withBrowserConnection(context.Background(), testClientID, testTabID, load)
			if err := l.core.activity(ctx); err == nil {
				t.Fatalf("an activity post of the ended load %s succeeded", load)
			}
		}
		if ok, err := l.page(loadThree); !ok || err != nil {
			t.Fatalf("the newest load was refused: %v %v", ok, err)
		}
	}
	if room.handles != before {
		t.Fatalf("%d bootstraps after the takeover, want none", room.handles-before)
	}
	for _, load := range []string{loadOne, loadTwo} {
		want := fmt.Sprintf("tab %s load %s: lease ended (newer load)", testTabID, load)
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("log lacks %q:\n%s", want, logs)
		}
	}
	for _, load := range []string{loadOne, loadTwo, loadThree} {
		if want := fmt.Sprintf("tab %s load %s: bootstrap opened conn-", testTabID, load); !strings.Contains(logs.String(), want) {
			t.Fatalf("log lacks %q", want)
		}
	}
	if strings.Contains(logs.String(), "handle-") || strings.Contains(logs.String(), "csrf") {
		t.Fatalf("log carries a handle or token:\n%s", logs)
	}
}

// A-2 (OL-1): other tabs of the browser and the same tab of another browser
// are not displaced.
func TestOtherTabsAndBrowsersKeepTheirLeases(t *testing.T) {
	l, _, logs := newLoadTestLauncher(t)
	const otherTab = "0123456789abcdef0123456789abcdee"
	l.renewTab(testClientID, testTabID, loadOne)
	l.renewTab(testClientID, otherTab, loadTwo)
	l.renewTab("wcl_other", testTabID, loadThree)
	if len(l.tabLeases) != 3 || strings.Contains(logs.String(), "lease ended") {
		t.Fatalf("%d leases, log %q: want all three live", len(l.tabLeases), logs)
	}
}

// A-3 (OL-3): a 401 unauthenticated on the newest load's connection is
// repaired once, as before.
func TestNewestLoadReconnectsOnceOnUnauthenticated(t *testing.T) {
	l, room, logs := newLoadTestLauncher(t)
	for _, load := range []string{loadOne, loadThree} {
		if ok, err := l.page(load); !ok || err != nil {
			t.Fatal(ok, err)
		}
	}
	before := room.handles
	room.mu.Lock()
	room.refuseOnce = "unauthenticated"
	room.mu.Unlock()
	ctx := withBrowserConnection(context.Background(), testClientID, testTabID, loadThree)
	if err := l.core.activity(ctx); err != nil {
		t.Fatal(err)
	}
	if room.handles != before+1 {
		t.Fatalf("%d bootstraps for the repair, want 1", room.handles-before)
	}
	if want := fmt.Sprintf("tab %s load %s: refused unauthenticated", testTabID, loadThree); !strings.Contains(logs.String(), want) {
		t.Fatalf("log lacks %q", want)
	}
	_ = io.Discard
}

// OL-4: expiry, revocation and stop each log their own reason.
func TestLeaseEndLogsItsReason(t *testing.T) {
	l, _, logs := newLoadTestLauncher(t)
	l.renewTab(testClientID, testTabID, loadOne)
	lease := l.tabLeases[tabLeaseKey(testClientID, testTabID, loadOne)]
	l.expireTab(tabLeaseKey(testClientID, testTabID, loadOne), lease, lease.generation)
	l.renewTab(testClientID, testTabID, loadTwo)
	l.cancelTabLeases(testClientID)
	l.renewTab(testClientID, testTabID, loadThree)
	l.cancelTabLeases("")
	for _, why := range []string{"expired", "revoked", "stopped"} {
		if !strings.Contains(logs.String(), "lease ended ("+why+")") {
			t.Fatalf("log lacks %q:\n%s", why, logs)
		}
	}
}

// OL-2: a request of an older load after a newer one took the tab is answered
// 401 `replaced` (the page shows R-38 and stops), takes no lease and opens no
// room session, for a proxied request and for a lease renewal.
func TestEndedLoadIsAnsweredReplacedAndOpensNothing(t *testing.T) {
	room := &roomRecorder{activity: map[string]int{}, closed: map[string]bool{}}
	client := &coreClient{tabs: map[tabLoadKey]*tabConn{}, httpClient: &http.Client{Transport: room}}
	l, cookie, _ := activatedTestLauncher(client)
	l.tabConnected = make(chan struct{}, 1)
	client.loadEnded = l.loadEnded
	for _, load := range []string{loadOne, loadThree} {
		grant := &browserGrant{clientID: testClientID, ctx: context.Background()}
		if _, ok := l.admitBrowserTab(grant, testTabID, load, false); !ok {
			t.Fatalf("load %s refused", load)
		}
		ctx := withBrowserConnection(context.Background(), testClientID, testTabID, load)
		if err := client.activity(ctx); err != nil {
			t.Fatal(err)
		}
	}
	bootstraps, leases := room.handles, len(l.tabLeases)
	recorder := httptest.NewRecorder()
	request := browserRequest(t, http.MethodGet, "http://127.0.0.1:12345/api/v1/channels?tab="+testTabID+"&load="+loadOne, cookie, nil)
	l.proxyAPI(recorder, request, "/api/v1/channels")
	if recorder.Code != http.StatusUnauthorized || !strings.Contains(recorder.Body.String(), `"code":"replaced"`) {
		t.Fatalf("proxied request of the ended load: %d %s", recorder.Code, recorder.Body)
	}
	if room.handles != bootstraps || len(l.tabLeases) != leases {
		t.Fatalf("the ended load opened a session or took a lease: bootstraps %d->%d leases %d->%d", bootstraps, room.handles, leases, len(l.tabLeases))
	}
	// The newest load is still served.
	if _, ok := l.admitBrowserTab(&browserGrant{clientID: testClientID, ctx: context.Background()}, testTabID, loadThree, false); !ok {
		t.Fatal("the newest load was refused")
	}
}

// OL-1: the displaced load's open event stream ends when the newer load takes
// the tab.
func TestDisplacedLoadsStreamEnds(t *testing.T) {
	l, _, _ := newLoadTestLauncher(t)
	streamCtx, release := l.claimTabStream(context.Background(), testClientID, testTabID, loadOne)
	defer release()
	if streamCtx.Err() != nil {
		t.Fatal("the stream ended before a newer load")
	}
	l.renewTab(testClientID, testTabID, loadTwo)
	if streamCtx.Err() == nil {
		t.Fatal("the older load's stream stayed open after a newer load took the tab")
	}
}

// Once the newest lease lapses and the tab has no live lease, the ended loads
// are forgotten.
func TestEndedLoadsAreForgottenWhenTheTabLapses(t *testing.T) {
	l, _, _ := newLoadTestLauncher(t)
	l.renewTab(testClientID, testTabID, loadOne)
	l.renewTab(testClientID, testTabID, loadTwo)
	if !l.loadEnded(testClientID, testTabID, loadOne) {
		t.Fatal("the older load was not marked ended")
	}
	key := tabLeaseKey(testClientID, testTabID, loadTwo)
	lease := l.tabLeases[key]
	l.expireTab(key, lease, lease.generation)
	if l.loadEnded(testClientID, testTabID, loadOne) || len(l.endedLoads) != 0 {
		t.Fatalf("ended loads remain after the tab lapsed: %v", l.endedLoads)
	}
}

// F-1: closing a displaced load's room connection is a room call; it must not
// hold the lock every browser request's admission takes.
func TestSlowRoomCloseDoesNotStallAdmission(t *testing.T) {
	block, entered := make(chan struct{}), make(chan struct{}, 1)
	room := &roomRecorder{activity: map[string]int{}, closed: map[string]bool{}}
	client := &coreClient{tabs: map[tabLoadKey]*tabConn{}, httpClient: &http.Client{Transport: activityRoundTrip(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodDelete {
			entered <- struct{}{}
			<-block
		}
		return room.RoundTrip(r)
	})}}
	l, _, _ := newLoadTestLauncher(t)
	l.core = client
	client.loadEnded = l.loadEnded
	if ok, err := l.page(loadOne); !ok || err != nil {
		t.Fatal(ok, err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		l.admitBrowserTab(&browserGrant{clientID: testClientID, ctx: context.Background()}, testTabID, loadTwo, false)
	}()
	<-entered // the close of load one's connection is now waiting on the room
	locked := make(chan bool, 1)
	go func() {
		l.authMu.Lock()
		l.authMu.Unlock()
		locked <- true
	}()
	select {
	case <-locked:
	case <-time.After(time.Second):
		t.Fatal("admission lock held while the room close was pending")
	}
	close(block)
	<-done
}

// claimTabStream and renewTab are the admission path's lease steps with the
// displaced leases closed at once; production closes them after releasing
// authMu (admitBrowserTab), tests call these directly.
func (launcher *launcher) claimTabStream(parent context.Context, clientID, tab, load string) (context.Context, func()) {
	ctx, release, displaced := launcher.claimTabStreamD(parent, clientID, tab, load)
	launcher.endDisplaced(displaced)
	return ctx, release
}

func (launcher *launcher) renewTab(clientID, tab, load string) {
	launcher.endDisplaced(launcher.renewTabD(clientID, tab, load))
}
