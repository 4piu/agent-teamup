package plugins

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/storage"
)

func TestProjectReferenceCheckerUsesOnlySelectedProject(t *testing.T) {
	root := privateRegistryDirectory(t)
	projectID := generatePluginTestID(t, "prj", 0x61)
	checker := NewProjectReferenceChecker(root, projectID)
	if err := checker.CheckPluginUnreferenced(context.Background(), "fixture.service"); err != nil {
		t.Fatal(err)
	}
	dataDirectory := filepath.Join(root, ".teamup", "data")
	if err := os.Mkdir(dataDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := storage.Open(projectID, filepath.Join(dataDirectory, projectDatabaseName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	now := time.Now().UTC().UnixMicro()
	_, err = store.DB().Exec(`INSERT INTO plugin_enablements(
plugin_id, component_kind, service_id, enabled, startup_mode, config_path,
approved_registration_path, approved_registration_revision, revision,
created_at_us, updated_at_us, disabled_at_us
) VALUES('fixture.service', 'service', ?, 1, 'manual', NULL, ?, 1, 1, ?, ?, NULL)`,
		generatePluginTestID(t, "svc", 0x62), "/external/manifest.json", now, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := checker.CheckPluginUnreferenced(context.Background(), "fixture.service"); !errors.Is(err, ErrPluginStillEnabled) {
		t.Fatalf("enabled reference error = %v", err)
	}
	if _, err := store.DB().Exec(`UPDATE plugin_enablements SET enabled=0, disabled_at_us=?, updated_at_us=? WHERE plugin_id='fixture.service'`, now, now); err != nil {
		t.Fatal(err)
	}
	if err := checker.CheckPluginUnreferenced(context.Background(), "fixture.service"); err != nil {
		t.Fatalf("disabled tombstone blocked selection removal: %v", err)
	}
}

func TestProjectReferenceCheckerFailsClosedOnCorruptDatabase(t *testing.T) {
	root := privateRegistryDirectory(t)
	dataDirectory := filepath.Join(root, ".teamup", "data")
	if err := os.Mkdir(dataDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDirectory, projectDatabaseName), []byte("not sqlite"), 0o600); err != nil {
		t.Fatal(err)
	}
	checker := NewProjectReferenceChecker(root, generatePluginTestID(t, "prj", 0x63))
	if err := checker.CheckPluginUnreferenced(context.Background(), "fixture.service"); err == nil {
		t.Fatal("corrupt project database was silently skipped")
	}
}
