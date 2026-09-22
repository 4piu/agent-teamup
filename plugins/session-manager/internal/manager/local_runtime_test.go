package manager

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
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

func TestLocalRuntimeOwnsShortPrivateControlDirectory(t *testing.T) {
	directory := t.TempDir()
	runtime, err := NewLocalCodexRuntime(executableFixture(t, directory, "manager"), nil)
	if err != nil {
		t.Fatal(err)
	}
	control, err := runtime.OpenControl(testBinding)
	if err != nil {
		t.Fatal(err)
	}
	lifecycle := control.Lifecycle()
	parent := filepath.Dir(lifecycle.Path())
	info, err := os.Stat(parent)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o700 || len(lifecycle.Path()) > 100 {
		t.Fatalf("lifecycle path=%q mode=%v", lifecycle.Path(), info.Mode().Perm())
	}
	if control.DriverPath() == "" || filepath.Dir(control.DriverPath()) != parent {
		t.Fatalf("driver path=%q lifecycle path=%q", control.DriverPath(), lifecycle.Path())
	}
	if err = control.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(parent); !os.IsNotExist(err) {
		t.Fatalf("runtime directory remains: %v", err)
	}
}

func TestLocalRuntimeSelectsAttachableCodexLauncherOnlyWhenOptedIn(t *testing.T) {
	directory := t.TempDir()
	managerExecutable := executableFixture(t, directory, "manager")
	codexExecutable := executableFixture(t, directory, "codex")
	runtime, err := NewLocalCodexRuntime(managerExecutable, []string{"PATH=" + directory})
	if err != nil {
		t.Fatal(err)
	}
	stdioCalled, unixCalled := 0, 0
	launchResult := errors.New("captured launch")
	checkOptions := func(options codex.LaunchOptions) {
		if options.Executable != codexExecutable || len(options.Args) != 1 || options.Args[0] != "app-server" ||
			options.Directory != directory || options.ExpectedVersion != config.CodexPinnedVersion ||
			options.ConnectTimeout != runtime.connectTimeout || options.CloseGrace != runtime.closeGrace {
			t.Fatalf("launch options=%+v", options)
		}
	}
	runtime.launchStdio = func(_ context.Context, options codex.LaunchOptions) (*codex.Controller, error) {
		stdioCalled++
		checkOptions(options)
		return nil, launchResult
	}
	runtime.launchUnix = func(_ context.Context, options codex.LaunchOptions) (*codex.Controller, error) {
		unixCalled++
		checkOptions(options)
		return nil, launchResult
	}
	profile := config.Profile{
		Adapter: config.CodexAdapterID, SupportedVersion: config.CodexPinnedVersion,
		Workspace: directory, CodexBinary: codexExecutable,
	}
	if _, err = runtime.Launch(context.Background(), profile); !errors.Is(err, launchResult) || stdioCalled != 1 || unixCalled != 0 {
		t.Fatalf("default launch err=%v stdio=%d unix=%d", err, stdioCalled, unixCalled)
	}
	profile.AllowExternalClients = true
	if _, err = runtime.Launch(context.Background(), profile); !errors.Is(err, launchResult) || stdioCalled != 1 || unixCalled != 1 {
		t.Fatalf("attachable launch err=%v stdio=%d unix=%d", err, stdioCalled, unixCalled)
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
