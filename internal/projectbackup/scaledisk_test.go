package projectbackup

import (
	"context"
	"fmt"
	"github.com/4piu/agent-teamup/internal/settings"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestScaleDiskDefaultRetention(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root, id := backupFixture(t)
	base := filepath.Join(os.Getenv("HOME"), ".local/share/teamup/backups", id)
	for i := 0; i < 6; i++ {
		stamp := time.Date(2026, 11, 4, 0, 0, i, 0, time.UTC)
		if _, err := Create(context.Background(), root, id, "", stamp); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(base)
	if err != nil || len(entries) != 5 {
		t.Fatalf("kept %d, %v; want 5", len(entries), err)
	}
	if _, err := os.Stat(filepath.Join(base, "20261104T000000.000Z")); !os.IsNotExist(err) {
		t.Fatal(fmt.Sprint("oldest retained: ", err))
	}
}

// R-12's protection must also hold during the NEXT default backup. A --to
// path can have exactly the same stamp/manifest shape as an owned default.
func TestExplicitStampBackupSurvivesLaterDefaultRetention(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root, id := backupFixture(t)
	now := time.Date(2026, 11, 4, 1, 0, 0, 0, time.UTC)
	if _, err := Create(context.Background(), root, id, "", now); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(os.Getenv("HOME"), ".local/share/teamup/backups", id)
	explicit := filepath.Join(folder, now.Add(time.Second).Format("20060102T150405.000Z"))
	if _, err := Create(context.Background(), root, id, explicit, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	p := settings.Defaults()
	p.BackupKeep = 1
	if _, err := CreateWithSettings(context.Background(), root, id, "", now.Add(2*time.Second), p); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(explicit); err != nil {
		t.Fatalf("R-12 explicit backup was pruned: %v", err)
	}
}
