package packageacquire

import (
	"context"
	"errors"
	"fmt"
	"net/http"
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

// ReleaseHTTPError preserves source status for callers mapping release failures.
type ReleaseHTTPError struct{ Status int }

func (e *ReleaseHTTPError) Error() string {
	return fmt.Sprintf("release metadata returned HTTP %d", e.Status)
}

// ReadPluginCatalog lists the first-party plugin packages belonging
// to one core release on this computer.
func ReadPluginCatalog(ctx context.Context, client *http.Client, apiBase, version string) PluginCatalog {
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
