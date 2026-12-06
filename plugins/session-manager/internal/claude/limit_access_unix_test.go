//go:build linux || darwin

package claude

import (
	"os"
	"testing"
)

func denyTranscriptRead(t *testing.T, path string) func() {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("requires Unix file permissions to deny read access")
	}
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	restore := func() {
		if err := os.Chmod(path, 0o600); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(restore)
	return restore
}
