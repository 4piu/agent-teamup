//go:build !windows

package plugininstall

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/4piu/agent-teamup/internal/toolchain"
)

// Every state the published copy of a plugin can be in when the same version
// is installed again.
func TestReinstallEveryPublishedCopyState(t *testing.T) {
	cases := []struct {
		name    string
		prepare func(t *testing.T, final, stage, aside string)
		refused string // text the refusal must contain; empty means it installs
	}{
		{"intact", func(t *testing.T, final, stage, aside string) {}, ""},
		{"file edited", func(t *testing.T, final, stage, aside string) {
			path := filepath.Join(final, "LICENSE")
			_ = os.Chmod(path, 0o600)
			writeTestFile(t, path, "edited")
		}, ""},
		{"file removed", func(t *testing.T, final, stage, aside string) {
			if err := os.Remove(filepath.Join(final, "LICENSE")); err != nil {
				t.Fatal(err)
			}
		}, ""},
		{"file added", func(t *testing.T, final, stage, aside string) {
			writeTestFile(t, filepath.Join(final, "extra"), "extra")
		}, ""},
		{"published folder is a file", func(t *testing.T, final, stage, aside string) {
			if err := os.RemoveAll(final); err != nil {
				t.Fatal(err)
			}
			writeTestFile(t, final, "not a folder")
		}, ""},
		{"published folder is a link to a good copy", func(t *testing.T, final, stage, aside string) {
			good := filepath.Join(t.TempDir(), "copy")
			copyTreeForTest(t, final, good)
			if err := os.RemoveAll(final); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(good, final); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
		}, ""},
		{"published folder is a link to nothing", func(t *testing.T, final, stage, aside string) {
			if err := os.RemoveAll(final); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(final, "..", "gone"), final); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
		}, ""},
		{"published folder missing", func(t *testing.T, final, stage, aside string) {
			if err := os.RemoveAll(final); err != nil {
				t.Fatal(err)
			}
		}, ""},
		{"interrupted: old copy set aside, nothing published", func(t *testing.T, final, stage, aside string) {
			if err := os.Rename(final, aside); err != nil {
				t.Fatal(err)
			}
		}, ""},
		{"interrupted: replacement published, old copy still aside", func(t *testing.T, final, stage, aside string) {
			copyTreeForTest(t, final, aside)
		}, ""},
		{"interrupted: complete stage left behind", func(t *testing.T, final, stage, aside string) {
			copyTreeForTest(t, final, stage)
		}, ""},
		{"interrupted: stage left behind and edited", func(t *testing.T, final, stage, aside string) {
			copyTreeForTest(t, final, stage)
			writeTestFile(t, filepath.Join(stage, "LICENSE"), "edited")
		}, "content changed"},
		{"set-aside folder Teamup never recorded", func(t *testing.T, final, stage, aside string) {
			unknown := filepath.Join(filepath.Dir(stage), ".install-"+strings.Repeat("f", 64)+".replaced")
			writeTestFile(t, filepath.Join(unknown, "x"), "x")
		}, "unrecorded publication stage"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := testProject(t)
			bundle := testBundle(t, "1.0.0")
			installed, err := InstallLocal(context.Background(), root, bundle)
			if err != nil {
				t.Fatal(err)
			}
			final := filepath.Dir(installed.ManifestPath)
			stage := filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(final))), ".install-"+installed.Digest)
			c.prepare(t, final, stage, stage+".replaced")
			_, err = InstallLocal(context.Background(), root, bundle)
			if c.refused != "" {
				if err == nil || !strings.Contains(err.Error(), c.refused) {
					t.Fatalf("error = %v, want it to contain %q", err, c.refused)
				}
				return
			}
			if err != nil {
				t.Fatalf("install refused: %v", err)
			}
			if _, err := plugininstallInspect(root); err != nil {
				t.Fatalf("state after install is not settled: %v", err)
			}
			if data, err := os.ReadFile(filepath.Join(final, "LICENSE")); err != nil || string(data) != "fixture license" {
				t.Fatalf("package file not in place: %q, %v", data, err)
			}
		})
	}
}

func plugininstallInspect(root string) (OwnedInventory, error) { return InspectOwnedBundles(root) }

