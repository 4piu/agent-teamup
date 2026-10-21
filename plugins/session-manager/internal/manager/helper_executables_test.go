package manager

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
)

func TestHelperExecutablesAreTheManagerAndTheProjectCore(t *testing.T) {
	workspace, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	core := filepath.Join(workspace, projectCoreRelativePath)
	if err := os.MkdirAll(filepath.Dir(core), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(core, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	own, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	own, _ = filepath.EvalSymlinks(own)
	got := HelperExecutables(config.Document{Workspace: workspace, Profiles: map[string]config.Profile{"a": {}, "b": {TeamupBinary: core}}})
	if len(got) != 2 || got[0] != own || got[1] != core {
		t.Fatalf("helper executables = %v, want [%s %s]", got, own, core)
	}
}
