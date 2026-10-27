//go:build linux

package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/configprovider"
)

// A new room gets the built-in room instructions as a file, once. They no
// longer tell agents to acknowledge messages. A room that is re-initialized
// keeps whatever the user did with the file, including deleting it.
func TestInitWritesTheBuiltInRoomInstructionsOnce(t *testing.T) {
	root := t.TempDir()
	created, err := Init(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, ".teamup", "config", "instructions", "room.md")
	data, err := os.ReadFile(file)
	if err != nil || string(data) != configprovider.BuiltInRoomInstructions {
		t.Fatalf("room.md = %q, %v", data, err)
	}
	if strings.Contains(strings.ToLower(string(data)), "acknowledge") {
		t.Fatalf("the built-in text still mentions acknowledgments:\n%s", data)
	}
	for path, mode := range map[string]os.FileMode{file: 0o600, filepath.Dir(file): 0o700, filepath.Dir(filepath.Dir(file)): 0o700} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != mode {
			t.Fatalf("%s mode = %v, %v", path, info, err)
		}
	}
	if err := os.WriteFile(file, []byte("my rules"), 0o600); err != nil {
		t.Fatal(err)
	}
	if again, err := Init(context.Background(), root); err != nil || again.Binding.ProjectID != created.Binding.ProjectID {
		t.Fatalf("re-init: %v", err)
	}
	if data, _ := os.ReadFile(file); string(data) != "my rules" {
		t.Fatalf("re-init overwrote the user's file: %q", data)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if _, err := Init(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(file); !os.IsNotExist(err) {
		t.Fatalf("re-init brought a deleted file back: %v", err)
	}
}

// Starting the server never creates the file: a missing file means no
// instructions.
func TestOpeningTheConfigurationNeverCreatesRoomInstructions(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "config")
	if _, problems := configprovider.Open(folder, configprovider.Options{}); len(problems) != 0 {
		t.Fatal(problems)
	}
	if _, err := os.Lstat(filepath.Join(folder, "instructions")); !os.IsNotExist(err) {
		t.Fatalf("opening created instructions: %v", err)
	}
}