// Every state a plugin folder, and a member of it, can be in at install time.
func TestSourceEveryFolderAndMemberState(t *testing.T) {
	members := []struct {
		name    string
		prepare func(t *testing.T, bundle string)
		refused string
	}{
		{"regular", func(t *testing.T, bundle string) {}, ""},
		{"link to a file", func(t *testing.T, bundle string) {
			moveOutAndLink(t, filepath.Join(bundle, "LICENSE"))
		}, ""},
		{"link to nothing", func(t *testing.T, bundle string) {
			symlinkTest(t, filepath.Join(bundle, "gone"), filepath.Join(bundle, "extra"))
		}, "leads nowhere"},
		{"link to a folder", func(t *testing.T, bundle string) {
			symlinkTest(t, t.TempDir(), filepath.Join(bundle, "extra"))
		}, "something other than a file"},
		{"link to a pipe", func(t *testing.T, bundle string) {
			pipe := filepath.Join(t.TempDir(), "pipe")
			if err := syscall.Mkfifo(pipe, 0o600); err != nil {
				t.Skipf("pipes unavailable: %v", err)
			}
			symlinkTest(t, pipe, filepath.Join(bundle, "extra"))
		}, "something other than a file"},
		{"link loop", func(t *testing.T, bundle string) {
			a, b := filepath.Join(bundle, "a"), filepath.Join(bundle, "b")
			symlinkTest(t, b, a)
			symlinkTest(t, a, b)
		}, "leads nowhere"},
		{"second hard link", func(t *testing.T, bundle string) {
			if err := os.Link(filepath.Join(bundle, "LICENSE"), filepath.Join(bundle, "LICENSE2")); err != nil {
				t.Skipf("hard links unavailable: %v", err)
			}
		}, ""},
		{"group-writable file", func(t *testing.T, bundle string) {
			if err := os.Chmod(filepath.Join(bundle, "LICENSE"), 0o666); err != nil {
				t.Fatal(err)
			}
		}, ""},
		{"pipe", func(t *testing.T, bundle string) {
			if err := syscall.Mkfifo(filepath.Join(bundle, "pipe"), 0o600); err != nil {
				t.Skipf("pipes unavailable: %v", err)
			}
		}, "isn't a regular file"},
	}
	for _, m := range members {
		t.Run("member "+m.name, func(t *testing.T) {
			root := testProject(t)
			bundle := testBundle(t, "1.0.0")
			m.prepare(t, bundle)
			_, err := InstallLocal(context.Background(), root, bundle)
			assertInstall(t, err, m.refused)
		})
	}
	folders := []struct {
		name    string
		prepare func(t *testing.T, bundle string) string
		refused string
	}{
		{"folder", func(t *testing.T, bundle string) string { return bundle }, ""},
		{"link to the folder", func(t *testing.T, bundle string) string {
			link := filepath.Join(t.TempDir(), "link")
			symlinkTest(t, bundle, link)
			return link
		}, ""},
		{"link to nothing", func(t *testing.T, bundle string) string {
			link := filepath.Join(t.TempDir(), "link")
			symlinkTest(t, filepath.Join(bundle, "gone"), link)
			return link
		}, "leads nowhere"},
		{"link loop", func(t *testing.T, bundle string) string {
			dir := t.TempDir()
			a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
			symlinkTest(t, b, a)
			symlinkTest(t, a, b)
			return a
		}, "leads nowhere"},
		{"link to a file", func(t *testing.T, bundle string) string {
			link := filepath.Join(t.TempDir(), "link")
			symlinkTest(t, filepath.Join(bundle, "LICENSE"), link)
			return link
		}, "not a real directory"},
	}
	for _, f := range folders {
		t.Run("folder "+f.name, func(t *testing.T) {
			root := testProject(t)
			bundle := testBundle(t, "1.0.0")
			source := f.prepare(t, bundle)
			_, err := InstallLocal(context.Background(), root, source)
			assertInstall(t, err, f.refused)
		})
	}
}

func TestSourceCopyIsRemovedWhateverHappens(t *testing.T) {
	scratch := t.TempDir()
	t.Setenv("TMPDIR", scratch)
	root := testProject(t)
	bundle := testBundle(t, "1.0.0")
	moveOutAndLink(t, filepath.Join(bundle, "LICENSE"))
	if err := os.Remove(filepath.Join(bundle, "THIRD_PARTY_NOTICES.txt")); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallLocal(context.Background(), root, bundle); err == nil {
		t.Fatal("incomplete bundle installed")
	}
	if entries, _ := os.ReadDir(scratch); len(entries) != 0 {
		t.Fatalf("scratch copy left behind: %v", entries)
	}
	_ = toolchain.ProgramName
}

func assertInstall(t *testing.T, err error, refused string) {
	t.Helper()
	if refused == "" {
		if err != nil {
			t.Fatalf("install refused: %v", err)
		}
		return
	}
	if err == nil || !strings.Contains(err.Error(), refused) {
		t.Fatalf("error = %v, want it to contain %q", err, refused)
	}
}

func moveOutAndLink(t *testing.T, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), filepath.Base(path))
	writeTestFile(t, outside, string(data))
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	symlinkTest(t, outside, path)
}

func symlinkTest(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
}

func writeTestFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}

func copyTreeForTest(t *testing.T, source, target string) {
	t.Helper()
	if err := copyTreeForTestErr(source, target); err != nil {
		t.Fatal(err)
	}
}
