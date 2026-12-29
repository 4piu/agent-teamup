package webui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
)

type allowlistFile struct {
	Allowed [][2]string `json:"allowed"`
	Icons   []string    `json:"icons"`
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

func readAllowlist(t *testing.T) allowlistFile {
	t.Helper()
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
	return file
}

func TestBrowserRouteAllowlistPageIcons(t *testing.T) {
	want := []string{"/favicon.png", "/apple-touch-icon.png"}
	if got := readAllowlist(t).Icons; !slices.Equal(got, want) {
		t.Fatalf("launcher icons = %q, want %q", got, want)
	}
}

func TestBrowserRouteAllowlistEveryEntryAllowed(t *testing.T) {
	for _, entry := range readAllowlist(t).Allowed {
		route := strings.ReplaceAll(entry[1], "{}", "x1")
		stream, allowed := browserRouteAllowed(entry[0], route, "")
		wantStream := entry[0] == http.MethodGet && route == "/v1/events"
		if !allowed || stream != wantStream {
			t.Errorf("%s %s: allowed=%t stream=%t, want allowed=true stream=%t", entry[0], route, allowed, stream, wantStream)
		}
	}
}

func allowlistProbes(file allowlistFile) map[string]bool {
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
		"/v1/deliveries", "/v1/events/extra", "/v1/sessions/operator", "/v1/session", "/v1/managed/members/x1:fence-deliveries",
		"/v1/workers/x1/conversation/extra", "/v1/plugin-packages/x1:remove", "/v1/plugin-packages/x1:y:install"} {
		probes[route] = true
	}
	return probes
}

func TestBrowserRouteAllowlistNothingElseAllowed(t *testing.T) {
	file := readAllowlist(t)
	for route := range allowlistProbes(file) {
		for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodHead, http.MethodOptions} {
			stream, real := browserRouteAllowed(method, route, "")
			if filed := routeInFile(file, method, route); filed != real {
				t.Errorf("%s %s: file says %t, proxy says %t", method, route, filed, real)
			}
			if want := real && method == http.MethodGet && route == "/v1/events"; stream != want {
				t.Errorf("%s %s: stream=%t, want %t", method, route, stream, want)
			}
		}
	}
}

// Every distinct page call under /api/v1, with query strings removed and
// dynamic segments replaced by concrete samples. Keep this table with client changes.
var pageCalls = [][2]string{
	// state.ts (including roomMutation), attachments.tsx.
	{"POST", "/v1/session:use"},
	{"PUT", "/v1/session/human-status"},
	{"POST", "/v1/session/human-activity"},
	{"GET", "/v1/messages/x1"},
	{"GET", "/v1/messages"},
	{"POST", "/v1/messages"},
	{"GET", "/v1/messages/x1/reactions"},
	{"POST", "/v1/messages/x1/reactions"},
	{"DELETE", "/v1/messages/x1/reactions"},
	{"POST", "/v1/messages/x1/question-batch:submit"},
	{"POST", "/v1/messages/x1/question-batch:withdraw"},
	{"POST", "/v1/messages/x1/question-batch:dismiss"},
	{"GET", "/v1/members/x1"},
	{"PATCH", "/v1/members/x1"},
	{"POST", "/v1/members/x1:dismiss"},
	{"GET", "/v1/members/x1/dismissal"},
	{"PUT", "/v1/members/x1/profile"},
	{"GET", "/v1/members/x1/question-batches"},
	{"GET", "/v1/members/x1/unread"},
	{"GET", "/v1/members/x1/bookmarks"},
	{"PUT", "/v1/members/x1/bookmarks/x2"},
	{"DELETE", "/v1/members/x1/bookmarks/x2"},
	{"POST", "/v1/members/x1/inbox:seen"},
	{"POST", "/v1/members/x1/inbox:seen-through"},
	{"POST", "/v1/channels"},
	{"PATCH", "/v1/channels/x1"},
	{"POST", "/v1/channels/x1:archive"},
	{"POST", "/v1/channels/x1:delete"},
	{"PUT", "/v1/channels/x1/cohort"},
	{"GET", "/v1/channels/x1/instructions"},
	{"PUT", "/v1/channels/x1/instructions"},
	{"GET", "/v1/workers/x1/conversation"},
	{"GET", "/v1/workers/x1/app-commands"},
	{"POST", "/v1/workers/x1/conversation:send"},
	{"GET", "/v1/snapshot"},
	{"GET", "/v1/events"},
	{"GET", "/v1/attachments"},
	{"GET", "/v1/attachments/x1"},
	{"DELETE", "/v1/attachments/x1"},
	// config-settings.ts, project.ts, agents-after-restart.tsx, room-instructions.ts.
	{"GET", "/v1/config"},
	{"PUT", "/v1/config/settings"},
	{"POST", "/v1/config:reload"},
	{"PUT", "/v1/config/plugins/teamup.session-manager"},
	{"GET", "/v1/room/instructions"},
	{"PUT", "/v1/room/instructions"},
	// runtime.ts, including releaseChange and pluginAction.
	{"POST", "/v1/plugin-packages"},
	{"DELETE", "/v1/plugin-packages/x1"},
	{"POST", "/v1/plugin-packages/x1:install"},
	{"GET", "/v1/plugin-releases"},
	{"POST", "/v1/plugin-releases:install"},
	{"GET", "/v1/plugins"},
	{"POST", "/v1/plugins/x1:remove"},
	{"PUT", "/v1/plugins/x1/enablement"},
	{"POST", "/v1/plugins/x1:disable"},
	{"POST", "/v1/plugins/x1:stop"},
	{"POST", "/v1/plugins/x1:restart"},
	{"GET", "/v1/diagnostics/storage"},
	{"GET", "/v1/diagnostics/resources"},
	// worker-commands.ts.
	{"GET", "/v1/workers/x1/commands"},
	{"GET", "/v1/workers/x1/commands/x1"},
	{"POST", "/v1/workers"},
	{"POST", "/v1/workers/x1/commands"},
	{"GET", "/v1/workers/open-commands"},
	{"GET", "/v1/hosts"},
	{"POST", "/v1/hosts/x1/candidates:refresh"},
}

