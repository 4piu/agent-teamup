package toolchain

import (
	"os"
	"path/filepath"
	"testing"
)

func TestBundleDigestRejectsChangedAncillaryAndSymlinkMembers(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "settings.json")
	if err := os.WriteFile(file, []byte(`{"value":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	first, err := BundleDigest(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(`{"value":2}`), 0o600); err != nil {
		t.Fatal(err)
	}
	second, err := BundleDigest(root)
	if err != nil || second == first {
		t.Fatalf("ancillary file mutation digest=%q prior=%q err=%v", second, first, err)
	}
	outside := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(outside, []byte(`{"value":2}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, file); err != nil {
		t.Fatal(err)
	}
	if _, err := BundleDigest(root); err == nil {
		t.Fatal("bundle digest followed an ancillary symlink")
	}
}
