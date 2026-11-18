package amp

import "testing"

func TestProfileHasEmptyDescription(t *testing.T) {
	if ampProfile().Description != "" {
		t.Fatal("amp profile description must be empty")
	}
}
