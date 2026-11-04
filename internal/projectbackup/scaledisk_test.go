package projectbackup

import (
	"context"
	"fmt"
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
		if _, err := Create(context.Background(), root, id, filepath.Join(base, stamp.Format("20060102T150405.000Z")), stamp); err != nil {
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
