package webui

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type activityRoundTrip func(*http.Request) (*http.Response, error)

func (f activityRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestActivityUsesLiveTabSessionAndRoomRefusalRules(t *testing.T) {
	for _, tc := range []struct {
		name, code                         string
		refusals, wantCalls, wantBootstrap int
		wantError                          bool
	}{
		{name: "signed use", wantCalls: 1},
		{name: "lost room session retries once", code: "unauthenticated", refusals: 1, wantCalls: 2, wantBootstrap: 1},
		{name: "second refusal stops", code: "unauthenticated", refusals: 2, wantCalls: 2, wantBootstrap: 1, wantError: true},
		{name: "replaced load is never bootstrapped", code: "replaced", refusals: 1, wantCalls: 1, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls, bootstraps := 0, 0
			key := tabLoadKey{testTabID, testLoadID}
			conn := &tabConn{clientID: testClientID, handle: "old-tab-session"}
			client := &coreClient{tabs: map[tabLoadKey]*tabConn{key: conn}}
			client.httpClient = &http.Client{Transport: activityRoundTrip(func(r *http.Request) (*http.Response, error) {
				w := httptest.NewRecorder()
				if r.URL.Path == "/v1/sessions/operator" {
					bootstraps++
					if r.Header.Get("Authorization") != "" {
						t.Error("bootstrap carried a session")
					}
					w.WriteHeader(http.StatusCreated)
					_, _ = io.WriteString(w, `{"session_handle":"new-tab-session","connector_protocol":1,"session":{"expires_at":"2030-01-01T00:00:00Z"}}`)
					return w.Result(), nil
				}
				calls++
				want := "TeamupSession old-tab-session"
				if calls > 1 {
					want = "TeamupSession new-tab-session"
				}
				if r.Header.Get("Authorization") != want {
					t.Errorf("activity Authorization=%q, want %q", r.Header.Get("Authorization"), want)
				}
				if r.Method != http.MethodPost || r.URL.Path != "/v1/activity" || r.Header.Get(intentHeader) != intentUse || r.Body != nil {
					t.Errorf("invalid activity request: %s %s intent=%q body=%v", r.Method, r.URL.Path, r.Header.Get(intentHeader), r.Body)
				}
				if calls <= tc.refusals {
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = fmt.Fprintf(w, `{"error":{"code":%q}}`, tc.code)
				} else {
					w.WriteHeader(http.StatusNoContent)
				}
				return w.Result(), nil
			})}
			ctx, cancel := context.WithTimeout(withBrowserConnection(context.Background(), testClientID, testTabID, testLoadID), time.Second)
			defer cancel()
			err := client.activity(ctx)
			if (err != nil) != tc.wantError || calls != tc.wantCalls || bootstraps != tc.wantBootstrap {
				t.Fatalf("activity err=%v calls=%d bootstraps=%d", err, calls, bootstraps)
			}
			if tc.code == "replaced" && !conn.ended {
				t.Fatal("replaced activity connection was not ended")
			}
		})
	}
}

func TestActivityWithoutTabCannotSendUnsignedUse(t *testing.T) {
	calls := 0
	client := &coreClient{httpClient: &http.Client{Transport: activityRoundTrip(func(r *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 204, Body: io.NopCloser(strings.NewReader(""))}, nil
	})}}
	if err := client.activity(context.Background()); err == nil || calls != 0 {
		t.Fatalf("missing tab sent activity: err=%v calls=%d", err, calls)
	}
}

func TestActivityPulseEndsWithItsLease(t *testing.T) {
	for _, revoke := range []bool{false, true} {
		t.Run(fmt.Sprintf("revoked=%v", revoke), func(t *testing.T) {
			started, finished := make(chan struct{}), make(chan struct{})
			key := tabLoadKey{testTabID, testLoadID}
			client := &coreClient{tabs: map[tabLoadKey]*tabConn{key: {clientID: testClientID, handle: "tab-session"}}}
			client.httpClient = &http.Client{Transport: activityRoundTrip(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodDelete {
					w := httptest.NewRecorder()
					w.WriteHeader(http.StatusNoContent)
					return w.Result(), nil
				}
				if r.Header.Get("Authorization") != "TeamupSession tab-session" {
					t.Errorf("pulse did not use selected tab session: %q", r.Header.Get("Authorization"))
				}
				close(started)
				<-r.Context().Done()
				close(finished)
				return nil, r.Context().Err()
			})}
			l := &launcher{core: client, options: Options{ActivityInterval: time.Hour, TabLease: time.Minute, ShutdownTimeout: time.Second, AfterFunc: func(time.Duration, func()) TabLeaseTimer { return &tabTestTimer{} }}, tabConnected: make(chan struct{}, 1)}
			l.renewTab(testClientID, testTabID, testLoadID)
			lease := l.tabLeases[tabLeaseKey(testClientID, testTabID, testLoadID)]
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan struct{})
			go func() { defer close(done); l.activityLoop(ctx) }()
			select {
			case <-started:
			case <-time.After(time.Second):
				t.Fatal("activity pulse did not start")
			}
			if revoke {
				l.cancelTabLeases(testClientID)
			} else {
				l.expireTab(tabLeaseKey(testClientID, testTabID, testLoadID), lease, lease.generation)
			}
			select {
			case <-finished:
			case <-time.After(time.Second):
				t.Fatal("retired lease did not cancel its activity request")
			}
			cancel()
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("activity loop did not stop")
			}
		})
	}
}
