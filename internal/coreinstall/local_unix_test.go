//go:build !windows

package coreinstall

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestSourceBinaryNeedsOnlyToBeAnExecutableFile(t *testing.T) {
	dir := t.TempDir()
	shared := filepath.Join(dir, "shared")
	if err := os.WriteFile(shared, []byte("x"), 0o775); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shared, 0o775); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(shared)
	if err != nil {
		t.Fatal(err)
	}
	if err := ownedExecutable(shared, info); err != nil {
		t.Fatalf("group-writable binary refused: %v", err)
	}

	plain := filepath.Join(dir, "plain")
	if err := os.WriteFile(plain, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	info, _ = os.Lstat(plain)
	if err := ownedExecutable(plain, info); err == nil {
		t.Fatal("accepted a file that isn't executable")
	}

	link := filepath.Join(dir, "link")
	if err := os.Symlink(shared, link); err != nil {
		t.Fatal(err)
	}
	info, _ = os.Lstat(link)
	if err := ownedExecutable(link, info); err == nil {
		t.Fatal("accepted a symlink")
	}
}

func TestSourceBinaryLinkLeadsToTheProgram(t *testing.T) {
	dir := t.TempDir()
	program := filepath.Join(dir, "program")
	if err := os.WriteFile(program, []byte("x"), 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(program, link); err != nil {
		t.Fatal(err)
	}
	got, err := followBinaryLink(link)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := filepath.EvalSymlinks(program)
	if got != want {
		t.Fatalf("followed to %q, want %q", got, want)
	}
	info, err := os.Lstat(got)
	if err != nil || ownedExecutable(got, info) != nil {
		t.Fatalf("target refused: %v", err)
	}

	dangling := filepath.Join(dir, "dangling")
	if err := os.Symlink(filepath.Join(dir, "missing"), dangling); err != nil {
		t.Fatal(err)
	}
	if _, err := followBinaryLink(dangling); err == nil || !strings.Contains(err.Error(), "leads nowhere") {
		t.Fatalf("dangling link error = %v", err)
	}
}

func TestInstallRefusalNamesTheBinaryTheCallerGave(t *testing.T) {
	dir := t.TempDir()
	folder := filepath.Join(dir, "folder")
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(folder, link); err != nil {
		t.Fatal(err)
	}
	err := Install(Options{ProjectRoot: dir, BinaryPath: link, CallerDir: dir})
	if err == nil || !strings.Contains(err.Error(), link) {
		t.Fatalf("refusal = %v, want it to name %s", err, link)
	}
}

// Every state the program named by --binary can be in.
func TestSourceBinaryEveryState(t *testing.T) {
	cases := []struct {
		name    string
		prepare func(t *testing.T, dir string) string
		refused string
	}{
		{"executable file", func(t *testing.T, dir string) string {
			return writeProgram(t, filepath.Join(dir, "p"), 0o700)
		}, ""},
		{"group-writable executable", func(t *testing.T, dir string) string {
			return writeProgram(t, filepath.Join(dir, "p"), 0o775)
		}, ""},
		{"link to an executable", func(t *testing.T, dir string) string {
			target := writeProgram(t, filepath.Join(dir, "p"), 0o700)
			link := filepath.Join(dir, "l")
			symlinkOrSkip(t, target, link)
			return link
		}, ""},
		{"file that is not executable", func(t *testing.T, dir string) string {
			return writeProgram(t, filepath.Join(dir, "p"), 0o600)
		}, "isn't executable"},
		{"link to a file that is not executable", func(t *testing.T, dir string) string {
			target := writeProgram(t, filepath.Join(dir, "p"), 0o600)
			link := filepath.Join(dir, "l")
			symlinkOrSkip(t, target, link)
			return link
		}, "isn't executable"},
		{"folder", func(t *testing.T, dir string) string {
			p := filepath.Join(dir, "d")
			if err := os.Mkdir(p, 0o700); err != nil {
				t.Fatal(err)
			}
			return p
		}, "isn't a regular file"},
		{"link to a folder", func(t *testing.T, dir string) string {
			link := filepath.Join(dir, "l")
			symlinkOrSkip(t, dir, link)
			return link
		}, "isn't a regular file"},
		{"link to nothing", func(t *testing.T, dir string) string {
			link := filepath.Join(dir, "l")
			symlinkOrSkip(t, filepath.Join(dir, "gone"), link)
			return link
		}, "leads nowhere"},
		{"link loop", func(t *testing.T, dir string) string {
			a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
			symlinkOrSkip(t, b, a)
			symlinkOrSkip(t, a, b)
			return a
		}, "leads nowhere"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path := c.prepare(t, t.TempDir())
			followed, err := followBinaryLink(path)
			if err == nil {
				var info os.FileInfo
				if info, err = os.Lstat(followed); err == nil {
					err = ownedExecutable(followed, info)
				}
			}
			if c.refused == "" {
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.refused) {
				t.Fatalf("error = %v, want it to contain %q", err, c.refused)
			}
		})
	}
}

func writeProgram(t *testing.T, path string, mode os.FileMode) string {
	t.Helper()
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func symlinkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
}

// ownerOverride reports a different owner for the same file, standing in for
// a program another account owns, which can't be created without privileges.
type ownerOverride struct {
	os.FileInfo
	uid uint32
}

func (o ownerOverride) Sys() any {
	stat := *(o.FileInfo.Sys().(*syscall.Stat_t))
	stat.Uid = o.uid
	return &stat
}

func TestSourceBinaryOfAnotherOwnerIsAccepted(t *testing.T) {
	path := writeProgram(t, filepath.Join(t.TempDir(), "p"), 0o755)
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	other := ownerOverride{FileInfo: info, uid: uint32(os.Geteuid()) + 1}
	// Control: the stand-in really reports another owner.
	if got := other.Sys().(*syscall.Stat_t).Uid; got == uint32(os.Geteuid()) {
		t.Fatalf("stand-in reports the test account as owner (%d)", got)
	}
	if err := ownedExecutable(path, other); err != nil {
		t.Fatalf("program owned by another account refused: %v", err)
	}
	// Control: the same stand-in is still refused for something other than
	// who owns it.
	plain := writeProgram(t, filepath.Join(t.TempDir(), "q"), 0o600)
	plainInfo, _ := os.Lstat(plain)
	if err := ownedExecutable(plain, ownerOverride{FileInfo: plainInfo, uid: uint32(os.Geteuid()) + 1}); err == nil {
		t.Fatal("a program that isn't executable was accepted")
	}
}
