//go:build linux || darwin

package adaptertest

import (
	"os"
	"testing"
)

func CheckPrivateFile(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("%s has mode %v, want 0600", path, info.Mode())
	}
}
