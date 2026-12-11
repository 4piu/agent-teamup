//go:build !windows

package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/4piu/agent-teamup/internal/project"
)

func TestInitReusesReadableProjectBinding(t *testing.T) {
	selected, err := project.Init(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(selected.Root)
	modes := map[string]os.FileMode{filepath.Dir(selected.BindingPath): 0o755, selected.BindingPath: 0o644}
	for path, mode := range modes {
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}
	if err := run([]string{"init"}); err != nil {
		t.Fatal(err)
	}
	binding, err := project.ReadBinding(selected.BindingPath)
	if err != nil || binding != selected.Binding {
		t.Fatalf("binding after init = %+v, %v", binding, err)
	}
	for path, mode := range modes {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != mode {
			t.Errorf("init changed %s: %v, %v", path, info, err)
		}
	}
}
