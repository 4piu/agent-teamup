package claude

import "testing"

func TestProfilesHaveEmptyDescription(t *testing.T) {
	if managedBootstrapProfile().Description != "" || byocProfile().Description != "" {
		t.Fatal("claude profile description must be empty")
	}
}
