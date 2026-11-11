package httpapi

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/session"
)

func TestPluginSourceOuterIntentRefusals(t *testing.T) {
	f := newAPIFixture(t, nil)
	token, _ := bootstrapOperator(t, f, false)
	for _, tc := range []struct {
		method, path string
		source       bool
	}{
		{"POST", "/v1/plugin-packages", true},
		{"POST", "/v1/plugin-packages/pkg_00000000000000000000000000:install", true},
		{"DELETE", "/v1/plugin-packages/pkg_00000000000000000000000000", true},
		{"GET", "/v1/plugins", false},
		{"GET", "/v1/plugin-packages", false},
		{"POST", "/v1/plugin-packages-other", false},
	} {
		for _, values := range [][]string{{"invalid"}, {"use", "passive"}} {
			t.Run(tc.method+tc.path+strings.Join(values, "-"), func(t *testing.T) {
				var output bytes.Buffer
				prior := log.Writer()
				log.SetOutput(&output)
				defer log.SetOutput(prior)
				r := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{}`))
				r.Header.Set("Authorization", session.AuthorizationScheme+" "+token)
				r.Header.Set("Content-Type", "application/json")
				r.Header["Teamup-Intent"] = values
				w := httptest.NewRecorder()
				f.handler.ServeHTTP(w, r)
				var doc struct {
					Error struct {
						Code, Message string
						Details       map[string]any
					}
				}
				if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
					t.Fatal(err)
				}
				cause := "Teamup-Intent must be exactly one of use or passive"
				want := cause
				if tc.source {
					want = "Couldn't read this request. Reload the page and try again."
				}
				if w.Code != 400 || doc.Error.Code != "invalid_request" || doc.Error.Message != want || doc.Error.Details["field"] != "Teamup-Intent" {
					t.Fatalf("response %d %s", w.Code, w.Body)
				}
				if tc.source {
					if strings.Count(output.String(), "invalid_request") != 1 || !strings.Contains(output.String(), cause) {
						t.Fatalf("expected one code/cause log: %q", output.String())
					}
				} else if output.Len() != 0 {
					t.Fatalf("other route gained logging: %q", output.String())
				}
			})
		}
	}
}
