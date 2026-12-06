//go:build !windows

package webui

import (
	"os"
	"sync"
	"testing"
)

func restrictConfigWrites(t *testing.T, directory string) func() {
	t.Helper()
	if err := os.Chmod(directory, 0o500); err != nil {
		t.Fatal(err)
	}
	restore := sync.OnceFunc(func() {
		if err := os.Chmod(directory, 0o700); err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(restore)
	return restore
}
