package config

import (
	"strings"
	"testing"
)

func TestP63TemplateRefusals(t *testing.T) {
	for _, tc := range []struct{ sandbox, base, want string }{{"workspace-write", "", "OpenCode requires danger-full-access"}, {"danger-full-access", "hello", "OpenCode doesn't take base_instructions"}} {
		d := Document{Profiles: map[string]Profile{"opencode": {Adapter: OpenCodeAdapterID, ApprovalPolicy: "never", Sandbox: tc.sandbox, BaseInstructions: tc.base}}}
		if err := d.Validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("got %v, want %s", err, tc.want)
		}
	}
}
