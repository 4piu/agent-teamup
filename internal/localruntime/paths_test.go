//go:build linux

package localruntime

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/identity"
)

func TestResolvePathsUsesXDGBasesAndSecureRuntime(t *testing.T) {
	home := t.TempDir()
	config := filepath.Join(home, "config")
	data := filepath.Join(home, "data")
	state := filepath.Join(home, "state")
	runtimeBase := shortTempDir(t)
	mustMkdirMode(t, runtimeBase, 0o700)
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", config)
	t.Setenv("XDG_DATA_HOME", data)
	t.Setenv("XDG_STATE_HOME", state)
	t.Setenv("XDG_RUNTIME_DIR", runtimeBase)
	projectID := testProjectID(t, 0x41)

	paths, err := ResolvePaths(projectID)
	if err != nil {
		t.Fatal(err)
	}
	if paths.ConfigDir != filepath.Join(config, "teamup", "projects", projectID) ||
		paths.DataDir != filepath.Join(data, "teamup", "projects", projectID) ||
		paths.StateDir != filepath.Join(state, "teamup", "projects", projectID) {
		t.Fatalf("unexpected persistent paths: %#v", paths)
	}
	if paths.RuntimeDir != filepath.Join(runtimeBase, "teamup", projectID) {
		t.Fatalf("runtime dir = %q", paths.RuntimeDir)
	}
	if filepath.Base(paths.SocketPath) != "server.sock" {
		t.Fatalf("socket basename = %q, want server.sock", filepath.Base(paths.SocketPath))
	}
	assertMode(t, filepath.Join(runtimeBase, "teamup"), 0o700)
	assertMode(t, paths.RuntimeDir, 0o700)
}

func TestProjectConfigPathDoesNotCreateDirectories(t *testing.T) {
	root := t.TempDir()
	config := filepath.Join(root, "absent-config")
	t.Setenv("XDG_CONFIG_HOME", config)
	projectID := testProjectID(t, 0x40)

	path, err := ProjectConfigPath(projectID)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(config, "teamup", "projects", projectID, "config.json")
	if path != want {
		t.Fatalf("config path = %q, want %q", path, want)
	}
	if _, err := os.Lstat(config); !os.IsNotExist(err) {
		t.Fatalf("read-only path resolution created state: %v", err)
	}
}

func TestProjectConfigPathRejectsInvalidProject(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if _, err := ProjectConfigPath("prj_invalid"); err == nil {
		t.Fatal("invalid project ID accepted")
	}
}

func TestResolvePathsUsesStandardHomeFallbacks(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "relative-config")
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("XDG_STATE_HOME", "relative-state")
	t.Setenv("XDG_RUNTIME_DIR", "relative-runtime")
	projectID := testProjectID(t, 0x42)

	paths, err := ResolvePaths(projectID)
	if err != nil {
		t.Fatal(err)
	}
	if paths.ConfigDir != filepath.Join(home, ".config", "teamup", "projects", projectID) {
		t.Fatalf("config dir = %q", paths.ConfigDir)
	}
	if paths.DataDir != filepath.Join(home, ".local", "share", "teamup", "projects", projectID) {
		t.Fatalf("data dir = %q", paths.DataDir)
	}
	if paths.StateDir != filepath.Join(home, ".local", "state", "teamup", "projects", projectID) {
		t.Fatalf("state dir = %q", paths.StateDir)
	}
	wantRuntime := filepath.Join("/tmp", "teamup-runtime-"+strconv.Itoa(os.Geteuid()), "teamup", projectID)
	if paths.RuntimeDir != wantRuntime {
		t.Fatalf("runtime dir = %q, want %q", paths.RuntimeDir, wantRuntime)
	}
	t.Cleanup(func() { _ = os.Remove(paths.RuntimeDir) })
}

func TestResolvePathsRejectsInvalidProjectAndUnsafeRuntimeChildren(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if _, err := ResolvePaths("prj_invalid"); err == nil {
		t.Fatal("invalid project ID accepted")
	}

	projectID := testProjectID(t, 0x43)
	runtimeBase := filepath.Join(t.TempDir(), "runtime")
	mustMkdirMode(t, runtimeBase, 0o700)
	mustMkdirMode(t, filepath.Join(runtimeBase, "teamup"), 0o755)
	t.Setenv("XDG_RUNTIME_DIR", runtimeBase)
	if _, err := ResolvePaths(projectID); err == nil {
		t.Fatal("group/world-accessible Teamup runtime directory accepted")
	}
}

