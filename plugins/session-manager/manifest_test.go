package sessionmanager_test

import (
	"encoding/json"
	"os"
	"sort"
	"strings"
	"testing"
)

func TestManifestDeclaresNarrowOperatorCatalog(t *testing.T) {
	data, err := os.ReadFile("manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		ManifestVersion int    `json:"manifest_version"`
		PluginID        string `json:"plugin_id"`
		Operations      []struct {
			ID             string   `json:"id"`
			Version        int      `json:"version"`
			Destructive    bool     `json:"destructive"`
			AllowedCallers []string `json:"allowed_callers"`
			InputSchema    struct {
				Properties map[string]struct {
					Enum []string `json:"enum"`
				} `json:"properties"`
			} `json:"input_schema"`
		} `json:"operations"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	if document.ManifestVersion != 2 || document.PluginID != "teamup.session-manager" {
		t.Fatalf("manifest identity = %#v", document)
	}
	want := []string{"controller.acquire", "controller.pause", "controller.release", "controller.stop-task", "worker.cancel", "worker.clear", "worker.close-unresolved", "worker.compact", "worker.configure", "worker.configure-options", "worker.conversation", "worker.conversation-item", "worker.enroll", "worker.enroll-candidates", "worker.inspect", "worker.list", "worker.message", "worker.message-cancel", "worker.message-discard", "worker.message-resend", "worker.message-steer", "worker.processes", "worker.remove", "worker.spawn", "worker.spawn-options", "worker.turns"}
	got := make([]string, 0, len(document.Operations))
	for _, operation := range document.Operations {
		got = append(got, operation.ID)
		wantVersion := 1
		// spawn 3 and enroll 4 carry optional member details (2026-10-14).
		if operation.ID == "worker.spawn" {
			wantVersion = 3
		}
		if operation.ID == "worker.enroll" {
			wantVersion = 4
		}
		if operation.ID == "worker.remove" {
			wantVersion = 2
		}
		// The conversation reads also admit the coordinator the core resolves;
		// everything else is the operator's alone.
		wantCallers := []string{"operator"}
		if operation.ID == "worker.turns" || operation.ID == "worker.conversation" || operation.ID == "worker.conversation-item" || strings.HasPrefix(operation.ID, "worker.message") || operation.ID == "worker.processes" || operation.ID == "worker.spawn" || operation.ID == "worker.enroll" || operation.ID == "worker.remove" || operation.ID == "worker.clear" || operation.ID == "worker.compact" {
			wantCallers = []string{"operator", "coordinator"}
		}
		if operation.Version != wantVersion || len(operation.AllowedCallers) != len(wantCallers) {
			t.Fatalf("operation authority = %#v", operation)
		}
		for index := range wantCallers {
			if operation.AllowedCallers[index] != wantCallers[index] {
				t.Fatalf("operation authority = %#v", operation)
			}
		}
		wantDestructive := operation.ID == "worker.spawn" || operation.ID == "worker.enroll" || operation.ID == "worker.configure" || operation.ID == "controller.acquire" || operation.ID == "controller.release" || operation.ID == "controller.pause" || operation.ID == "controller.stop-task" || operation.ID == "worker.remove" ||
			operation.ID == "worker.cancel" || operation.ID == "worker.close-unresolved" || operation.ID == "worker.clear" || operation.ID == "worker.compact" || strings.HasPrefix(operation.ID, "worker.message")
		if operation.Destructive != wantDestructive {
			t.Fatalf("operation destructive flag = %#v", operation)
		}
		if operation.ID == "worker.spawn" || operation.ID == "worker.enroll" || operation.ID == "worker.enroll-candidates" {
			harnesses := operation.InputSchema.Properties["harness_id"].Enum
			wantHarnesses := []string{"codex", "claude", "copilot", "opencode"}
			if operation.ID == "worker.enroll" {
				wantHarnesses = []string{"codex", "copilot", "opencode"}
			}
			// Candidates only for apps whose conversations can be listed
			// (design D5); clients offer Adopt only for these.
			if operation.ID == "worker.enroll-candidates" {
				wantHarnesses = []string{"codex", "copilot", "opencode"}
			}
			if len(harnesses) != len(wantHarnesses) {
				t.Fatalf("%s harnesses = %v", operation.ID, harnesses)
			}
			for index := range wantHarnesses {
				if harnesses[index] != wantHarnesses[index] {
					t.Fatalf("%s harnesses = %v", operation.ID, harnesses)
				}
			}
		}
	}
	sort.Strings(got)
	if len(got) != len(want) {
		t.Fatalf("operation IDs = %#v", got)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("operation IDs = %#v", got)
		}
	}
}

func TestProcessPreviewSchemaMatchesConfiguredByteMaximum(t *testing.T) {
	data, err := os.ReadFile("manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	start := strings.Index(text, `"id": "worker.processes"`)
	end := strings.Index(text[start+1:], `"id": "worker.inspect"`)
	if start < 0 || end < 0 {
		t.Fatal("worker.processes manifest section missing")
	}
	section := text[start : start+1+end]
	if strings.Count(section, `"maxLength": 16384`) != 2 || strings.Contains(section, `"maxLength": 1024`) {
		t.Fatalf("process preview bounds do not match 16 KiB runtime maximum")
	}
}
