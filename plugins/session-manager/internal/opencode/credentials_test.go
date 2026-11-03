package opencode

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHasActiveCredential(t *testing.T) {
	for _, tc := range []struct {
		name      string
		status    int
		body      string
		want      bool
		wantError bool
	}{
		{name: "active", status: 200, body: `{"data":[{"id":"c","integrationID":"opencode","label":"Default","active":true,"value":{"access_token":"private-credential-value"}}]}`, want: true},
		{name: "inactive", status: 200, body: `{"data":[{"active":false}]}`},
		{name: "empty", status: 200, body: `{"data":[]}`},
		{name: "mixed", status: 200, body: `{"data":[{"active":false},{"active":true}]}`, want: true},
		{name: "active first", status: 200, body: `{"data":[{"active":true},{"active":false}]}`, want: true},
		{name: "missing active flag", status: 200, body: `{"data":[{}]}`, wantError: true},
		{name: "server unavailable", status: 500, body: `private-credential-value`, wantError: true},
		{name: "unexpected success status", status: 201, body: `{"data":[]}`, wantError: true},
		{name: "malformed JSON", status: 200, body: `{"data":[private-credential-value`, wantError: true},
		{name: "missing list", status: 200, body: `{}`, wantError: true},
		{name: "invalid active flag", status: 200, body: `{"data":[{"active":"private-credential-value"}]}`, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/credential" {
					t.Errorf("request=%s %s", r.Method, r.URL.Path)
				}
				if u, p, ok := r.BasicAuth(); !ok || u != "opencode" || p != "secret" {
					t.Error("missing private auth")
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer s.Close()
			base, err := parseStartup([]byte(`{"url":"` + s.URL + `"}`))
			if err != nil {
				t.Fatal(err)
			}
			c := &Controller{baseURL: base, password: "secret", client: s.Client()}
			got, err := c.HasActiveCredential(context.Background())
			if got != tc.want || (err != nil) != tc.wantError {
				t.Fatalf("active=%v error=%v, want active=%v error=%v", got, err, tc.want, tc.wantError)
			}
			if err != nil && strings.Contains(err.Error(), "private-credential-value") {
				t.Fatal("credential value leaked in error")
			}
		})
	}
}
