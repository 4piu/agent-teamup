//go:build linux

package conformance

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSessionManagerEnableWithoutPrewrittenConfig(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping session-manager process conformance in short mode")
	}
	harness := newConformanceHarness(t)
	bundle := filepath.Join(harness.root, "config-free-session-manager-bundle")
	if err := os.Mkdir(bundle, 0o700); err != nil {
		t.Fatal(err)
	}
	buildBinary(t, filepath.Join("..", "plugins", "session-manager"),
		filepath.Join(bundle, "teamup-session-manager"), "./cmd/teamup-session-manager")
	manifest, err := os.ReadFile(filepath.Join("..", "plugins", "session-manager", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(bundle, "manifest.json")
	if err := os.WriteFile(manifestPath, manifest, 0o600); err != nil {
		t.Fatal(err)
	}
	// The manifest declares its schema files, so the bundle carries them.
	if err := os.Mkdir(filepath.Join(bundle, "schemas"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"plugin.schema.json", "templates.schema.json"} {
		data, err := os.ReadFile(filepath.Join("..", "plugins", "session-manager", "schemas", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(bundle, "schemas", name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(bundle, "config-defaults"), 0o700); err != nil {
		t.Fatal(err)
	}
	defaults, err := os.ReadFile(filepath.Join("..", "plugins", "session-manager", "config-defaults", "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundle, "config-defaults", "settings.json"), defaults, 0o600); err != nil {
		t.Fatal(err)
	}
	project := harness.project(t, "config-free-session-manager")
	t.Cleanup(func() {
		if t.Failed() {
			path := filepath.Join(project, ".teamup", "logs", "plugins", "teamup.session-manager.stderr.log")
			if data, err := os.ReadFile(path); err == nil {
				t.Logf("host launch diagnostics: %s", data)
			}
			t.Logf("host-link path bytes=%d", len(filepath.Join(project, ".teamup", "runtime", "host-link.sock")))
		}
	})
	active := filepath.Join(project, ".teamup", "data", "plugins", "teamup.session-manager")
	configPath := filepath.Join(project, ".teamup", "config", "plugin.session-manager.json")
	if _, err := os.Lstat(configPath); !os.IsNotExist(err) {
		t.Fatalf("plugin config was prewritten: %v", err)
	}
	harness.run(t, project, "start")
	harness.installBundle(t, project, manifestPath)
	// The install wrote the defaults file; this case enables without one.
	if err := os.Remove(configPath); err != nil {
		t.Fatalf("install did not write the settings file: %v", err)
	}
	enabled := harness.run(t, project, "plugin", "enable", "teamup.session-manager", "--json")
	serviceID := serviceIDFromEnablement(t, enabled)
	api := harness.api(t, project)
	// Host readiness probes four adapters sequentially, each bounded at 15 seconds.
	waitServiceAvailabilityWithin(t, api, api.operator(), serviceID, "ready", 60*time.Second)
	if info, err := os.Lstat(active); err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatalf("service did not create private data directory: info=%v err=%v", info, err)
	}
	if _, err := os.Lstat(configPath); !os.IsNotExist(err) {
		t.Fatalf("enabling with packaged defaults wrote a config file: %v", err)
	}
	harness.run(t, project, "plugin", "disable", "teamup.session-manager", "--yes", "--json")
}

func replaceEnvironment(source []string, replacements ...string) []string {
	replaced := make(map[string]string, len(replacements))
	for _, value := range replacements {
		name, _, _ := strings.Cut(value, "=")
		replaced[name] = value
	}
	result := make([]string, 0, len(source)+len(replacements))
	for _, value := range source {
		name, _, _ := strings.Cut(value, "=")
		if _, present := replaced[name]; !present {
			result = append(result, value)
		}
	}
	for _, value := range replacements {
		result = append(result, value)
	}
	return result
}
