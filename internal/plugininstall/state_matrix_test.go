//go:build !windows

package plugininstall

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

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
		{"interrupted: old copy removed, replacement staged", func(t *testing.T, final, stage, aside string) {
			copyTreeForTest(t, final, stage)
			if err := os.RemoveAll(final); err != nil {
				t.Fatal(err)
			}
		}, ""},
		{"interrupted: old copy partly removed", func(t *testing.T, final, stage, aside string) {
			if err := os.Remove(filepath.Join(final, "LICENSE")); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(final, "THIRD_PARTY_NOTICES.txt")); err != nil {
				t.Fatal(err)
			}
		}, ""},
		{"interrupted: complete stage left behind", func(t *testing.T, final, stage, aside string) {
			copyTreeForTest(t, final, stage)
		}, ""},
		{"interrupted: stage left behind and edited", func(t *testing.T, final, stage, aside string) {
			copyTreeForTest(t, final, stage)
			writeTestFile(t, filepath.Join(stage, "LICENSE"), "edited")
		}, "content changed"},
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

// The installer's own right to run the entrypoint decides the copy's execute
// bit, in both directions, whatever its mode bits say; every other member
// keeps the bits it has.
func TestSourceLinkCopyCarriesInstallerExecuteAccess(t *testing.T) {
	for _, c := range []struct {
		name       string
		mode       os.FileMode
		executable bool
	}{
		{"mode says no, installer can run it", 0o650, true},
		{"mode says yes, installer cannot run it", 0o740, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			saved := executableByInstaller
			executableByInstaller = func(string, os.FileInfo) bool { return c.executable }
			defer func() { executableByInstaller = saved }()
			source := t.TempDir()
			program := filepath.Join(source, "program")
			other := filepath.Join(source, "other")
			for _, path := range []string{program, other} {
				writeTestFile(t, path, "x")
				if err := os.Chmod(path, c.mode); err != nil {
					t.Fatal(err)
				}
			}
			copyDir := t.TempDir()
			if err := copyFollowingLinks(source, copyDir, program); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(filepath.Join(copyDir, "program"))
			wantProgram := (c.mode | 0o600) &^ 0o111
			if c.executable {
				wantProgram |= 0o700
			}
			if err != nil || info.Mode().Perm() != wantProgram {
				t.Fatalf("entrypoint mode = %v, %v; want %v", info, err, wantProgram)
			}
			info, err = os.Stat(filepath.Join(copyDir, "other"))
			if err != nil || info.Mode().Perm() != c.mode|0o600 {
				t.Fatalf("other member mode = %v, %v; want %v", info, err, c.mode|0o600)
			}
		})
	}
}

