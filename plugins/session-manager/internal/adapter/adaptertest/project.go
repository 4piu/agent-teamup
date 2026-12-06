// Package adaptertest prepares project fixtures for model-free adapter tests.
package adaptertest

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

// Project provides the verified core copy that managed launches need on Windows.
func Project(t *testing.T, root string) string {
	t.Helper()
	return ProjectWithCore(t, root, []byte("model-free fixture core"))
}

// ProjectWithCore pins an executable for tests which start a managed connector.
func ProjectWithCore(t *testing.T, root string, contents []byte) string {
	t.Helper()
	if runtime.GOOS != "windows" {
		return root
	}
	if !filepath.IsAbs(root) {
		root = t.TempDir()
	}
	t.Setenv("LOCALAPPDATA", t.TempDir())
	selected, err := project.Init(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	pinned := filepath.Join(selected.Root, ".teamup", "programs", "core", "teamup-core.exe")
	if err := os.MkdirAll(filepath.Dir(pinned), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pinned, contents, 0600); err != nil {
		t.Fatal(err)
	}
	digest, err := toolchain.SHA256File(pinned)
	if err != nil {
		t.Fatal(err)
	}
	doc := toolchain.Document{FormatVersion: toolchain.FormatVersion, Platform: toolchain.Platform, Core: toolchain.Core{
		Source: "local", SourceRef: pinned, Version: "test", Commit: "test", BuildTime: "test", ExecutableSHA256: digest,
	}}
	if err := toolchain.Create(selected.Root, doc); err != nil {
		t.Fatal(err)
	}
	return selected.Root
}
