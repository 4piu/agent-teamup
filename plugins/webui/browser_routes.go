package webui

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

//go:embed browser-route-allowlist.json
var browserRouteAllowlistJSON []byte

var browserRoutes, browserCatalogs, browserIcons = parseBrowserRouteAllowlist(browserRouteAllowlistJSON)

type browserRoute struct {
	method   string
	segments []string
}

// Parse once at package initialization. A malformed rule must fail the build's
// unit tests rather than silently granting or denying browser access.
func parseBrowserRouteAllowlist(data []byte) ([]browserRoute, map[string]bool, map[string]bool) {
	refuse := func(reason string, args ...any) {
		panic("browser-route-allowlist.json: " + fmt.Sprintf(reason, args...))
	}
	var file struct {
		Comment  string     `json:"comment"`
		Allowed  [][]string `json:"allowed"`
		Catalogs []string   `json:"catalogs"`
		Icons    []string   `json:"icons"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		refuse("invalid JSON: %v", err)
	}
	if len(file.Allowed) == 0 {
		refuse("allowed is empty")
	}
	routes := make([]browserRoute, 0, len(file.Allowed))
	seen := make(map[[2]string]bool, len(file.Allowed))
	for i, entry := range file.Allowed {
		if len(entry) != 2 {
			refuse("entry %d %q: expected [method, pattern]", i+1, entry)
		}
		method, pattern := entry[0], entry[1]
		switch method {
		case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		default:
			refuse("entry %d %q: invalid method", i+1, entry)
		}
		if !strings.HasPrefix(pattern, "/v1/") {
			refuse("entry %d %q: pattern must start /v1/", i+1, entry)
		}
		segments := strings.Split(strings.TrimPrefix(pattern, "/v1/"), "/")
		for _, segment := range segments {
			if segment == "{}" {
				continue
			}
			if strings.HasPrefix(segment, "{}:") {
				verb := strings.TrimPrefix(segment, "{}:")
				if verb != "" && verb != "." && verb != ".." && !strings.ContainsAny(verb, "{}:") {
					continue
				}
				refuse("entry %d %q: invalid action segment %q", i+1, entry, segment)
			}
			if segment == "" || segment == "." || segment == ".." || strings.ContainsAny(segment, "{}") {
				refuse("entry %d %q: invalid literal segment %q", i+1, entry, segment)
			}
		}
		key := [2]string{method, pattern}
		if seen[key] {
			refuse("entry %d %q: duplicate method and pattern", i+1, entry)
		}
		seen[key] = true
		routes = append(routes, browserRoute{method: method, segments: segments})
	}
	catalogs := make(map[string]bool, len(file.Catalogs))
	for _, route := range file.Catalogs {
		name, found := strings.CutPrefix(route, "/locales/")
		if !found || len(name) != len("zh.json") || !strings.HasSuffix(name, ".json") ||
			name[0] < 'a' || name[0] > 'z' || name[1] < 'a' || name[1] > 'z' {
			refuse("invalid catalog path %q", route)
		}
		if catalogs[route] {
			refuse("duplicate catalog path %q", route)
		}
		catalogs[route] = true
	}
	icons := make(map[string]bool, len(file.Icons))
	for _, route := range file.Icons {
		if route != "/favicon.png" && route != "/apple-touch-icon.png" {
			refuse("invalid icon path %q", route)
		}
		if icons[route] {
			refuse("duplicate icon path %q", route)
		}
		icons[route] = true
	}
	return routes, catalogs, icons
}
