package webui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestCoreTabSingleFlightAndRoomReplacement(t *testing.T) {
	client := newCoreClient("unused", nil)
	var mu sync.Mutex
	boots := 0
	expiredHandle := ""
	current := map[string]string{}
	owners := map[string]string{}
	client.httpClient.Transport = budgetTransport(func(req *http.Request) (*http.Response, error) {
		mu.Lock()
		defer mu.Unlock()
		status := 200
		body := `{}`
		if req.URL.Path == "/v1/sessions/operator" {
			var d struct {
				Client string          `json:"client"`
				Tab    string          `json:"tab"`
				Load   json.RawMessage `json:"load"`
			}
			if err := json.NewDecoder(req.Body).Decode(&d); err != nil || d.Client != testClientID || d.Load != nil {
				t.Errorf("bootstrap identity %v %v", d, err)
			}
			boots++
			handle := fmt.Sprintf("fake-%d", boots)
			key := d.Client + "/" + d.Tab
			current[key] = handle
			owners[handle] = key
			status = 201
			body = fmt.Sprintf(`{"session_handle":%q,"connector_protocol":1}`, handle)
		} else {
			handle := strings.TrimPrefix(req.Header.Get("Authorization"), "TeamupSession ")
			if handle == expiredHandle {
				status = 401
				body = `{"error":{"code":"unauthenticated"}}`
			} else if current[owners[handle]] != handle {
				status = 401
				body = `{"error":{"code":"replaced","message":"room's original refusal"}}`
			}
		}
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	a := testBrowserContext()
	b := withBrowserConnection(context.Background(), testClientID, strings.Repeat("b", 32), testLoadID)
	get := func(ctx context.Context) int {
		res, err := client.authorizedRequest(ctx, "GET", "/v1/snapshot", nil, nil, intentPassive)
		if err != nil {
			t.Error(err)
			return 0
		}
		defer res.Body.Close()
		return res.StatusCode
	}
	var group sync.WaitGroup
	for range 20 {
		group.Add(1)
		go func() {
			defer group.Done()
			if get(a) != 200 {
				t.Error("first tab refused")
			}
		}()
	}
	group.Wait()
	if boots != 1 {
		t.Fatalf("single-flight %d", boots)
	}
	if get(b) != 200 || boots != 2 {
		t.Fatal("independent tab failed")
	}
	duplicate := withBrowserConnection(context.Background(), testClientID, testTabID, strings.Repeat("c", 32))
	if get(duplicate) != 200 || boots != 3 {
		t.Fatal("new load did not bootstrap")
	}
	res, err := client.authorizedRequest(a, "GET", "/v1/snapshot", nil, nil, intentPassive)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 401 || string(data) != `{"error":{"code":"replaced","message":"room's original refusal"}}` || boots != 3 {
		t.Fatalf("not genuine replacement: %d %s, boots %d", res.StatusCode, data, boots)
	}
	if get(b) != 200 {
		t.Fatal("replacement affected other tab")
	}
	if status := get(a); status != 401 || boots != 3 {
		t.Fatalf("late old-load request: status=%d boots=%d; must keep the room refusal without bootstrap", status, boots)
	}
	if status := get(duplicate); status != 200 || boots != 3 {
		t.Fatalf("late old-load request replaced the newer page: status=%d boots=%d", status, boots)
	}
	// Once the room ages out its replaced tombstone, its ordinary 401 must
	// still be forwarded without dropping the launcher's ended-pair marker.
	expiredHandle = "fake-1"
	for range 2 {
		if status := get(a); status != 401 || boots != 3 {
			t.Fatalf("aged-out old handle: status=%d boots=%d", status, boots)
		}
	}
	client.mu.Lock()
	count := len(client.tabs)
	client.mu.Unlock()
	if count != 3 {
		t.Fatalf("replaced pair must remain ended until lease cleanup: %d", count)
	}
	if err := client.closeTab(context.Background(), testClientID, tabLoadKey{testTabID, testLoadID}); err != nil {
		t.Fatal(err)
	}
	client.mu.Lock()
	count = len(client.tabs)
	client.mu.Unlock()
	if count != 2 || get(duplicate) != 200 || boots != 3 {
		t.Fatalf("old-pair cleanup affected the newer load: tabs=%d boots=%d", count, boots)
	}
}

func TestCoreBootstrapSingleFlightIsPerPairAndWaitHonorsContext(t *testing.T) {
	client := newCoreClient("unused", nil)
	started, release := make(chan struct{}), make(chan struct{})
	var releaseOnce, startedOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	var slowBoots atomic.Int32
	client.httpClient.Transport = budgetTransport(func(req *http.Request) (*http.Response, error) {
		var doc struct {
			Tab string `json:"tab"`
		}
		if err := json.NewDecoder(req.Body).Decode(&doc); err != nil {
			return nil, err
		}
		if doc.Tab == testTabID {
			slowBoots.Add(1)
			startedOnce.Do(func() { close(started) })
			select {
			case <-release:
			case <-req.Context().Done():
				return nil, req.Context().Err()
			}
		}
		return &http.Response{StatusCode: 201, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(fmt.Sprintf(`{"session_handle":%q,"connector_protocol":1}`, doc.Tab)))}, nil
	})
	ctx, cancel := context.WithTimeout(testBrowserContext(), 10*time.Second)
	defer cancel()
	first := make(chan error, 1)
	go func() { first <- client.bootstrapOperator(ctx) }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("first pair never started")
	}
	other := make(chan error, 1)
	go func() {
		other <- client.bootstrapOperator(withBrowserConnection(ctx, testClientID, strings.Repeat("b", 32), testLoadID))
	}()
	select {
	case err := <-other:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(2 * time.Second):
		t.Error("a slow pair's bootstrap blocked an independent pair")
	}
	waitCtx, stopWait := context.WithTimeout(ctx, 20*time.Millisecond)
	defer stopWait()
	waiter := make(chan error, 1)
	go func() { waiter <- client.bootstrapOperator(waitCtx) }()
	select {
	case err := <-waiter:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("pending-pair waiter: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Error("pending-pair waiter ignored cancellation")
	}
	releaseOnce.Do(func() { close(release) })
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if err := client.bootstrapOperator(ctx); err != nil {
		t.Fatal(err)
	}
	if count := slowBoots.Load(); count != 1 {
		t.Fatalf("same pair bootstrapped %d times", count)
	}
}

func TestCoreBootstrapDoesNotPublishAfterPairCleanup(t *testing.T) {
	client := newCoreClient("unused", nil)
	started, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	var closes atomic.Int32
	client.httpClient.Transport = budgetTransport(func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodDelete {
			closes.Add(1)
			return &http.Response{StatusCode: 204, Header: http.Header{}, Body: http.NoBody}, nil
		}
		close(started)
		select {
		case <-release:
		case <-req.Context().Done():
			return nil, req.Context().Err()
		}
		return &http.Response{StatusCode: 201, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"session_handle":"late-admission","connector_protocol":1}`))}, nil
	})
	ctx, cancel := context.WithTimeout(testBrowserContext(), 5*time.Second)
	defer cancel()
	finished := make(chan error, 1)
	go func() { finished <- client.bootstrapOperator(ctx) }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("bootstrap did not start")
	}
	if err := client.closeTab(ctx, testClientID, tabLoadKey{testTabID, testLoadID}); err != nil {
		t.Fatal(err)
	}
	releaseOnce.Do(func() { close(release) })
	if err := <-finished; err == nil {
		t.Fatal("an ended pair published its late admission")
	}
	client.mu.Lock()
	remaining := len(client.tabs)
	client.mu.Unlock()
	if remaining != 0 || closes.Load() != 1 {
		t.Fatalf("late admission cleanup: pairs=%d DELETEs=%d", remaining, closes.Load())
	}
}
func TestSamePairStreamAdmissionDoesNotCancel(t *testing.T) {
	fixture := newCoreFixture(t)
	l, err := newLauncher(testBootstrap(t, fixture.socketPath), Options{})
	if err != nil {
		t.Fatal(err)
	}
	first, one := l.claimTabStream(context.Background(), testClientID, testTabID, testLoadID, true)
	defer one()
	second, two := l.claimTabStream(context.Background(), testClientID, testTabID, testLoadID, true)
	defer two()
	select {
	case <-first.Done():
		t.Fatal("launcher decided replacement")
	case <-second.Done():
		t.Fatal("new call ended")
	default:
	}
	one()
	select {
	case <-second.Done():
		t.Fatal("sibling release cancelled current stream")
	default:
	}
	l.cancelTabLeases("")
}

func TestCloseClientTabsUsesEmptyDeleteAndLeavesOtherClient(t *testing.T) {
	client := newCoreClient("unused", nil)
	var mu sync.Mutex
	opens := 0
	var closed []string
	client.httpClient.Transport = budgetTransport(func(req *http.Request) (*http.Response, error) {
		mu.Lock()
		defer mu.Unlock()
		status := http.StatusOK
		body := "{}"
		if req.URL.Path == "/v1/sessions/operator" {
			opens++
			status = 201
			body = fmt.Sprintf(`{"session_handle":"fake-close-%d","connector_protocol":1}`, opens)
		}
		if req.Method == http.MethodDelete {
			if req.URL.Path != "/v1/session" || req.URL.RawQuery != "" || req.Body != nil {
				t.Error("close changed DELETE wire")
			}
			closed = append(closed, req.Header.Get("Authorization"))
			status = 204
		}
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	for _, identity := range []struct{ client, tab string }{{testClientID, testTabID}, {testClientID, strings.Repeat("c", 32)}, {"other-client", strings.Repeat("d", 32)}} {
		ctx := withBrowserConnection(context.Background(), identity.client, identity.tab, testLoadID)
		if err := client.bootstrapOperator(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := client.closeClientTabs(context.Background(), testClientID); err != nil {
		t.Fatal(err)
	}
	if len(closed) != 2 {
		t.Fatalf("closed %d sessions, want2", len(closed))
	}
	client.mu.Lock()
	remaining := len(client.tabs)
	client.mu.Unlock()
	if remaining != 1 {
		t.Fatalf("other client's session was removed: %d", remaining)
	}
}

func TestExpiredLeaseCallbackCannotEndNewLease(t *testing.T) {
	f := newCoreFixture(t)
	scheduler := &tabTestScheduler{}
	l, err := newLauncher(testBootstrap(t, f.socketPath), Options{AfterFunc: scheduler.afterFunc})
	if err != nil {
		t.Fatal(err)
	}
	_, release := l.claimTabStream(context.Background(), testClientID, testTabID, testLoadID, true)
	l.renewTab(testClientID, testTabID, testLoadID)
	scheduler.mu.Lock()
	old := scheduler.timers[0]
	latest := scheduler.timers[len(scheduler.timers)-1]
	scheduler.mu.Unlock()
	latest.callback()
	release()
	fresh, finish := l.claimTabStream(context.Background(), testClientID, testTabID, testLoadID, true)
	defer finish()
	old.callback()
	select {
	case <-fresh.Done():
		t.Fatal("old callback expired a different lease with a reused generation")
	default:
	}
	l.cancelTabLeases("")
}
