package copilot

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestManagedToolRejectsIdentityMethodAndInputBeforeRoom(t *testing.T) {
	for _, test := range []struct {
		name, session, method, input, wanted string
	}{
		{"identity", "not-a-session", "status", `{}`, "session ID is invalid"},
		{"method", "11111111-1111-4111-8111-111111111111", "native_prompt", `{}`, "method is invalid"},
		{"input", "11111111-1111-4111-8111-111111111111", "status", `{"unknown":true}`, "decode Teamup tool input"},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := RunManagedTool(context.Background(), strings.NewReader(test.input), &bytes.Buffer{}, test.session, test.method)
			if err == nil || !strings.Contains(err.Error(), test.wanted) {
				t.Fatalf("error = %v, want %q", err, test.wanted)
			}
		})
	}
}
