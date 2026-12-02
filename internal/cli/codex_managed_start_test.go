package cli

import (
	"bytes"
	"strings"
	"testing"
)

func TestCodexManagedRequiresHostEnvironment(t *testing.T) {
	t.Setenv("TEAMUP_MANAGED_LINK", "")
	var out, stderr bytes.Buffer
	code := runCodexConnector([]string{"mcp", "--managed"}, "", strings.NewReader(""), &out, &stderr)
	if code == ExitOK || !strings.Contains(stderr.String(), "Managed Codex needs the agent manager's launch environment.") {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, out.String(), stderr.String())
	}
}

func TestCodexRetiredManagedFormIsRejected(t *testing.T) {
	var out, stderr bytes.Buffer
	code := runCodexConnector([]string{"mcp", "--codex-bin", "codex", "--binding-id", "bnd_old", "--driver-socket", "/tmp/old.sock"}, "", strings.NewReader(""), &out, &stderr)
	if code != ExitUsage || !strings.Contains(stderr.String(), "usage:") {
		t.Fatalf("exit=%d stderr=%q", code, stderr.String())
	}
}
