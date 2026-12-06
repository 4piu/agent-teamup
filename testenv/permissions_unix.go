//go:build !windows

package testenv

import (
	"os"
	"testing"
)

func MakeFixtureAccessible(t testing.TB, path string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func AssertPrivateFixture(t testing.TB, path string, mode os.FileMode) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode() != mode {
		t.Fatalf("%s has mode %v, want %v", path, info.Mode(), mode)
	}
}
