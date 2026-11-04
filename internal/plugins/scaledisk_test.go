package plugins

import (
	"os"
	"path/filepath"
	"testing"
)

func TestScaleDiskOversizedPluginLogStarts(t *testing.T) {
	root := t.TempDir()
	directory := filepath.Join(root, ".teamup/logs/plugins")
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "teamup.fixture.stderr.log")
	if err := os.WriteFile(path, make([]byte, 11<<20), 0600); err != nil {
		t.Fatal(err)
	}
	writer, err := openServiceLog(root, "teamup.fixture")
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if _, err := writer.Write([]byte("new line\n")); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path + ".1")
	if err != nil || info.Size() != 11<<20 {
		t.Fatalf("rotation: %v %v", info, err)
	}
}
