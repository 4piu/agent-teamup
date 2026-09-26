package manager

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestManagedCodexHookPreservesUnrelatedProjectHooks(t *testing.T) {
	workspace := t.TempDir()
	directory := filepath.Join(workspace, ".codex")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "hooks.json")
	before := []byte(`{"description":"keep","hooks":{"Stop":[{"hooks":[{"type":"command","command":"true"}]}]}}`)
	if err := os.WriteFile(path, before, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := prepareCodexManagedHook(workspace); err != nil {
		t.Fatal(err)
	}
	first, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Description string                     `json:"description"`
		Hooks       map[string]json.RawMessage `json:"hooks"`
	}
	if err := json.Unmarshal(first, &document); err != nil || document.Description != "keep" || len(document.Hooks["Stop"]) == 0 || len(document.Hooks["SessionStart"]) == 0 {
		t.Fatalf("unrelated hooks were not preserved: %s (%v)", first, err)
	}
	if err := prepareCodexManagedHook(workspace); err != nil {
		t.Fatal(err)
	}
	second, err := os.ReadFile(path)
	if err != nil || string(first) != string(second) {
		t.Fatalf("hook preparation was not idempotent: %v", err)
	}
}

func TestManagedCodexHookRejectsConflictsAndSymlinks(t *testing.T) {
	workspace := t.TempDir()
	directory := filepath.Join(workspace, ".codex")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "hooks.json")
	conflict := []byte(`{"hooks":{"SessionStart":[{"hooks":[{"type":"mcp_tool","server":"teamup","tool":"attach","input":{}}]}]}}`)
	if err := os.WriteFile(path, conflict, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := prepareCodexManagedHook(workspace); err == nil {
		t.Fatal("conflicting Teamup hook was accepted")
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(conflict) {
		t.Fatalf("conflicting file was modified: %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(outside, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, path); err != nil {
		t.Fatal(err)
	}
	if err := prepareCodexManagedHook(workspace); err == nil {
		t.Fatal("symlinked hooks file was accepted")
	}
}
