package plugins

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// A program member linked to a file with another suffix is judged by the
// member's own name, the name the install publishes, and by the file's type
// and access. It builds on every platform so the Windows suffix rule runs
// where it applies.
func TestBundleExecutableLinkedToATargetWithAnotherSuffix(t *testing.T) {
	root := t.TempDir()
	member := filepath.Join(root, "bundle", "bin", programFileName("demo"))
	target := filepath.Join(root, "outside", "demo.bin")
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("program"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(member), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, member); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	got, err := resolveBundleExecutable(filepath.Join(root, "bundle"), "bin/"+programFileName("demo"))
	if err != nil {
		t.Fatal(err)
	}
	if got != member {
		t.Fatalf("executable=%q, want the member %q", got, member)
	}
}

func programFileName(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}
