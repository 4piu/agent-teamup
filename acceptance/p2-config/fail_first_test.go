//go:build acceptance

package p2config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestC1StartsWithOnlySettingsFile is the smallest fail-first recipe. It uses
// teamup-core directly, removes the predecessor config.json, supplies only the
// P2 settings.json, starts a real disposable room, and reads the new command.
// Thus an unchanged baseline reaches the P2 assertion instead of failing on a
// missing P1 entry installation.
func TestC1StartsWithOnlySettingsFile(t *testing.T) {
	f := newFixture(t)
	// Deliberate historical deviation, kept: this recipe also runs on an
	// unchanged pre-P2 baseline, where init left .teamup/config.json; removing
	// it there lets the baseline reach the P2 assertion. On a P2 build the file
	// does not exist and nothing is written or read.
	if err := os.Remove(filepath.Join(f.project, ".teamup", "config.json")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.RemoveAll(f.configDir()); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(f.configDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	settings := filepath.Join(f.configDir(), "settings.json")
	if err := os.WriteFile(settings, []byte("{\n  \"format_version\": 2\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	f.must("server", "up", "-d")
	shown := f.must("config", "show")
	for _, required := range []string{"format_version", "idle_timeout_ms", "max_message_bytes", "display_name"} {
		if !strings.Contains(shown, required) {
			t.Fatalf("config show omitted %q with only settings.json present:\n%s", required, shown)
		}
	}
	entries, err := os.ReadDir(f.configDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "settings.json" {
		t.Fatalf("start materialized or changed missing optional files: %v", names(entries))
	}
}

func names(entries []os.DirEntry) []string {
	result := make([]string, 0, len(entries))
	for _, entry := range entries {
		result = append(result, entry.Name())
	}
	return result
}
