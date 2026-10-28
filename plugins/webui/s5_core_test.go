package webui

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
)

func TestCoreTabSingleFlightAndRoomReplacement(t *testing.T) {
	client := newCoreClient("unused", nil)
	var mu sync.Mutex
	boots := 0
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
			if current[owners[handle]] != handle {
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
	client.mu.Lock()
	count := len(client.tabs)
	client.mu.Unlock()
	if count != 2 {
		t.Fatalf("ended connection retained: %d", count)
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
