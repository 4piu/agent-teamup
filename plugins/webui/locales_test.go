package webui

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLocaleCatalogRoute(t *testing.T) {
	// A nil core makes this an offline launcher: the catalog has to be local.
	launcher := &launcher{
		entryPath:         "/room/",
		authenticatedPath: "/room/c/paired/",
		aliases:           map[string]bool{"example.com:80": true},
	}
	get := func(method, path string) *httptest.ResponseRecorder {
		t.Helper()
		recorder := httptest.NewRecorder()
		launcher.ServeHTTP(recorder, httptest.NewRequest(method, "http://example.com"+path, nil))
		return recorder
	}
	for _, prefix := range []string{launcher.entryPath, launcher.authenticatedPath} {
		script := get(http.MethodGet, prefix+"app.js")
		if script.Code != http.StatusOK {
			t.Fatalf("%sapp.js: status = %d", prefix, script.Code)
		}
		for _, name := range []string{"zh.json", "fr.json", "ru.json", "es.json", "ar.json"} {
			t.Run(prefix+name, func(t *testing.T) {
				response := get(http.MethodGet, prefix+"locales/"+name)
				if response.Code != http.StatusOK {
					t.Fatalf("status = %d, want 200", response.Code)
				}
				if got := response.Header().Get("Content-Type"); got != "application/json" {
					t.Errorf("Content-Type = %q, want application/json", got)
				}
				if got, want := response.Header().Get("Cache-Control"), script.Header().Get("Cache-Control"); got != want {
					t.Errorf("Cache-Control = %q, app.js = %q", got, want)
				}
				catalog, err := assets.ReadFile("frontend/src/locales/" + name)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(response.Body.Bytes(), catalog) {
					t.Errorf("response body differs from embedded %s", name)
				}
				var body map[string]string
				if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || body == nil {
					t.Errorf("expected a JSON object of strings, got error %v", err)
				}
			})
		}
		for _, name := range []string{"en.json", "xx.json", "../app.js", "%2e%2e/app.js", "fr.json/extra", "fr.json?other=1"} {
			t.Run(prefix+name, func(t *testing.T) {
				if got := get(http.MethodGet, prefix+"locales/"+name).Code; got != http.StatusNotFound {
					t.Errorf("status = %d, want 404", got)
				}
			})
		}
		if got := get(http.MethodPost, prefix+"locales/zh.json").Code; got != http.StatusNotFound {
			t.Errorf("POST %slocales/zh.json: status = %d, want 404", prefix, got)
		}
	}
}
