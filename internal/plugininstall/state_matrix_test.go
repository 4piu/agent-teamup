//go:build !windows

package plugininstall

import (
	"context"
	"fmt"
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
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), filepath.Base(path))
	writeTestFile(t, outside, string(data))
	if err := os.Chmod(outside, info.Mode().Perm()); err != nil {
		t.Fatal(err)
	}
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

// One cell per kind of member: whether an unrelated member is a link, or the
// member itself is, changes nothing about the bundle's identity. Every member
// has permission bits that matter to some check (0650: group execute).
func TestLinkingAnyMemberKindKeepsTheBundleIdentity(t *testing.T) {
	kinds := map[string]string{
		"entrypoint":     toolchain.ProgramName("fixture-service"),
		"manifest":       "manifest.json",
		"default config": filepath.Join(defaultsDirectory, defaultsFile),
		"ordinary file":  "data/ordinary",
		"notices":        "THIRD_PARTY_NOTICES.txt",
	}
	digest := func(t *testing.T, link string) string {
		root := testProject(t)
		bundle := testBundle(t, "1.0.0")
		writeTestFile(t, filepath.Join(bundle, defaultsDirectory, defaultsFile), "{}")
		writeTestFile(t, filepath.Join(bundle, "data", "ordinary"), "ordinary")
		for kind, rel := range kinds {
			if kind == "entrypoint" || kind == "manifest" {
				continue // their bits must stay as the fixture made them
			}
			if err := os.Chmod(filepath.Join(bundle, rel), 0o640); err != nil {
				t.Fatal(err)
			}
		}
		if link != "" {
			moveOutAndLink(t, filepath.Join(bundle, link))
		}
		installed, err := InstallLocal(context.Background(), root, bundle)
		if err != nil {
			t.Fatalf("link=%q: %v", link, err)
		}
		return installed.Digest
	}
	plain := digest(t, "")
	for kind, rel := range kinds {
		if got := digest(t, rel); got != plain {
			t.Errorf("linking the %s changed the digest: %s vs %s", kind, got, plain)
		}
	}
	if got := digest(t, "LICENSE"); got != plain {
		t.Errorf("linking an unrelated file changed the digest: %s vs %s", got, plain)
	}
}

// installWithin runs an install and fails the test if it does not return in
// time. A pipe the install is stuck on is opened for writing so it can finish.
func installWithin(t *testing.T, root, source string, pipes ...string) error {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		_, err := InstallLocal(context.Background(), root, source)
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		// A read that waits for end of file never returns, so the failure
		// path does not wait for it: the stuck call is abandoned.
		for _, pipe := range pipes {
			if unblock, err := os.OpenFile(pipe, os.O_RDWR|syscall.O_NONBLOCK, 0); err == nil {
				defer unblock.Close()
			}
		}
		t.Fatal("install did not return")
		return nil
	}
}

// An unrelated link must not make an unreadable or oversized manifest hang or
// be copied before it is judged: the install refuses it as it does without
// the link.
func TestLinkedSourceRefusesInvalidManifestsPromptly(t *testing.T) {
	for _, c := range []struct {
		name    string
		prepare func(t *testing.T, manifest string)
		refused string
	}{
		{"pipe", func(t *testing.T, manifest string) {
			if err := syscall.Mkfifo(manifest, 0o600); err != nil {
				t.Skipf("pipes unavailable: %v", err)
			}
		}, "plugin manifest is not a regular file"},
		{"oversized", func(t *testing.T, manifest string) {
			writeTestFile(t, manifest, strings.Repeat(" ", 300*1024))
		}, "plugin manifest size must be between 1 and"},
	} {
		for _, withLink := range []bool{false, true} {
			name := c.name + " without a link"
			if withLink {
				name = c.name + " with an unrelated link"
			}
			t.Run(name, func(t *testing.T) {
				var copied []string
				sourceCopyObserver = func(rel string) { copied = append(copied, rel) }
				defer func() { sourceCopyObserver = nil }()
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
				err := installWithin(t, root, bundle, manifest)
				if err == nil || !strings.Contains(err.Error(), c.refused) {
					t.Fatalf("error = %v, want it to contain %q", err, c.refused)
				}
				for _, rel := range copied {
					if rel == "manifest.json" {
						t.Fatal("the manifest's bytes were copied before it was judged")
					}
				}
			})
		}
	}
}

