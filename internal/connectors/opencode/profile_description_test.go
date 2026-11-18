package opencode

import "testing"

func TestProfilesHaveEmptyDescription(t *testing.T) {
	if managedBootstrapProfile().Description != "" || toolRoomProfile().Description != "" || persistentRoomProfile().Description != "" || byocProfile().Description != "" {
		t.Fatal("opencode profile description must be empty")
	}
}
