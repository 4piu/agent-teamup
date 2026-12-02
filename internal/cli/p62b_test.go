package cli

import (
	"bytes"
	"strings"
	"testing"
)

func TestManagedCopilotRequiresCompleteLaunchEnvironment(t *testing.T) {
	for _, tc := range []struct{ name, link, member, nonce, subject, token string }{
		{name: "absent"},
		{"malformed token", "/var/tmp/host.sock", "mem_zvgx9grn9nn3xmggh61qp50dzg", strings.Repeat("a", 64), "copilot:12345678-1234-1234-1234-123456789abc", "ABC"},
		{"malformed subject", "/var/tmp/host.sock", "mem_zvgx9grn9nn3xmggh61qp50dzg", strings.Repeat("a", 64), "copilot:not-a-uuid", strings.Repeat("b", 64)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TEAMUP_MANAGED_LINK", tc.link)
			t.Setenv("TEAMUP_MANAGED_MEMBER", tc.member)
			t.Setenv("TEAMUP_MANAGED_NONCE", tc.nonce)
			t.Setenv("TEAMUP_MANAGED_SUBJECT", tc.subject)
			t.Setenv("TEAMUP_MANAGED_HTTP_TOKEN", tc.token)
			var out, errs bytes.Buffer
			code := runCopilotConnector([]string{"mcp", "--managed"}, "", strings.NewReader(""), &out, &errs)
			if code != ExitUsage || out.Len() != 0 || !strings.Contains(errs.String(), "Managed Copilot needs the agent manager's launch environment.") {
				t.Fatalf("code=%d out=%q err=%q", code, out.String(), errs.String())
			}
		})
	}
}
func TestCopilotHoldRouteRemoved(t *testing.T) {
	var out, errs bytes.Buffer
	if code := runCopilotConnector([]string{"hold", "--session-id", "12345678-1234-1234-1234-123456789abc"}, "", strings.NewReader(""), &out, &errs); code != ExitUsage || out.Len() != 0 {
		t.Fatalf("code=%d out=%q err=%q", code, out.String(), errs.String())
	}
}
