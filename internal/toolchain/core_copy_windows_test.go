package toolchain

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/project"
)

func TestWindowsCoreCopyRefreshesOnSizeOrModificationTime(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	selected, err := project.Init(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root, projectID := selected.Root, selected.Binding.ProjectID
	pinned := filepath.Join(root, ".teamup", "teamup-core.exe")
	payload := []byte("fixture core")
	if err := os.WriteFile(pinned, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	copyPath, err := coreForLaunch(projectID, pinned)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(os.Getenv("LOCALAPPDATA"), "Teamup", "run", projectID)
	if filepath.Dir(copyPath) != want || !IsCoreCopy(projectID, copyPath) || IsCoreCopy(projectID, pinned) {
		t.Fatalf("core copy = %q, want copy under %q", copyPath, want)
	}

	source, err := os.Stat(pinned)
	if err != nil {
		t.Fatal(err)
	}
	for _, changed := range []struct {
		name, contents string
		mtime          time.Time
	}{
		{name: "size", contents: "longer version", mtime: source.ModTime()},
		{name: "modification time", contents: "newer revision", mtime: source.ModTime().Add(time.Second)},
	} {
		t.Run(changed.name, func(t *testing.T) {
			if err := os.WriteFile(pinned, []byte(changed.contents), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(pinned, changed.mtime, changed.mtime); err != nil {
				t.Fatal(err)
			}
			copyPath, err := coreForLaunch(projectID, pinned)
			if err != nil {
				t.Fatal(err)
			}
			if data, err := os.ReadFile(copyPath); err != nil || string(data) != changed.contents {
				t.Fatalf("launch copy = %q, %v", data, err)
			}
		})
	}
}
