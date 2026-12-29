package diskusage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMeasureSeparatesRegularFiles(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, ".teamup")
	files := map[string]string{
		"data/room.sqlite3":         "123",
		"data/room.sqlite3-wal":     "12",
		"data/room.sqlite3-shm":     "1",
		"data/attachments/file":     "1234",
		"data/attachments/sub/file": "12",
		"logs/nested/log":           "12345",
		"programs/core/binary":      "1234567",
		"config/settings.json":      "123",
	}
	for name, data := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(dir, "programs"), filepath.Join(dir, "logs", "linked")); err != nil && !os.IsPermission(err) {
		t.Fatal(err)
	}
	result, err := Measure(root, 100)
	if err != nil {
		t.Fatal(err)
	}
	if result.AttachmentsBytes != 4 || result.AttachmentsWarnBytes != 100 {
		t.Fatal(result)
	}
	want := "Disk: database 6 B, attachments 4 B, logs 5 B, programs 7 B, other 5 B, total 27 B"
	if got := result.Parts.Summary(); got != want {
		t.Fatalf("%s\nwant %s", got, want)
	}
}

func TestMeasureIsolatesUnreadableLogs(t *testing.T) {
	root := t.TempDir()
	logs := filepath.Join(root, ".teamup", "logs")
	if err := os.MkdirAll(logs, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(logs, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(logs, 0700) })
	if _, err := os.ReadDir(logs); !os.IsPermission(err) {
		t.Skip("the current account can read this directory")
	}
	result, err := Measure(root, 100)
	if err != nil {
		t.Fatal(err)
	}
	if result.Parts.Logs.Error == "" || result.Parts.Logs.Bytes != nil ||
		result.Parts.Other.Bytes == nil || *result.Parts.Other.Bytes != 0 ||
		result.Parts.Attachments.Bytes == nil || *result.Parts.Attachments.Bytes != 0 ||
		!strings.HasSuffix(result.Parts.Summary(), "total couldn't measure") {
		t.Fatal(result)
	}
}
