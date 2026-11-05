package webui

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPlainwordsProxyReconnect(t *testing.T) {
	for _, tc := range []struct {
		name, method, media, body, code string
		refused                         int
		want                            int
	}{
		{"read", "GET", "", "", "unauthenticated", 1, 200},
		{"early refusal", "POST", "application/json", `{"content":"hello"}`, "unauthenticated", 1, 200},
		{"write", "POST", "application/json", `{"content":"hello"}`, "unauthenticated", 1, 200},
		{"twice", "POST", "application/json", `{"content":"hello"}`, "expired", 2, 503},
		{"streamed upload", "POST", "multipart/form-data; boundary=abc", "upload", "unauthenticated", 1, 503},
		{"replaced", "GET", "", "", "replaced", 1, 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			core := newCoreClient("unused", nil)
			core.tabs = map[tabLoadKey]*tabConn{{testTabID, testLoadID}: {clientID: testClientID, handle: testCoreHandle}}
			requests, bootstraps, admitted := 0, 0, 0
			core.httpClient.Transport = budgetTransport(func(r *http.Request) (*http.Response, error) {
				status, document := 200, `{"ok":true}`
				if r.URL.Path == "/v1/sessions/operator" {
					bootstraps++
					status = 201
					document = `{"session_handle":"new-handle","connector_protocol":1}`
				} else {
					requests++
					var data []byte
					var err error
					if r.Body != nil && !(tc.name == "early refusal" && requests == 1) {
						data, err = io.ReadAll(r.Body)
					}
					if err != nil || (string(data) != tc.body && !(tc.name == "early refusal" && requests == 1)) {
						t.Fatalf("body %q, %v", data, err)
					}
					if r.Header.Get("Idempotency-Key") != "same-key" || r.URL.Query().Get("q") != "hello" {
						t.Fatal("lost request headers or query")
					}
					if requests > 1 && r.Header.Get("Authorization") != teamupAuthorizationScheme+" new-handle" {
						t.Fatalf("authorization %q", r.Header.Get("Authorization"))
					}
					if requests <= tc.refused {
						status = 401
						document = fmt.Sprintf(`{"error":{"code":%q,"message":"internal auth reason"}}`, tc.code)
					} else {
						admitted++
					}
				}
				return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(document))}, nil
			})
			instance, cookie, _ := activatedTestLauncher(core)
			origin := "http://127.0.0.1:12345"
			route := "/api/v1/messages"
			request := httptest.NewRequest(tc.method, origin+route+"?q=hello", strings.NewReader(tc.body))
			addTestBrowserIdentity(request)
			request.AddCookie(cookie)
			request.Header.Set("Origin", origin)
			request.Header.Set("X-Teamup-CSRF", "csrf")
			request.Header.Set("Content-Type", tc.media)
			request.Header.Set("Idempotency-Key", "same-key")
			recorder := httptest.NewRecorder()
			instance.proxyAPI(recorder, request, route)
			if recorder.Code != tc.want {
				t.Fatalf("status %d: %s", recorder.Code, recorder.Body.String())
			}
			if tc.want == 503 && (!strings.Contains(recorder.Body.String(), `"code":"room_reconnecting"`) || strings.Contains(recorder.Body.String(), "internal auth reason")) {
				t.Fatalf("refusal %s", recorder.Body.String())
			}
			if tc.want == 200 && (admitted != 1 || bootstraps != 1 || requests != 2) {
				t.Fatalf("admissions=%d bootstrap=%d requests=%d", admitted, bootstraps, requests)
			}
			if tc.want == 503 && tc.refused == 2 && requests != 2 {
				t.Fatalf("unbounded resend: %d", requests)
			}
			if tc.want == 401 && (requests != 1 || bootstraps != 0 || !strings.Contains(recorder.Body.String(), `"code":"replaced"`)) {
				t.Fatalf("replaced changed: %s", recorder.Body.String())
			}
		})
	}
}
