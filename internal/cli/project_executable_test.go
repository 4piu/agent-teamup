package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProjectExecutableRequiresLocalRegularExecutable(t *testing.T) {
	root := t.TempDir()
	if _, err := projectExecutable(root); err == nil {
		t.Fatal("missing project executable must fail")
	}
	bin := filepath.Join(root, ".teamup", "programs", "core")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(bin, "teamup-core")
	if err := os.WriteFile(path, []byte("binary"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := projectExecutable(root); err == nil {
		t.Fatal("non-executable file must fail")
	}
	if err := os.Chmod(path, 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := projectExecutable(root)
	if err != nil || got != path {
		t.Fatalf("projectExecutable = %q, %v; want %q", got, err, path)
	}
	if _, err := verifiedProjectExecutable(root); err == nil {
		t.Fatal("unselected executable must fail verification")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/bin/sh", path); err != nil {
		t.Fatal(err)
	}
	if _, err := projectExecutable(root); err == nil || !strings.Contains(err.Error(), "regular executable") {
		t.Fatalf("symlink accepted: %v", err)
	}
}
