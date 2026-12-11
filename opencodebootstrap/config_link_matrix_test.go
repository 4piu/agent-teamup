//go:build !windows

package opencodebootstrap

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// Every state a coding app's config path can be in when it is written.
func TestFollowConfigLinkEveryDestinationState(t *testing.T) {
	cases := []struct {
		name    string
		prepare func(t *testing.T, dir string) (path, want string)
		refused bool
	}{
		{"missing", func(t *testing.T, dir string) (string, string) {
			p := filepath.Join(dir, "config")
			return p, p
		}, false},
		{"regular file", func(t *testing.T, dir string) (string, string) {
			p := filepath.Join(dir, "config")
			writeFile(t, p)
			return p, p
		}, false},
		{"link to regular file", func(t *testing.T, dir string) (string, string) {
			target := filepath.Join(dir, "target")
			writeFile(t, target)
			p := filepath.Join(dir, "config")
			symlink(t, target, p)
			resolved, _ := filepath.EvalSymlinks(target)
			return p, resolved
		}, false},
		{"link to missing target", func(t *testing.T, dir string) (string, string) {
			p := filepath.Join(dir, "config")
			symlink(t, filepath.Join(dir, "gone"), p)
			return p, ""
		}, true},
		{"link to folder", func(t *testing.T, dir string) (string, string) {
			p := filepath.Join(dir, "config")
			symlink(t, dir, p)
			return p, ""
		}, true},
		{"link to pipe", func(t *testing.T, dir string) (string, string) {
			target := filepath.Join(dir, "pipe")
			if err := syscall.Mkfifo(target, 0o600); err != nil {
				t.Skipf("pipes unavailable: %v", err)
			}
			p := filepath.Join(dir, "config")
			symlink(t, target, p)
			return p, ""
		}, true},
		{"link loop", func(t *testing.T, dir string) (string, string) {
			a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
			symlink(t, b, a)
			symlink(t, a, b)
			return a, ""
		}, true},
		{"pipe", func(t *testing.T, dir string) (string, string) {
			p := filepath.Join(dir, "config")
			if err := syscall.Mkfifo(p, 0o600); err != nil {
				t.Skipf("pipes unavailable: %v", err)
			}
			return p, ""
		}, true},
		{"folder", func(t *testing.T, dir string) (string, string) {
			p := filepath.Join(dir, "config")
			if err := os.Mkdir(p, 0o700); err != nil {
				t.Fatal(err)
			}
			return p, ""
		}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path, want := c.prepare(t, t.TempDir())
			got, err := followConfigLink(path)
			if c.refused {
				if err == nil {
					t.Fatalf("accepted, resolved to %q", got)
				}
				return
			}
			if err != nil || got != want {
				t.Fatalf("got %q, %v; want %q", got, err, want)
			}
		})
	}
}

func writeFile(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
}
