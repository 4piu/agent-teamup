package projectbackup

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/storage"
)

func TestCreatePublishesValidatedManifestAndClassifiedState(t *testing.T) {
	root := t.TempDir()
	selected, err := project.Init(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	for _, directory := range []string{"data", "run", "config", filepath.Join("data", "plugins", "fixture")} {
		if err := os.MkdirAll(filepath.Join(root, ".teamup", directory), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	store, err := storage.Open(selected.Binding.ProjectID, filepath.Join(root, ".teamup", "data", "room.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".teamup", "config", "settings.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".teamup", "data", "plugins", "fixture", "state"), []byte("state\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "snapshot")
	created := time.Date(2026, 10, 27, 12, 0, 0, 123000000, time.UTC)
	result, err := Create(context.Background(), root, selected.Binding.ProjectID, target, created)
	if err != nil {
		t.Fatal(err)
	}
	if result.Path != target || len(result.Missing) != 0 {
		t.Fatalf("result=%+v", result)
	}
	data, err := os.ReadFile(filepath.Join(target, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest Manifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.FormatVersion != 1 || manifest.ProjectID != selected.Binding.ProjectID || manifest.CreatedAt != created.Format(time.RFC3339Nano) || len(manifest.Files) < 4 {
		t.Fatalf("manifest=%+v", manifest)
	}
	for _, rel := range []string{"data/room.sqlite3", "project.json", "config/settings.json", "data/plugins/fixture/state"} {
		if _, err := os.Stat(filepath.Join(target, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("missing %s: %v", rel, err)
		}
	}
}