// With an unrelated link present, no member kind is read, opened or copied
// before its type and size are judged: each is refused promptly with its own
// words, and none of its bytes were copied.
func TestLinkedSourceJudgesEveryMemberKindBeforeReadingIt(t *testing.T) {
	cases := []struct {
		name    string
		prepare func(t *testing.T, bundle string) (pipe string)
		refused string
		member  string
	}{
		{"pipe member", func(t *testing.T, bundle string) string {
			pipe := filepath.Join(bundle, "pipe")
			if err := syscall.Mkfifo(pipe, 0o600); err != nil {
				t.Skipf("pipes unavailable: %v", err)
			}
			return pipe
		}, "isn't a regular file", "pipe"},
		{"link to a pipe", func(t *testing.T, bundle string) string {
			pipe := filepath.Join(t.TempDir(), "pipe")
			if err := syscall.Mkfifo(pipe, 0o600); err != nil {
				t.Skipf("pipes unavailable: %v", err)
			}
			symlinkTest(t, pipe, filepath.Join(bundle, "extra"))
			return pipe
		}, "something other than a file", "extra"},
		{"link to a device", func(t *testing.T, bundle string) string {
			symlinkTest(t, "/dev/null", filepath.Join(bundle, "extra"))
			return ""
		}, "something other than a file", "extra"},
		{"file over the size limit", func(t *testing.T, bundle string) string {
			file, err := os.Create(filepath.Join(bundle, "big"))
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			if err := file.Truncate(maxBundleBytes + 1); err != nil {
				t.Skipf("sparse files unavailable: %v", err)
			}
			return ""
		}, "exceeds size or file-count limit", "big"},
		{"too many files", func(t *testing.T, bundle string) string {
			for i := 0; i <= maxBundleFiles; i++ {
				writeTestFile(t, filepath.Join(bundle, "many", fmt.Sprintf("f%03d", i)), "x")
			}
			return ""
		}, "exceeds size or file-count limit", ""},
		{"too many folders", func(t *testing.T, bundle string) string {
			for i := 0; i <= maxBundleFiles; i++ {
				if err := os.MkdirAll(filepath.Join(bundle, "dirs", fmt.Sprintf("d%03d", i)), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			return ""
		}, "exceeds directory-count or depth limit", ""},
		{"folders too deep", func(t *testing.T, bundle string) string {
			deep := bundle
			for i := 0; i < 17; i++ {
				deep = filepath.Join(deep, "d")
			}
			if err := os.MkdirAll(deep, 0o700); err != nil {
				t.Fatal(err)
			}
			return ""
		}, "exceeds directory-count or depth limit", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			scratch := t.TempDir()
			t.Setenv("TMPDIR", scratch)
			var copied []string
			sourceCopyObserver = func(rel string) { copied = append(copied, rel) }
			defer func() { sourceCopyObserver = nil }()
			root := testProject(t)
			bundle := testBundle(t, "1.0.0")
			moveOutAndLink(t, filepath.Join(bundle, "LICENSE"))
			pipe := c.prepare(t, bundle)
			err := installWithin(t, root, bundle, pipe)
			if err == nil || !strings.Contains(err.Error(), c.refused) {
				t.Fatalf("error = %v, want it to contain %q", err, c.refused)
			}
			for _, rel := range copied {
				if rel == c.member && c.member != "" {
					t.Fatalf("%s was copied before it was judged", rel)
				}
			}
			for _, name := range readDirNames(scratch) {
				if strings.HasPrefix(name, "teamup-plugin-source-") {
					t.Fatalf("scratch copy left behind: %s", name)
				}
			}
		})
	}
}

// The deepest folder the no-link check allows, with a file inside it, still
// installs when an unrelated link is present.
func TestLinkedSourceKeepsTheNoLinkDepthRule(t *testing.T) {
	root := testProject(t)
	bundle := testBundle(t, "1.0.0")
	moveOutAndLink(t, filepath.Join(bundle, "LICENSE"))
	deep := bundle
	for i := 0; i < 16; i++ {
		deep = filepath.Join(deep, "d")
	}
	writeTestFile(t, filepath.Join(deep, "x"), "x")
	if err := installWithin(t, root, bundle); err != nil {
		t.Fatalf("deepest allowed folder with a file refused: %v", err)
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
