package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFollowedInfoSeesALinkedPluginFolderAsAFolder(t *testing.T) {
	dir := t.TempDir()
	folder := filepath.Join(dir, "plugin")
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(folder, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	info, err := os.Lstat(link)
	if err != nil {
		t.Fatal(err)
	}
	if !followedInfo(link, info).IsDir() {
		t.Fatal("a link to a folder was not treated as a folder")
	}
	dangling := filepath.Join(dir, "dangling")
	if err := os.Symlink(filepath.Join(dir, "missing"), dangling); err != nil {
		t.Fatal(err)
	}
	info, _ = os.Lstat(dangling)
	if followedInfo(dangling, info).IsDir() {
		t.Fatal("a link that leads nowhere was treated as a folder")
	}
}
