package localroom

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/4piu/agent-teamup/internal/project"
)

// A discovery start inside the project finds the project's root, as connect
// does; the attachment directory is never placed under the start itself.
func TestAttachmentsDirDiscoversProjectFromAStartInside(t *testing.T) {
	root := t.TempDir()
	if _, err := project.Init(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(root, "sub", "dir")
	if err := os.MkdirAll(inside, 0o700); err != nil {
		t.Fatal(err)
	}
	room := &Room{options: Options{ProjectRoot: inside}}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := room.attachmentsDir(context.Background()), filepath.Join(resolved, ".teamup", "data", "attachments"); got != want {
		t.Fatalf("attachments dir = %q, want %q", got, want)
	}
}
