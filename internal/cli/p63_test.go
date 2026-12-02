package cli

import (
	"bytes"
	"strings"
	"testing"
)

func TestP63ManagedOpenCodeRequiresHostEnvironment(t *testing.T) {
	for _, key := range []string{"TEAMUP_MANAGED_LINK", "TEAMUP_MANAGED_MEMBER", "TEAMUP_MANAGED_NONCE", "TEAMUP_MANAGED_SUBJECT"} {
		t.Setenv(key, "")
	}
	var stdout, stderr bytes.Buffer
	code := runOpenCodeConnector([]string{"mcp", "--managed"}, "", strings.NewReader(""), &stdout, &stderr)
	if code == ExitOK || stdout.Len() != 0 || !strings.Contains(stderr.String(), "Managed OpenCode needs the agent manager's launch environment.") {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
}
