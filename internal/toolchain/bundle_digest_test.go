package toolchain

import (
	"os"
	"path/filepath"
	"strings"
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

func TestSHA256RegularFileRefusesWhatItCannotReadWhole(t *testing.T) {
	dir := t.TempDir()
	small := filepath.Join(dir, "small")
	if err := os.WriteFile(small, []byte("abc"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := SHA256RegularFile(small, 16); err != nil || got != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("got %q, %v", got, err)
	}
	if _, err := SHA256RegularFile(small, 2); err == nil || !strings.Contains(err.Error(), "larger than the limit") {
		t.Fatalf("an oversized file was hashed: %v", err)
	}
	if _, err := SHA256RegularFile(dir, 16); err == nil {
		t.Fatal("a folder was hashed")
	}
}
