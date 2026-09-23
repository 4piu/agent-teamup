package managedacp

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestProfilesAreExactAndComplete(t *testing.T) {
	want := map[string]string{
		"cursor": "cursor/acp-session-v1",
		"grok":   "grok-build/session-v1",
		"kimi":   "kimi-code/session-v1",
		"qwen":   "qwen-code/session-v1",
		"pi":     "pi/session-v1",
	}
	for name, namespace := range want {
		profile, ok := Lookup(name)
		if !ok || profile.Name != name || profile.SubjectNamespace != namespace || profile.AdapterID == "" ||
			profile.AdapterVersion != "1" || profile.DisplayName == "" || (profile.PromptMethodID == "") == (len(profile.Methods) == 0) || profile.Description == "" {
			t.Fatalf("profile %q = %+v, present=%t", name, profile, ok)
		}
	}
	if _, ok := Lookup("unknown"); ok {
		t.Fatal("unknown managed ACP connector was accepted")
	}
}

func TestManagedHoldRejectsInvalidSessionBeforeAttachment(t *testing.T) {
	err := RunManagedHold(context.Background(), strings.NewReader(""), &bytes.Buffer{}, "cursor", "not-a-session")
	if err == nil || !strings.Contains(err.Error(), "session ID") {
		t.Fatalf("err = %v", err)
	}
}
