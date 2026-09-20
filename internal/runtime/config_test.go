//go:build linux

package runtime

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestProjectConfigDefaultAndPersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config", "teamup", "projects", "prj_test", "config.json")
	config, err := readConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if !config.OnDemand || config.FormatVersion != configFormatVersion {
		t.Fatalf("default config = %#v", config)
	}
	config.OnDemand = false
	if err := writeConfig(path, config); err != nil {
		t.Fatal(err)
	}
	got, err := readConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != config {
		t.Fatalf("config = %#v, want %#v", got, config)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("config mode = %04o", info.Mode().Perm())
	}
}

func TestProjectConfigIsStrict(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	for _, contents := range []string{
		`{"format_version":1,"on_demand":true,"extra":1}`,
		`{"format_version":1,"on_demand":true,"on_demand":false}`,
		`{"format_version":1,"on_demand":true} {}`,
	} {
		if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := readConfig(path); err == nil {
			t.Fatalf("invalid config accepted: %s", contents)
		}
	}
}

func TestSelectedLifecycleDefaults(t *testing.T) {
	if DefaultIdleGrace != 30*time.Second {
		t.Fatalf("idle grace = %s", DefaultIdleGrace)
	}
}

func TestPrivateConfigTreeRejectsExistingUnsafeDirectory(t *testing.T) {
	root := t.TempDir()
	teamup := filepath.Join(root, "teamup")
	if err := os.Mkdir(teamup, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(teamup, 0o755); err != nil {
		t.Fatal(err)
	}
	projectDirectory := filepath.Join(teamup, "projects", "prj_test")
	if err := ensurePrivateTree(projectDirectory); err == nil {
		t.Fatal("unsafe existing Teamup directory was silently chmodded")
	}
	info, err := os.Stat(teamup)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Fatalf("unsafe existing directory was modified to %04o", info.Mode().Perm())
	}
}