func TestBrowserRouteAllowlistEveryPageCallAllowed(t *testing.T) {
	file := readAllowlist(t)
	for _, call := range pageCalls {
		if !routeInFile(file, call[0], call[1]) {
			t.Errorf("page call %s %s is absent from the file", call[0], call[1])
		}
		if _, allowed := browserRouteAllowed(call[0], call[1], ""); !allowed {
			t.Errorf("page call %s %s is refused by the proxy", call[0], call[1])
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
		{http.MethodGet, "/v1/diagnostics/resources", true},
		{http.MethodPost, "/v1/diagnostics/resources", false},
		{http.MethodGet, "/v1/diagnostics/resources/extra", false},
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

func TestBrowserRouteAllowlistRejectsInvalidFiles(t *testing.T) {
	for _, tc := range []struct {
		name, document, reason string
	}{
		{"json", "{", "invalid JSON"},
		{"empty", `{"allowed":[]}`, "allowed is empty"},
		{"method", `{"allowed":[["HEAD","/v1/members"]]}`, "entry 1|invalid method"},
		{"prefix", `{"allowed":[["GET","/members"]]}`, "entry 1|pattern must start /v1/"},
		{"empty segment", `{"allowed":[["GET","/v1/members//inbox"]]}`, "entry 1|invalid literal segment"},
		{"named placeholder", `{"allowed":[["GET","/v1/members/{x}"]]}`, "entry 1|invalid literal segment"},
		{"empty verb", `{"allowed":[["POST","/v1/members/{}:"]]}`, "entry 1|invalid action segment"},
		{"colon in verb", `{"allowed":[["POST","/v1/members/{}:x:y"]]}`, "entry 1|invalid action segment"},
		{"dot verb", `{"allowed":[["POST","/v1/members/{}:."]]}`, "entry 1|invalid action segment"},
		{"dot dot verb", `{"allowed":[["POST","/v1/members/{}:.."]]}`, "entry 1|invalid action segment"},
		{"dot", `{"allowed":[["GET","/v1/."]]}`, "entry 1|invalid literal segment"},
		{"dot dot", `{"allowed":[["GET","/v1/.."]]}`, "entry 1|invalid literal segment"},
		{"literal brace", `{"allowed":[["GET","/v1/a}"]]}`, "entry 1|invalid literal segment"},
		{"missing pattern", `{"allowed":[["GET"]]}`, "entry 1|expected [method, pattern]"},
		{"extra field", `{"allowed":[["GET","/v1/members","extra"]]}`, "entry 1|expected [method, pattern]"},
		{"duplicate", `{"allowed":[["GET","/v1/members"],["GET","/v1/members"]]}`, "entry 2|duplicate method and pattern"},
		{"unknown icon", `{"allowed":[["GET","/v1/members"]],"icons":["/app.png"]}`, "invalid icon path"},
		{"duplicate icon", `{"allowed":[["GET","/v1/members"]],"icons":["/favicon.png","/favicon.png"]}`, "duplicate icon path"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				failure := recover()
				if failure == nil {
					t.Fatal("invalid file did not panic")
				}
				message := fmt.Sprint(failure)
				if !strings.HasPrefix(message, "browser-route-allowlist.json: ") {
					t.Errorf("panic %q does not identify the file", message)
				}
				for _, reason := range strings.Split(tc.reason, "|") {
					if !strings.Contains(message, reason) {
						t.Errorf("panic %q does not identify %q", message, reason)
					}
				}
			}()
			parseBrowserRouteAllowlist([]byte(tc.document))
		})
	}
}
