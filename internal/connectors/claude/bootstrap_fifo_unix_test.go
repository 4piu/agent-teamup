//go:build !windows

package claude

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectortest"
)

func TestBootstrapNeverReplacesAConfigThatBecameAnotherKindOfFile(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, ".mcp.json")
	if err := os.WriteFile(path, []byte(`{"mcpServers":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	plan, err := PlanBootstrap(root, connectortest.NativeFixturePath("/opt/teamup/bin/teamup"), "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Skipf("fifos unavailable: %v", err)
	}
	if err := ApplyBootstrap(plan); err == nil || !strings.Contains(err.Error(), "isn't a regular file") {
		t.Fatalf("apply over a fifo = %v", err)
	}
	if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeNamedPipe == 0 {
		t.Fatalf("the fifo was replaced: %v, %v", info, err)
	}
}
