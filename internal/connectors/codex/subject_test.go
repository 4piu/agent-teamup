package codex

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateCodexRootThreadSources(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CODEX_HOME", root)
	writeSessionMeta := func(t *testing.T, subject, source string) {
		t.Helper()
		directory := filepath.Join(root, "sessions", "2026", "09", "20")
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
		body := `{"type":"session_meta","payload":{"id":"` + subject + `","source":` + source + `}}` + "\n"
		if err := os.WriteFile(filepath.Join(directory, "rollout-2026-09-20T00-00-00-"+subject+".jsonl"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	writeSessionMeta(t, testThreadID, `"exec"`)
	if err := validateCodexRootThread(testThreadID); err != nil {
		t.Fatalf("root thread rejected: %v", err)
	}
	custom := "423e4567-e89b-12d3-a456-426614174000"
	writeSessionMeta(t, custom, `{"custom":"embedded-controller"}`)
	if err := validateCodexRootThread(custom); err != nil {
		t.Fatalf("custom root thread rejected: %v", err)
	}

	subject := "223e4567-e89b-12d3-a456-426614174000"
	writeSessionMeta(t, subject, `{"subagent":{"thread_spawn":{"parent_thread_id":"`+testThreadID+`"}}}`)
	if err := validateCodexRootThread(subject); err == nil || !strings.Contains(err.Error(), "spawned subagents") {
		t.Fatalf("subagent validation = %v", err)
	}
	internal := "523e4567-e89b-12d3-a456-426614174000"
	writeSessionMeta(t, internal, `{"internal":"compact"}`)
	if err := validateCodexRootThread(internal); err == nil || !strings.Contains(err.Error(), "internal threads") {
		t.Fatalf("internal validation = %v", err)
	}

	missing := "323e4567-e89b-12d3-a456-426614174000"
	if err := validateCodexRootThread(missing); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("missing validation = %v", err)
	}
}
