package copilot

import "testing"

func TestProfilesHaveEmptyDescription(t *testing.T) {
	if managedCopilotProfile().Description != "" || copilotBYOCProfile().Description != "" {
		t.Fatal("copilot profile description must be empty")
	}
}
