package logrotate

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/4piu/agent-teamup/internal/project"
)

func TestWindowsLogLineClosesHandleAndDoesNotRecreateState(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(root, ".teamup")
	if err := project.MakePrivateDirectory(state); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(state, "logs", "connectors", "test.log")
	writer := New(logPath, nil, nil)
	t.Cleanup(func() { _ = writer.Close() })
	if _, err := writer.Write([]byte("first line\n")); err != nil {
		t.Fatal(err)
	}
	if writer.file != nil {
		t.Fatal("writer retained a file handle between lines")
	}
	if data, err := os.ReadFile(logPath); err != nil || string(data) != "first line\n" {
		t.Fatalf("log = %q, %v", data, err)
	}
	if err := os.Rename(state, filepath.Join(root, "moved")); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("late line\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(state); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf(".teamup was recreated: %v", err)
	}
}
