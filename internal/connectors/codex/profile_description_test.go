package codex

import "testing"

func TestProfilesHaveEmptyDescription(t *testing.T) {
	if managedBootstrapProfile().Description != "" || codexBYOCProfile().Description != "" {
		t.Fatal("codex profile description must be empty")
	}
}
