//go:build acceptance

package managedcodex

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Shared build-root lookup remains after removal of the obsolete busy-urgent
// steering
func sourceRoot(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("go", "env", "GOMOD").Output()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Dir(strings.TrimSpace(string(out)))
}
