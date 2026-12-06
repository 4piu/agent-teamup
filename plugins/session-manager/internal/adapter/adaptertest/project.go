// Package adaptertest prepares project fixtures for model-free adapter tests.
package adaptertest

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

// Project provides the verified core copy that managed launches need on Windows.
func Project(t *testing.T, root string) string {
	t.Helper()
	if runtime.GOOS != "windows" {
		return root
	}
	testCore.Do(func() {
		_, source, _, ok := runtime.Caller(0)
		if !ok {
			testCore.err = fmt.Errorf("cannot locate Windows test core source")
			return
		}
		exe := filepath.Join(t.TempDir(), "teamup-core.exe")
		command := exec.Command("go", "build", "-o", exe, ".")
		command.Dir = filepath.Join(filepath.Dir(source), "testcore")
		if output, err := command.CombinedOutput(); err != nil {
			testCore.err = fmt.Errorf("build Windows test core: %w: %s", err, output)
			return
		}
		testCore.contents, testCore.err = os.ReadFile(exe)
	})
	if testCore.err != nil {
		t.Fatal(testCore.err)
	}
	return ProjectWithCore(t, root, testCore.contents)
}

var testCore struct {
	sync.Once
	contents []byte
	err      error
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
