package managedacp

import "testing"

func TestProfilesHaveEmptyDescription(t *testing.T) {
	for name, p := range profiles {
		if p.Description != "" {
			t.Fatalf("%s description=%q", name, p.Description)
		}
	}
}
