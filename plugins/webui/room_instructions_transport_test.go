package webui

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
)

// Exercise real launcher HTTP/body streaming rather than only route matching:
// 64KiB valid policy can occupy 384KiB when JSON escaped on both directions.
func TestRoomInstructionsProxyWholeEscapedCASAndIntent(t *testing.T) {
	fixture := newCoreFixture(t)
	original := fixture.server.Handler
	var mu sync.Mutex
	text := ""
	revision := 0
	calls := []string{}
	fixture.server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/room/instructions" {
			original.ServeHTTP(w, r)
			return
		}
		if !fixture.authorized(r) {
			http.Error(w, "denied", 401)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, r.Method+" "+r.Header.Get(intentHeader))
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPut {
			var body struct {
				Expected int    `json:"expected_revision"`
				Text     string `json:"text"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode: %v", err)
				w.WriteHeader(400)
				return
			}
			if body.Expected != revision {
				w.WriteHeader(409)
				io.WriteString(w, `{"error":{"code":"revision_conflict"}}`)
				return
			}
			text = body.Text
			revision++
		}
		var author any
		var updated any
		if revision > 0 {
			author = "operator"
			updated = "2026-10-16T07:30:00Z"
		}
		json.NewEncoder(w).Encode(map[string]any{"room_id": "prj_test", "text": text, "revision": revision, "author_role": author, "author_member_id": nil, "updated_at": updated})
	})
	running := startTestLauncher(t, fixture, Options{})
	cookie, csrf := signInBrowser(t, running)
	request := func(method, body string, expectedStatus int) map[string]any {
		t.Helper()
		req := browserRequest(t, method, running.baseURL+"/api/v1/room/instructions", cookie, strings.NewReader(body))
		req.Header.Set("Origin", running.origin)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Teamup-CSRF", csrf)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != expectedStatus {
			t.Fatalf("%s = %d %s", method, resp.StatusCode, raw)
		}
		var value map[string]any
		if err := json.Unmarshal(raw, &value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	if v := request("GET", "", 200); v["revision"] != float64(0) || v["author_role"] != nil {
		t.Fatalf("uninitialized %#v", v)
	}
	large := strings.Repeat("\x00", 65536)
	encoded, _ := json.Marshal(map[string]any{"expected_revision": 0, "text": large})
	if len(encoded) < 393216 {
		t.Fatal("fixture did not exercise escaped envelope")
	}
	if v := request("PUT", string(encoded), 200); v["text"] != large || v["revision"] != float64(1) {
		t.Fatal("large policy was truncated")
	}
	if v := request("GET", "", 200); v["text"] != large {
		t.Fatal("large read was truncated")
	}
	request("PUT", `{"expected_revision":0,"text":"stale"}`, 409)
	if v := request("GET", "", 200); v["text"] != large {
		t.Fatal("conflict changed text")
	}
	if v := request("PUT", `{"expected_revision":1,"text":""}`, 200); v["text"] != "" || v["revision"] != float64(2) {
		t.Fatal("clear failed")
	}
	mu.Lock()
	defer mu.Unlock()
	if got := strings.Join(calls, ","); got != "GET passive,PUT use,GET passive,PUT use,GET passive,PUT use" {
		t.Fatalf("intents %s", got)
	}
}

func TestRoomInstructionsProxyExactRoutesAndBrowserAuthority(t *testing.T) {
	for _, method := range []string{"GET", "PUT"} {
		if _, ok := browserRouteAllowed(method, "/v1/room/instructions", ""); !ok {
			t.Fatal("required route denied", method)
		}
		for _, path := range []string{"/v1/room", "/v1/room/instructions/extra", "/v1/room//instructions", "/v1/room/other"} {
			if _, ok := browserRouteAllowed(method, path, ""); ok {
				t.Fatal("extra route allowed", method, path)
			}
		}
	}
	for _, method := range []string{"POST", "PATCH", "DELETE"} {
		if _, ok := browserRouteAllowed(method, "/v1/room/instructions", ""); ok {
			t.Fatal("extra method", method)
		}
	}
	running := startTestLauncher(t, newCoreFixture(t), Options{})
	cookie, csrf := signInBrowser(t, running)
	for _, test := range []struct {
		name         string
		cookie       *http.Cookie
		csrf, origin string
		want         int
	}{
		{"no cookie", nil, csrf, running.origin, 401}, {"no csrf", cookie, "", running.origin, 403}, {"foreign origin", cookie, csrf, "http://example.com", 403},
	} {
		req := browserRequest(t, "PUT", running.baseURL+"/api/v1/room/instructions", test.cookie, strings.NewReader(`{"expected_revision":0,"text":"safe"}`))
		req.Header.Set("Origin", test.origin)
		req.Header.Set("X-Teamup-CSRF", test.csrf)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != test.want {
			t.Fatalf("%s = %d", test.name, resp.StatusCode)
		}
	}
}
