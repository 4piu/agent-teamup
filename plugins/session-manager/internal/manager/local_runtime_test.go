package manager

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
)

func TestLocalRuntimePinsResolvedExecutablesInPreparedProfile(t *testing.T) {
	directory := t.TempDir()
	managerExecutable := executableFixture(t, directory, "manager")
	codexExecutable := executableFixture(t, directory, "codex")
	teamupExecutable := executableFixture(t, directory, "teamup")
	runtime, err := NewLocalCodexRuntime(managerExecutable, []string{"PATH=" + directory})
	if err != nil {
		t.Fatal(err)
	}
	profile, err := runtime.Prepare(config.Profile{CodexBinary: codexExecutable, TeamupBinary: teamupExecutable})
	if err != nil {
		t.Fatal(err)
	}
	if profile.CodexBinary != codexExecutable || profile.TeamupBinary != teamupExecutable {
		t.Fatalf("prepared profile=%+v", profile)
	}
}

func TestLocalRuntimeRejectsMissingOrNonExecutableFiles(t *testing.T) {
	directory := t.TempDir()
	managerExecutable := executableFixture(t, directory, "manager")
	runtime, err := NewLocalCodexRuntime(managerExecutable, nil)
	if err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(directory, "plain")
	if err = os.WriteFile(plain, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, profile := range []config.Profile{
		{CodexBinary: filepath.Join(directory, "missing"), TeamupBinary: managerExecutable},
		{CodexBinary: plain, TeamupBinary: managerExecutable},
		{CodexBinary: managerExecutable, TeamupBinary: plain},
	} {
		if _, err = runtime.Prepare(profile); err == nil {
			t.Fatalf("invalid executables accepted: %+v", profile)
		}
	}
}

func TestLocalRuntimeOwnsShortPrivateLifecycleDirectory(t *testing.T) {
	directory := t.TempDir()
	runtime, err := NewLocalCodexRuntime(executableFixture(t, directory, "manager"), nil)
	if err != nil {
		t.Fatal(err)
	}
	lifecycle, cleanup, err := runtime.ListenLifecycle(testBinding)
	if err != nil {
		t.Fatal(err)
	}
	parent := filepath.Dir(lifecycle.Path())
	info, err := os.Stat(parent)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o700 || len(lifecycle.Path()) > 100 {
		t.Fatalf("lifecycle path=%q mode=%v", lifecycle.Path(), info.Mode().Perm())
	}
	if err = lifecycle.Close(); err != nil {
		t.Fatal(err)
	}
	if err = cleanup(); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(parent); !os.IsNotExist(err) {
		t.Fatalf("runtime directory remains: %v", err)
	}
}

func executableFixture(t *testing.T, directory, name string) string {
	t.Helper()
	path := filepath.Join(directory, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}
