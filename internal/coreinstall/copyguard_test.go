//go:build linux

package coreinstall

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"context"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/project"
)

func TestCopyguardQuiescenceForeignLiveDescriptor(t *testing.T) {
	root := t.TempDir()
	selected, err := project.Init(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	paths, err := localruntime.ResolvePaths(root, selected.Binding.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	foreign := t.TempDir()
	descriptor, err := localruntime.NewDescriptor(foreign, paths.ProjectID, paths.SocketPath, localruntime.StateReady)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(descriptor)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.DescriptorPath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	err = checkServerInstallation(paths.DescriptorPath, false)
	want := "Another copy of this room is running from " + foreign + ". Stop it there with teamup stop before using this copy."
	if err == nil || err.Error() != want {
		t.Fatalf("quiescence=%v, want %s", err, want)
	}
	if filepath.Dir(filepath.Dir(filepath.Dir(paths.DescriptorPath))) != root {
		t.Fatal("unexpected layout")
	}
}
