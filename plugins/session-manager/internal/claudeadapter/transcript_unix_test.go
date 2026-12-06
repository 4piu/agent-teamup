//go:build linux || darwin

package claudeadapter

import (
	"os"
	"testing"
)

func lockTranscriptForTest(t *testing.T, path string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("requires Unix file permissions to deny read access")
	}
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
}
