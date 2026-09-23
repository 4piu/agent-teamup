package cursor

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestManagedHoldRejectsInvalidSessionBeforeAttachment(t *testing.T) {
	err := RunManagedHold(context.Background(), strings.NewReader(""), &bytes.Buffer{}, "not-a-session")
	if err == nil || !strings.Contains(err.Error(), "session ID") {
		t.Fatalf("err = %v", err)
	}
}
