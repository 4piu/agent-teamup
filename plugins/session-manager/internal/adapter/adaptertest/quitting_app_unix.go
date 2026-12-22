//go:build unix

package adaptertest

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// QuittingApp writes a fake app program that writes "line one", a blank line
// and "refused as root" to its standard error and exits with status 1 before
// any handshake. It returns the program's path.
func QuittingApp(t testing.TB) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "quitting-app")
	script := "#!/bin/sh\nprintf 'line one\\n\\nrefused as root\\n' >&2\nexit 1\n"
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

// QuittingAppWithDescendant is QuittingApp whose program also leaves a
// descendant behind that inherits its output pipes and keeps them open for
// several seconds, as a helper process of a real app can. The descendant is
// stopped when the test ends.
func QuittingAppWithDescendant(t testing.TB) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "quitting-app-with-descendant")
	script := "#!/bin/sh\nprintf 'line one\\n\\nrefused as root\\n' >&2\nsleep 8 &\necho $! > \"$0.pid\"\nexit 1\n"
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		data, err := os.ReadFile(path + ".pid")
		if err != nil {
			return
		}
		if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && pid > 1 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	return path
}
