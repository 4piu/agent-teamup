//go:build !windows

package projectbackup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBackupCopiesLinkedProjectState(t *testing.T) {
	source, target, linked := t.TempDir(), t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(linked, "settings.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(linked, filepath.Join(source, "config")); err != nil {
		t.Fatal(err)
	}
	var files []File
	if err := copyTree(t.Context(), source, target, "config", &files); err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0].Path != "config/settings.json" {
		t.Fatalf("backup entries = %+v", files)
	}
	if data, err := os.ReadFile(filepath.Join(target, "config", "settings.json")); err != nil || string(data) != "{}" {
		t.Fatalf("copied file = %q, %v", data, err)
	}
	if err := os.Symlink(linked, filepath.Join(linked, "loop")); err != nil {
		t.Fatal(err)
	}
	if err := copyTree(t.Context(), source, t.TempDir(), "config", &files); err == nil || !strings.Contains(err.Error(), "directory loop") {
		t.Fatalf("directory loop error = %v", err)
	}
}
