package webui

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPluginSourceProxy(t *testing.T) {
	for _, tc := range []struct{ method, path string }{
		{"POST", "/v1/plugin-packages"}, {"POST", "/v1/plugin-packages/pkg_00000000000000000000000000:install"}, {"DELETE", "/v1/plugin-packages/pkg_00000000000000000000000000"},
	} {
		if _, ok := browserRouteAllowed(tc.method, tc.path, ""); !ok {
			t.Errorf("route refused: %s %s", tc.method, tc.path)
		}
	}
	for _, refuse := range []bool{false, true} {
		t.Run(map[bool]string{false: "stream", true: "401"}[refuse], func(t *testing.T) {
			core := newCoreClient("unused", nil)
			core.tabs = map[tabLoadKey]*tabConn{{testTabID, testLoadID}: {clientID: testClientID, handle: testCoreHandle}}
			var length int64
			var copyErr error
			requests := 0
			core.httpClient.Transport = budgetTransport(func(r *http.Request) (*http.Response, error) {
				requests++
				status := 200
				body := `{}`
				if refuse {
					status = 401
					body = `{"error":{"code":"unauthenticated"}}`
				} else {
					length, copyErr = io.Copy(io.Discard, r.Body)
				}
				return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			instance, cookie, _ := activatedTestLauncher(core)
			path := "/api/v1/plugin-packages"
			r := httptest.NewRequest("POST", "http://127.0.0.1:12345"+path, strings.NewReader(strings.Repeat("x", 20<<20)))
			addTestBrowserIdentity(r)
			r.AddCookie(cookie)
			r.Header.Set("Origin", "http://127.0.0.1:12345")
			r.Header.Set("X-Teamup-CSRF", "csrf")
			r.Header.Set("Content-Type", "multipart/form-data; boundary=test")
			w := httptest.NewRecorder()
			instance.proxyAPI(w, r, path)
			if refuse {
				if w.Code != 503 || requests != 1 || !strings.Contains(w.Body.String(), "room_reconnecting") {
					t.Fatalf("refusal %d %s requests=%d", w.Code, w.Body, requests)
				}
			} else if w.Code != 200 || length != 20<<20 || copyErr != nil {
				t.Fatalf("stream %d length=%d err=%v", w.Code, length, copyErr)
			}
		})
	}
}
