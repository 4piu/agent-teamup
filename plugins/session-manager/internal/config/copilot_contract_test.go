package config

import "testing"

func TestCopilotBaseInstructionsRefused(t *testing.T) {
	d := Document{Profiles: map[string]Profile{"copilot": {Adapter: CopilotAdapterID, Sandbox: "danger-full-access", ApprovalPolicy: "never", BaseInstructions: "custom"}}}
	if err := d.Validate(); err == nil || err.Error() != "Copilot doesn't take base_instructions" {
		t.Fatalf("error=%v", err)
	}
}
