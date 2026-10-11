package managedacp

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestProfilesAreExactAndComplete(t *testing.T) {
	want := map[string]string{
		"cursor": "cursor",
		"grok":   "grok",
		"kimi":   "kimi",
		"qwen":   "qwen",
		"pi":     "pi",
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
	for _, name := range []string{"cursor", "pi"} {
		for _, session := range []string{"not-a-session", "C9941A55-3765-421E-972F-05DC1138C3A3"} {
			var output bytes.Buffer
			err := RunManagedHold(context.Background(), strings.NewReader(""), &output, name, session)
			if err == nil || !strings.Contains(err.Error(), "session ID") || output.Len() != 0 {
				t.Fatalf("%s session %q: err = %v, output = %q", name, session, err, output.String())
			}
		}
	}
}

func TestPiWakeRoutes(t *testing.T) {
	profile, _ := Lookup("pi")
	want := map[string]string{"pi/start-wake": "start", "pi/follow-up": "queue", "pi/steer-queued": "steer"}
	if len(profile.Methods) != len(want) {
		t.Fatalf("Pi methods = %+v", profile.Methods)
	}
	for _, method := range profile.Methods {
		if want[method.MethodID] != method.NativeAction || method.ResponseKind != "queued" {
			t.Fatalf("Pi method = %+v", method)
		}
		delete(want, method.MethodID)
	}
	if len(want) != 0 {
		t.Fatalf("missing Pi methods: %v", want)
	}
}
