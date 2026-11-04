package cli

import (
	"bytes"
	"strings"
	"testing"
)

func TestClaudeManagedMCPRequiresEveryLaunchVariable(t *testing.T) {
	vars := []string{"TEAMUP_MANAGED_LINK", "TEAMUP_MANAGED_MEMBER", "TEAMUP_MANAGED_NONCE", "TEAMUP_MANAGED_SUBJECT"}
	values := []string{"/tmp/host-link.sock", "mem_00000000000000000000000000", strings.Repeat("a", 64), "claude-code-session-v1:11111111-1111-4111-8111-111111111111"}
	for i, missing := range vars {
		t.Run(missing, func(t *testing.T) {
			for j, variable := range vars {
				v := values[j]
				if j == i {
					v = ""
				}
				t.Setenv(variable, v)
			}
			var out, errout bytes.Buffer
			code := runClaudeConnector([]string{"mcp", "--managed"}, "", strings.NewReader(""), &out, &errout)
			if code != 2 || !strings.Contains(errout.String(), "Managed start is missing "+missing+".") || out.Len() != 0 {
				t.Fatalf("code=%d stdout=%q stderr=%q", code, out.String(), errout.String())
			}
		})
	}
}
