package sessionmanager_test

import (
	"encoding/json"
	"os"
	"sort"
	"testing"
)

func TestManifestDeclaresNarrowOperatorCatalog(t *testing.T) {
	data, err := os.ReadFile("manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		ManifestVersion int      `json:"manifest_version"`
		PluginID        string   `json:"plugin_id"`
		Permissions     []string `json:"requested_permissions"`
		Operations      []struct {
			ID             string   `json:"id"`
			Version        int      `json:"version"`
			Destructive    bool     `json:"destructive"`
			AllowedCallers []string `json:"allowed_callers"`
		} `json:"operations"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	if document.ManifestVersion != 2 || document.PluginID != "teamup.session-manager" {
		t.Fatalf("manifest identity = %#v", document)
	}
	if len(document.Permissions) != 2 || document.Permissions[0] != "service.commands" || document.Permissions[1] != "service.publish" {
		t.Fatalf("permissions = %#v", document.Permissions)
	}
	want := []string{"controller.acquire", "controller.release", "worker.configure", "worker.configure-options", "worker.enroll", "worker.inspect", "worker.list", "worker.spawn", "worker.spawn-options"}
	got := make([]string, 0, len(document.Operations))
	for _, operation := range document.Operations {
		got = append(got, operation.ID)
		wantVersion := 1
		if operation.ID == "worker.spawn" || operation.ID == "worker.enroll" {
			wantVersion = 2
		}
		if operation.Version != wantVersion || len(operation.AllowedCallers) != 1 || operation.AllowedCallers[0] != "operator" {
			t.Fatalf("operation authority = %#v", operation)
		}
		wantDestructive := operation.ID == "worker.spawn" || operation.ID == "worker.enroll" || operation.ID == "worker.configure" || operation.ID == "controller.acquire" || operation.ID == "controller.release"
		if operation.Destructive != wantDestructive {
			t.Fatalf("operation destructive flag = %#v", operation)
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
