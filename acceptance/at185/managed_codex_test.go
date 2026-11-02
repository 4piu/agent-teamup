//go:build acceptance

package at185

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Shared build-root lookup remains after removal of the obsolete busy-urgent
// steering case (Alice, msg_pnhxxwq7m3w7r7wjqwwbhn7cng; P6-2a K-2).
func sourceRoot(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("go", "env", "GOMOD").Output()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Dir(strings.TrimSpace(string(out)))
}
