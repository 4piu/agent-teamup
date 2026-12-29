package diskusage

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDirectRegularFilesUseLogicalSize(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, ".teamup/data/attachments")
	os.MkdirAll(dir, 0700)
	f, err := os.Create(filepath.Join(dir, "sparse"))
	if err != nil {
		t.Fatal(err)
	}
	if err = f.Truncate(5 << 30); err != nil {
		t.Fatal(err)
	}
	f.Close()
	os.Mkdir(filepath.Join(dir, "nested"), 0700)
	os.WriteFile(filepath.Join(dir, "nested", "ignored"), []byte("nested"), 0600)
	os.Symlink(filepath.Join(dir, "sparse"), filepath.Join(dir, "link"))
	storage, err := Measure(root, 5<<30)
	size := storage.AttachmentsBytes
	if err != nil || size != 5<<30 {
		t.Fatal(size, err)
	}
	if FormatBytes(size) != "5 GB" || FormatBytes(1536) != "1.5 KB" {
		t.Fatal("format")
	}
}
