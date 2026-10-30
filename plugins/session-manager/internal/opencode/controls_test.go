package opencode

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestP63ControlRequests(t *testing.T) {
	const id = "ses_0123456789abcdefghijklmnop"
	interrupted := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, pass, ok := r.BasicAuth(); !ok || user != "opencode" || pass != "secret" {
			t.Error("missing private auth")
		}
		body, _ := io.ReadAll(r.Body)
		if r.URL.RawQuery != "" {
			t.Errorf("unexpected query %s", r.URL.RawQuery)
		}
		switch r.URL.Path {
		case "/api/session/" + id + "/compact":
			if r.Method != "POST" || string(body) != "{}" {
				t.Errorf("compact %s %s", r.Method, body)
			}
			w.Write([]byte(`{}`))
		case "/api/session/" + id + "/interrupt":
			if r.Method != "POST" || len(body) != 0 {
				t.Errorf("interrupt %s %s", r.Method, body)
			}
			if interrupted {
				w.Write([]byte(`{"interrupted":true}`))
			} else {
				w.Write([]byte(`{"interrupted":false}`))
			}
		case "/api/mcp":
			if r.Method != "GET" {
				t.Errorf("mcp method %s", r.Method)
			}
			w.Write([]byte(`{"data":[{"name":"teamup","status":{"status":"connected"}}]}`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	base, err := parseStartup([]byte(`{"url":"` + server.URL + `"}`))
	if err != nil {
		t.Fatal(err)
	}
	c := &Controller{baseURL: base, password: "secret", client: server.Client()}
	ctx := context.Background()
	if err := c.Compact(ctx, id); err != nil {
		t.Fatal(err)
	}
	if ok, err := c.Interrupt(ctx, id); err != nil || ok {
		t.Fatalf("idle interrupt=%v,%v", ok, err)
	}
	interrupted = true
	if ok, err := c.Interrupt(ctx, id); err != nil || !ok {
		t.Fatalf("busy interrupt=%v,%v", ok, err)
	}
	if statuses, err := c.MCPStatus(ctx); err != nil || statuses["teamup"] != "connected" {
		t.Fatalf("statuses=%v,%v", statuses, err)
	}
}
