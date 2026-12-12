package packageacquire

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"time"
)

// PluginCatalog is the bounded first-party release inventory.
type PluginCatalog struct {
	State   string           `json:"releases_state"`
	Plugins []PluginReleases `json:"plugins"`
}
type PluginReleases struct {
	PluginID      string   `json:"plugin_id"`
	NewestVersion string   `json:"newest_version"`
	Versions      []string `json:"versions"`
}

// ReadPluginCatalog lists the first-party plugin releases of channel for this
// computer.
func ReadPluginCatalog(ctx context.Context, client *http.Client, apiBase, channel string) PluginCatalog {
	return readPluginCatalog(ctx, client, apiBase, channel, Platform())
}

func readPluginCatalog(ctx context.Context, client *http.Client, apiBase, channel, platform string) PluginCatalog {
	result := PluginCatalog{State: "none", Plugins: []PluginReleases{}}
	if apiBase == "" {
		apiBase = GitHubReleaseAPI
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	versions := map[string]map[string]bool{}
	for page := 1; page <= 5; page++ {
		var releases []releaseDocument
		err := fetchJSON(ctx, client, fmt.Sprintf("%s?per_page=100&page=%d", apiBase, page), &releases)
		if err != nil {
			var status *ReleaseHTTPError
			if errors.As(err, &status) && status.Status == 404 {
				return result
			}
			result.State = "unreachable"
			return result
		}
		for _, r := range releases {
			for _, name := range []string{"webui", "session-manager"} {
				found, ok := channelRelease(r, channel, name, platform)
				if !ok {
					continue
				}
				if versions[name] == nil {
					versions[name] = map[string]bool{}
				}
				versions[name][found.Version] = true
			}
		}
		if len(releases) < 100 {
			break
		}
	}
	for _, name := range []string{"webui", "session-manager"} {
		values := make([]string, 0, len(versions[name]))
		for v := range versions[name] {
			values = append(values, v)
		}
		if len(values) == 0 {
			continue
		}
		sort.Slice(values, func(i, j int) bool { return CompareVersions(values[i], values[j]) > 0 })
		if len(values) > 20 {
			values = values[:20]
		}
		result.Plugins = append(result.Plugins, PluginReleases{PluginID: "teamup." + name, NewestVersion: values[0], Versions: values})
	}
	if len(result.Plugins) > 0 {
		result.State = "available"
	}
	return result
}

// ReleaseHTTPError preserves source status for callers mapping release failures.
type ReleaseHTTPError struct{ Status int }

func (e *ReleaseHTTPError) Error() string {
	return fmt.Sprintf("release metadata returned HTTP %d", e.Status)
}

// ReadPluginCatalogAtVersion lists the first-party plugin packages belonging
// to one core release on this computer.
func ReadPluginCatalogAtVersion(ctx context.Context, client *http.Client, apiBase, version string) PluginCatalog {
	result := PluginCatalog{State: "none", Plugins: []PluginReleases{}}
	if apiBase == "" {
		apiBase = GitHubReleaseAPI
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	document, err := readExactRelease(ctx, client, apiBase, version)
	if errors.Is(err, ErrReleaseNotFound) {
		return result
	}
	if err != nil {
		result.State = "unreachable"
		return result
	}
	for _, name := range []string{"webui", "session-manager"} {
		if _, ok := releaseAssets(document, name, version, Platform()); ok {
			result.Plugins = append(result.Plugins, PluginReleases{
				PluginID: "teamup." + name, NewestVersion: version, Versions: []string{version},
			})
		}
	}
	if len(result.Plugins) != 0 {
		result.State = "available"
	}
	return result
}
