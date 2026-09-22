package copilot

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestManagedHoldRejectsInvalidIdentityBeforeRoom(t *testing.T) {
	err := RunManagedHold(context.Background(), strings.NewReader(""), &bytes.Buffer{}, "not-a-session")
	if err == nil || !strings.Contains(err.Error(), "session ID is invalid") {
		t.Fatalf("error = %v", err)
	}
}