func TestResolvePathsRejectsSymlinkRuntimeChild(t *testing.T) {
	home := t.TempDir()
	runtimeBase := filepath.Join(home, "runtime")
	mustMkdirMode(t, runtimeBase, 0o700)
	realDirectory := filepath.Join(home, "real")
	mustMkdirMode(t, realDirectory, 0o700)
	if err := os.Symlink(realDirectory, filepath.Join(runtimeBase, "teamup")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_RUNTIME_DIR", runtimeBase)
	if _, err := ResolvePaths(testProjectID(t, 0x44)); err == nil {
		t.Fatal("symlink Teamup runtime directory accepted")
	}
}

func TestInvalidXDGRunDirectoryFallsBack(t *testing.T) {
	home := t.TempDir()
	unsafeRuntime := filepath.Join(home, "unsafe")
	mustMkdirMode(t, unsafeRuntime, 0o755)
	t.Setenv("HOME", home)
	t.Setenv("XDG_RUNTIME_DIR", unsafeRuntime)
	projectID := testProjectID(t, 0x45)
	paths, err := ResolvePaths(projectID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(paths.RuntimeDir, "/tmp/teamup-runtime-") {
		t.Fatalf("unsafe XDG runtime did not fall back: %q", paths.RuntimeDir)
	}
	t.Cleanup(func() { _ = os.Remove(paths.RuntimeDir) })
}

func TestResolveUserConfigDirUsesPrivateXDGDirectory(t *testing.T) {
	root := t.TempDir()
	config := filepath.Join(root, "config")
	mustMkdirMode(t, config, 0o700)
	t.Setenv("XDG_CONFIG_HOME", config)
	directory, err := ResolveUserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(config, "teamup")
	if directory != want {
		t.Fatalf("config directory = %q, want %q", directory, want)
	}
	assertMode(t, directory, 0o700)
}

func TestResolveUserConfigDirRejectsExistingInsecureDirectory(t *testing.T) {
	root := t.TempDir()
	config := filepath.Join(root, "config")
	mustMkdirMode(t, config, 0o700)
	mustMkdirMode(t, filepath.Join(config, "teamup"), 0o755)
	t.Setenv("XDG_CONFIG_HOME", config)
	if _, err := ResolveUserConfigDir(); err == nil {
		t.Fatal("insecure existing config directory was accepted")
	}
}

func TestResolveUserConfigDirCanonicalizesSafeBaseSymlink(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "real-config")
	mustMkdirMode(t, target, 0o700)
	link := filepath.Join(root, "config-link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", link)
	directory, err := ResolveUserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	if directory != filepath.Join(target, "teamup") {
		t.Fatalf("canonical directory = %q", directory)
	}
}

func TestResolveUserConfigDirRejectsWritableBaseOrAncestor(t *testing.T) {
	for _, unsafeBase := range []bool{true, false} {
		t.Run(map[bool]string{true: "base", false: "ancestor"}[unsafeBase], func(t *testing.T) {
			root := t.TempDir()
			parent := filepath.Join(root, "parent")
			mustMkdirMode(t, parent, 0o770)
			config := parent
			if !unsafeBase {
				config = filepath.Join(parent, "config")
				mustMkdirMode(t, config, 0o700)
			}
			t.Setenv("XDG_CONFIG_HOME", config)
			if _, err := ResolveUserConfigDir(); err == nil {
				t.Fatal("unsafe writable path was accepted")
			}
		})
	}
}

func TestResolveUserDataDirUsesPrivateXDGDirectory(t *testing.T) {
	root := t.TempDir()
	data := filepath.Join(root, "data")
	mustMkdirMode(t, data, 0o700)
	t.Setenv("XDG_DATA_HOME", data)
	directory, err := ResolveUserDataDir()
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(data, "teamup")
	if directory != want {
		t.Fatalf("data directory = %q, want %q", directory, want)
	}
	assertMode(t, directory, 0o700)
}

func TestValidateSocketPath(t *testing.T) {
	if err := ValidateSocketPath("relative.sock"); err == nil {
		t.Fatal("relative socket path accepted")
	}
	if err := ValidateSocketPath("/tmp/bad\x00socket"); err == nil {
		t.Fatal("NUL socket path accepted")
	}
	if err := ValidateSocketPath("/" + strings.Repeat("a", maxUnixSocketPathBytes-1)); err != nil {
		t.Fatalf("maximum socket path rejected: %v", err)
	}
	if err := ValidateSocketPath("/" + strings.Repeat("a", maxUnixSocketPathBytes)); err == nil {
		t.Fatal("oversized socket path accepted")
	}
}

func testProjectID(t *testing.T, value byte) string {
	t.Helper()
	id, err := identity.GenerateFrom("prj", bytes.NewReader(bytes.Repeat([]byte{value}, 16)))
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func shortTempDir(t *testing.T) string {
	t.Helper()
	directory, err := os.MkdirTemp("/tmp", "tu-")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(directory, 0o700); err != nil {
		os.RemoveAll(directory)
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	return directory
}

func mustMkdirMode(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(path, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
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
