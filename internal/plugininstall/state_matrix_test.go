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
			writeTestFile(t, stage+".replacing", "")
			if err := os.Rename(final, aside); err != nil {
				t.Fatal(err)
			}
		}, ""},
		{"interrupted: replacement published, old copy still aside", func(t *testing.T, final, stage, aside string) {
			writeTestFile(t, stage+".replacing", "")
			copyTreeForTest(t, final, aside)
		}, ""},
		{"interrupted: complete stage left behind", func(t *testing.T, final, stage, aside string) {
			copyTreeForTest(t, final, stage)
		}, ""},
		{"interrupted: stage left behind and edited", func(t *testing.T, final, stage, aside string) {
			copyTreeForTest(t, final, stage)
			writeTestFile(t, filepath.Join(stage, "LICENSE"), "edited")
		}, "content changed"},
		{"interrupted: marker written, nothing moved", func(t *testing.T, final, stage, aside string) {
			writeTestFile(t, stage+".replacing", "")
		}, ""},
		{"someone else's folder at the set-aside name", func(t *testing.T, final, stage, aside string) {
			writeTestFile(t, filepath.Join(aside, "my-notes"), "keep me")
		}, "unrecorded publication stage"},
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
			aside := stage + ".replaced"
			c.prepare(t, final, stage, aside)
			_, err = InstallLocal(context.Background(), root, bundle)
			if c.refused != "" {
				if err == nil || !strings.Contains(err.Error(), c.refused) {
					t.Fatalf("error = %v, want it to contain %q", err, c.refused)
				}
				if _, statErr := os.Stat(filepath.Join(aside, "my-notes")); strings.Contains(c.name, "someone else's") && statErr != nil {
					t.Fatalf("an unrelated file was removed: %v", statErr)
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

func TestDeleteInventoryAcceptsAnInterruptedRepair(t *testing.T) {
	root := testProject(t)
	installed, err := InstallLocal(context.Background(), root, testBundle(t, "1.0.0"))
	if err != nil {
		t.Fatal(err)
	}
	final := filepath.Dir(installed.ManifestPath)
	stage := filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(final))), ".install-"+installed.Digest)
	writeTestFile(t, stage+".replacing", "")
	if err := os.Rename(final, stage+".replaced"); err != nil {
		t.Fatal(err)
	}
	inventory, err := InspectOwnedBundles(root)
	if err != nil {
		t.Fatalf("a genuine interrupted repair refused: %v", err)
	}
	if _, ok := inventory.Files[filepath.Join(stage+".replaced", "LICENSE")]; !ok {
		t.Fatalf("set-aside files not in the inventory: %v", inventory.Files)
	}
}

func TestReinstallLeavesPermissionsOfLinkedFilesAlone(t *testing.T) {
	root := testProject(t)
	bundle := testBundle(t, "1.0.0")
	selected, err := InstallLocal(context.Background(), root, bundle)
	if err != nil {
		t.Fatal(err)
	}
	managed := filepath.Join(filepath.Dir(selected.ManifestPath), toolchain.ProgramName("fixture-service"))
	outside := filepath.Join(t.TempDir(), "kept")
	if err := os.Link(managed, outside); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	if err := os.Chmod(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outside, []byte("changed"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallLocal(context.Background(), root, bundle); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(outside)
	if err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("a file linked from outside changed mode: %v, %v", info, err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(selected.ManifestPath), "manifest.json")); err != nil {
		t.Fatalf("selected bundle missing after reinstall: %v", err)
	}
}

// The installer's own right to run a source file decides the copy's execute
// bit, in both directions, whatever the file's mode bits say.
func TestSourceLinkCopyCarriesInstallerExecuteAccess(t *testing.T) {
	for _, c := range []struct {
		name       string
		mode       os.FileMode
		executable bool
		want       os.FileMode
	}{
		{"mode says no, installer can run it", 0o650, true, 0o700},
		{"mode says yes, installer cannot run it", 0o740, false, 0o600},
	} {
		t.Run(c.name, func(t *testing.T) {
			saved := executableByInstaller
			executableByInstaller = func(string, os.FileInfo) bool { return c.executable }
			defer func() { executableByInstaller = saved }()
			source := t.TempDir()
			program := filepath.Join(source, "program")
			writeTestFile(t, program, "x")
			if err := os.Chmod(program, c.mode); err != nil {
				t.Fatal(err)
			}
			copyDir := t.TempDir()
			if err := copyFollowingLinks(source, copyDir); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(filepath.Join(copyDir, "program"))
			if err != nil || info.Mode().Perm() != c.want {
				t.Fatalf("copy mode = %v, %v; want %v", info, err, c.want)
			}
		})
	}
}
