//go:build linux

package runtime

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/4piu/agent-teamup/internal/httpapi"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/project"
)

func TestConfigureAgentAdapterIsExactAndIdempotent(t *testing.T) {
	root := t.TempDir()
	configureRuntimeTestEnvironment(t, root)
	initialized, err := project.Init(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	permission := httpapi.AgentAdapterPermission{
		AdapterID: "teamup.codex", AdapterVersion: "1", SubjectNamespace: "codex/thread-v1",
	}
	added, err := ConfigureAgentAdapter(context.Background(), root, permission, true)
	if err != nil || !added.Changed || added.RestartRequired || added.ProjectID != initialized.Binding.ProjectID {
		t.Fatalf("add result = %+v, err %v", added, err)
	}
	again, err := ConfigureAgentAdapter(context.Background(), root, permission, true)
	if err != nil || again.Changed {
		t.Fatalf("second add result = %+v, err %v", again, err)
	}
	paths, err := localruntime.ResolvePaths(initialized.Root, initialized.Binding.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	config, err := readConfig(filepath.Join(paths.ConfigDir, "config.json"))
	if err != nil || len(config.AgentAdapters) != 1 || config.AgentAdapters[0] != permission {
		t.Fatalf("config = %+v, err %v", config, err)
	}
	removed, err := ConfigureAgentAdapter(context.Background(), root, permission, false)
	if err != nil || !removed.Changed || removed.RestartRequired {
		t.Fatalf("remove result = %+v, err %v", removed, err)
	}
	missing, err := ConfigureAgentAdapter(context.Background(), root, permission, false)
	if err != nil || missing.Changed {
		t.Fatalf("second remove result = %+v, err %v", missing, err)
	}
}

func configureRuntimeTestEnvironment(t *testing.T, root string) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "xdg-config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(root, "xdg-data"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "xdg-state"))
	runtimeDirectory, err := os.MkdirTemp("/tmp", "tu-adapters-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(runtimeDirectory) })
	t.Setenv("XDG_RUNTIME_DIR", runtimeDirectory)
}
