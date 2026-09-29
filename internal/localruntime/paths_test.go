//go:build linux

package localruntime

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/identity"
)

func TestResolvePathsUsesProjectLocalState(t *testing.T) {
	id := testProjectID(t, 0x41)
	root := testProjectRoot(t, id)
	legacy := filepath.Join(t.TempDir(), "legacy")
	t.Setenv("XDG_CONFIG_HOME", legacy)
	t.Setenv("XDG_DATA_HOME", legacy)
	t.Setenv("XDG_STATE_HOME", legacy)
	t.Setenv("XDG_RUNTIME_DIR", legacy)
	paths, err := ResolvePaths(root, id)
	if err != nil {
		t.Fatal(err)
	}
	teamup := filepath.Join(root, ".teamup")
	for got, want := range map[string]string{
		paths.ConfigDir:       teamup,
		paths.DataDir:         filepath.Join(teamup, "data"),
		paths.StateDir:        filepath.Join(teamup, "logs"),
		paths.RuntimeDir:      filepath.Join(teamup, "run"),
		paths.AcquisitionLock: filepath.Join(teamup, "run", "acquisition.lock"),
		paths.LifecycleLock:   filepath.Join(teamup, "run", "lifecycle.lock"),
		paths.DescriptorPath:  filepath.Join(teamup, "run", "runtime.json"),
	} {
		if got != want {
			t.Fatalf("path = %q, want %q", got, want)
		}
	}
	for _, name := range []string{"data", "logs", "run", "exchange"} {
		assertMode(t, filepath.Join(teamup, name), 0o700)
	}
	if err := ValidateAbstractEndpoint(id, os.Geteuid(), paths.SocketPath); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(legacy); !os.IsNotExist(err) {
		t.Fatalf("XDG state created: %v", err)
	}
}

func TestProjectConfigPathIsReadOnlyAndBoundToProject(t *testing.T) {
	id := testProjectID(t, 0x42)
	root := testProjectRoot(t, id)
	path, err := ProjectConfigPath(root, id)
	if err != nil {
		t.Fatal(err)
	}
	if path != filepath.Join(root, ".teamup", "config.json") {
		t.Fatalf("config path = %q", path)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("config path created state: %v", err)
	}
	if _, err := ProjectConfigPath(root, testProjectID(t, 0x43)); err == nil {
		t.Fatal("mismatched project ID accepted")
	}
}

func TestResolvePathsRejectsUnsafeProjectState(t *testing.T) {
	id := testProjectID(t, 0x44)
	root := testProjectRoot(t, id)
	if _, err := ResolvePaths(root, "prj_invalid"); err == nil {
		t.Fatal("invalid project ID accepted")
	}
	run := filepath.Join(root, ".teamup", "run")
	if err := os.Mkdir(run, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(run, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolvePaths(root, id); err == nil {
		t.Fatal("public run directory accepted")
	}
	if err := os.Remove(run); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), run); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolvePaths(root, id); err == nil {
		t.Fatal("symlink run directory accepted")
	}
}

func TestValidateSocketPathAcceptsOnlyAbstractEndpoint(t *testing.T) {
	id := testProjectID(t, 0x45)
	address, err := AbstractEndpoint(id, os.Geteuid())
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateSocketPath(address); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{"/tmp/server.sock", "relative.sock", "@teamup-v1-u+1-" + id, address + "x", strings.Repeat("x", 109)} {
		if err := ValidateSocketPath(invalid); err == nil {
			t.Fatalf("accepted %q", invalid)
		}
	}
}

func testProjectRoot(t *testing.T, id string) string {
	t.Helper()
	root := t.TempDir()
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(root, ".teamup")
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	contents := []byte(`{"format_version":1,"project_id":"` + id + `"}`)
	if err := os.WriteFile(filepath.Join(state, "project.json"), contents, 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}

func testProjectID(t *testing.T, value byte) string {
	t.Helper()
	id, err := identity.GenerateFrom("prj", bytes.NewReader(bytes.Repeat([]byte{value}, 16)))
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func assertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Fatalf("%s mode = %04o, want %04o", path, got, want)
	}
}