// Following a link in the source changes neither the bundle's identity nor how
// its settings file is judged.
func TestSourceLinkKeepsDigestAndSettingsCheck(t *testing.T) {
	install := func(t *testing.T, withLink bool, manifestMode, settingsMode os.FileMode) (Result, error) {
		root := testProject(t)
		bundle := testBundle(t, "1.0.0")
		defaults := filepath.Join(bundle, defaultsDirectory)
		writeTestFile(t, filepath.Join(defaults, defaultsFile), "{}")
		if err := os.Chmod(filepath.Join(defaults, defaultsFile), settingsMode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(bundle, "manifest.json"), manifestMode); err != nil {
			t.Fatal(err)
		}
		if withLink {
			moveOutAndLink(t, filepath.Join(bundle, "LICENSE"))
		}
		return InstallLocal(context.Background(), root, bundle)
	}
	t.Run("same digest with and without a link", func(t *testing.T) {
		plain, err := install(t, false, 0o650, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		linked, err := install(t, true, 0o650, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if plain.Digest != linked.Digest {
			t.Fatalf("a link changed the digest: %s vs %s", plain.Digest, linked.Digest)
		}
	})
	t.Run("an executable settings file is refused with and without a link", func(t *testing.T) {
		for _, withLink := range []bool{false, true} {
			if _, err := install(t, withLink, 0o600, 0o650); err == nil || !strings.Contains(err.Error(), "nonexecutable") {
				t.Fatalf("link=%v: error = %v", withLink, err)
			}
		}
	})
}

// One cell per kind of member: following a link in the source leaves each
// member's permission bits as they are, apart from owner read and write, and
// changes only the entrypoint's execute bit.
func TestSourceLinkCopyKeepsEveryMemberKindsBits(t *testing.T) {
	source := t.TempDir()
	members := map[string]string{
		"program":                       "entrypoint",
		"manifest.json":                 "manifest",
		"config-defaults/settings.json": "default config",
		"data/ordinary":                 "ordinary file",
		"THIRD_PARTY_NOTICES.txt":       "notices",
	}
	for rel := range members {
		writeTestFile(t, filepath.Join(source, rel), "x")
		if err := os.Chmod(filepath.Join(source, rel), 0o650); err != nil {
			t.Fatal(err)
		}
	}
	saved := executableByInstaller
	executableByInstaller = func(string, os.FileInfo) bool { return false }
	defer func() { executableByInstaller = saved }()
	copyDir := t.TempDir()
	if err := copyFollowingLinks(source, copyDir, filepath.Join(source, "program")); err != nil {
		t.Fatal(err)
	}
	for rel, kind := range members {
		info, err := os.Stat(filepath.Join(copyDir, rel))
		if err != nil {
			t.Fatal(err)
		}
		want := os.FileMode(0o650 | 0o600)
		if kind == "entrypoint" {
			want = 0o600 | 0o040 // installer cannot run it: no execute bits
		}
		if info.Mode().Perm() != want {
			t.Errorf("%s (%s): mode %v, want %v", rel, kind, info.Mode().Perm(), want)
		}
	}
}

// An unrelated link must not make an unreadable or oversized manifest hang or
// be read before it is judged: the install refuses it as it does without the
// link.
func TestLinkedSourceRefusesInvalidManifestsPromptly(t *testing.T) {
	for _, c := range []struct {
		name    string
		prepare func(t *testing.T, manifest string)
	}{
		{"pipe", func(t *testing.T, manifest string) {
			if err := syscall.Mkfifo(manifest, 0o600); err != nil {
				t.Skipf("pipes unavailable: %v", err)
			}
		}},
		{"oversized", func(t *testing.T, manifest string) {
			writeTestFile(t, manifest, strings.Repeat(" ", 300*1024))
		}},
	} {
		for _, withLink := range []bool{false, true} {
			name := c.name + " without a link"
			if withLink {
				name = c.name + " with an unrelated link"
			}
			t.Run(name, func(t *testing.T) {
				root := testProject(t)
				bundle := testBundle(t, "1.0.0")
				manifest := filepath.Join(bundle, "manifest.json")
				if err := os.Remove(manifest); err != nil {
					t.Fatal(err)
				}
				c.prepare(t, manifest)
				if withLink {
					moveOutAndLink(t, filepath.Join(bundle, "LICENSE"))
				}
				done := make(chan error, 1)
				go func() {
					_, err := InstallLocal(context.Background(), root, bundle)
					done <- err
				}()
				select {
				case err := <-done:
					if err == nil {
						t.Fatal("install accepted an invalid manifest")
					}
				case <-time.After(5 * time.Second):
					t.Fatal("install did not return")
				}
			})
		}
	}
}

// With an unrelated link present, no member kind is read, opened or copied
// before its type and size are judged: each is refused promptly.
func TestLinkedSourceJudgesEveryMemberKindBeforeReadingIt(t *testing.T) {
	cases := []struct {
		name    string
		prepare func(t *testing.T, bundle string)
	}{
		{"pipe member", func(t *testing.T, bundle string) {
			if err := syscall.Mkfifo(filepath.Join(bundle, "pipe"), 0o600); err != nil {
				t.Skipf("pipes unavailable: %v", err)
			}
		}},
		{"link to a pipe", func(t *testing.T, bundle string) {
			pipe := filepath.Join(t.TempDir(), "pipe")
			if err := syscall.Mkfifo(pipe, 0o600); err != nil {
				t.Skipf("pipes unavailable: %v", err)
			}
			symlinkTest(t, pipe, filepath.Join(bundle, "extra"))
		}},
		{"link to a device", func(t *testing.T, bundle string) {
			symlinkTest(t, "/dev/null", filepath.Join(bundle, "extra"))
		}},
		{"file over the size limit", func(t *testing.T, bundle string) {
			file, err := os.Create(filepath.Join(bundle, "big"))
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			if err := file.Truncate(maxBundleBytes + 1); err != nil {
				t.Skipf("sparse files unavailable: %v", err)
			}
		}},
		{"too many files", func(t *testing.T, bundle string) {
			for i := 0; i <= maxBundleFiles; i++ {
				writeTestFile(t, filepath.Join(bundle, "many", strings.Repeat("a", 1)+string(rune('a'+i%26))+string(rune('a'+i/26%26))), "x")
			}
		}},
		{"folders too deep", func(t *testing.T, bundle string) {
			deep := bundle
			for i := 0; i < 20; i++ {
				deep = filepath.Join(deep, "d")
			}
			writeTestFile(t, filepath.Join(deep, "x"), "x")
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			scratch := t.TempDir()
			t.Setenv("TMPDIR", scratch)
			root := testProject(t)
			bundle := testBundle(t, "1.0.0")
			moveOutAndLink(t, filepath.Join(bundle, "LICENSE"))
			c.prepare(t, bundle)
			done := make(chan error, 1)
			go func() {
				_, err := InstallLocal(context.Background(), root, bundle)
				done <- err
			}()
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("install accepted it")
				}
			case <-time.After(10 * time.Second):
				t.Fatal("install did not return")
			}
			for _, e := range readDirNames(scratch) {
				if strings.HasPrefix(e, "teamup-plugin-source-") {
					t.Fatalf("scratch copy left behind: %s", e)
				}
			}
		})
	}
}

func readDirNames(dir string) []string {
	entries, _ := os.ReadDir(dir)
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}
