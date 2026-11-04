package webui

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
)

type allowlistFile struct {
	Allowed [][2]string `json:"allowed"`
}

// routeInFile applies the file's pattern language: {} is one non-empty segment, and {}:verb is a non-empty name, a colon
// and exactly that verb. The mock server of the browser tests applies the same rule in JavaScript.
func routeInFile(file allowlistFile, method, route string) bool {
	if !strings.HasPrefix(route, "/v1/") {
		return false
	}
	segments := strings.Split(strings.TrimPrefix(route, "/v1/"), "/")
	for _, entry := range file.Allowed {
		if entry[0] != method {
			continue
		}
		pattern := strings.Split(strings.TrimPrefix(entry[1], "/v1/"), "/")
		if len(pattern) != len(segments) {
			continue
		}
		matched := true
		for index, want := range pattern {
			got := segments[index]
			switch {
			case want == "{}":
				matched = got != ""
			case strings.HasPrefix(want, "{}:"):
				colon := strings.Index(got, ":")
				matched = colon > 0 && got[colon+1:] == strings.TrimPrefix(want, "{}:")
			default:
				matched = got == want
			}
			if !matched {
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

// The checked-in allowlist file and browserRouteAllowed agree on every listed route, on each of those routes with another
// method, with a segment added or removed, and on every path the allowlist test spells out.
func TestBrowserRouteAllowlistFileMatchesTheProxyRule(t *testing.T) {
	data, err := os.ReadFile("browser-route-allowlist.json")
	if err != nil {
		t.Fatal(err)
	}
	var file allowlistFile
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	if len(file.Allowed) == 0 {
		t.Fatal("the allowlist file lists nothing")
	}
	methods := []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}
	probes := map[string]bool{}
	for _, entry := range file.Allowed {
		concrete := strings.ReplaceAll(entry[1], "{}", "x1")
		probes[concrete] = true
		probes[concrete+"/extra"] = true
		probes[concrete[:strings.LastIndex(concrete, "/")]] = true
		probes[strings.Replace(concrete, "x1", "", 1)] = true
		probes[strings.Replace(concrete, ":", ":no", 1)] = true
	}
	for _, known := range browserRouteCases {
		probes[known.path] = true
	}
	for _, route := range []string{"/v1", "/v1/", "/v1/members/x1:other", "/v1/members/:dismiss", "/v1/../control/status", "/v1/members//room-actions",
		"/v1/deliveries", "/v1/events/extra", "/v1/sessions/operator", "/v1/session", "/v1/managed/members/x1:fence-deliveries"} {
		probes[route] = true
	}
	for route := range probes {
		for _, method := range methods {
			_, real := browserRouteAllowed(method, route, "")
			if filed := routeInFile(file, method, route); filed != real {
				t.Errorf("%s %s: file says %t, browserRouteAllowed says %t", method, route, filed, real)
			}
		}
	}
	for _, entry := range file.Allowed {
		route := strings.ReplaceAll(entry[1], "{}", "x1")
		if _, real := browserRouteAllowed(entry[0], route, ""); !real {
			t.Errorf("listed route %s %s is refused by browserRouteAllowed", entry[0], entry[1])
		}
	}
}

// Storage diagnostics must cross both browser route gates before it can reach the core.
func TestBrowserStorageDiagnosticsRoute(t *testing.T) {
	data, err := os.ReadFile("browser-route-allowlist.json")
	if err != nil {
		t.Fatal(err)
	}
	var file allowlistFile
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method, route string
		want          bool
	}{
		{http.MethodGet, "/v1/diagnostics/storage", true},
		{http.MethodPost, "/v1/diagnostics/storage", false},
		{http.MethodGet, "/v1/diagnostics/storage/extra", false},
		{http.MethodGet, "/v1/diagnostics", false},
	} {
		t.Run(tc.method+tc.route, func(t *testing.T) {
			if got := routeInFile(file, tc.method, tc.route); got != tc.want {
				t.Errorf("browser allowlist: got %t, want %t", got, tc.want)
			}
			stream, got := browserRouteAllowed(tc.method, tc.route, "")
			if got != tc.want || stream {
				t.Errorf("proxy: allowed=%t stream=%t, want allowed=%t stream=false", got, stream, tc.want)
			}
		})
	}
}
