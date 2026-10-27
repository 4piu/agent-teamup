package manager

import (
	"bytes"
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
	if err := os.WriteFile(codexExecutable, []byte("#!/bin/sh\nprintf 'codex-cli 9.8.7\\n'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	runtime, err := NewLocalCodexRuntime(managerExecutable, []string{"PATH=" + directory})
	if err != nil {
		t.Fatal(err)
	}
	profile, err := runtime.PrepareContext(context.Background(), config.Profile{CodexBinary: codexExecutable, TeamupBinary: teamupExecutable})
	if err != nil {
		t.Fatal(err)
	}
	if profile.CodexBinary != codexExecutable || profile.TeamupBinary != teamupExecutable || profile.SupportedVersion != "9.8.7" {
		t.Fatalf("prepared profile=%+v", profile)
	}
}

func TestDefaultTeamupExecutableUsesSelectedRoomCoreNotPATH(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, ".teamup", "programs", "core")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	selected := executableFixture(t, bin, "teamup-core")
	pathBin := t.TempDir()
	unrelated := executableFixture(t, pathBin, "teamup")
	for _, path := range []string{t.TempDir(), pathBin} {
		t.Setenv("PATH", path)
		resolved, err := resolveTeamupExecutable("", root)
		if err != nil || resolved != selected {
			t.Errorf("default executable=%q, %v; want selected %q", resolved, err, selected)
		}
	}
	if resolved, err := resolveTeamupExecutable(unrelated, root); err != nil || resolved != unrelated {
		t.Fatalf("explicit override=%q, %v", resolved, err)
	}
	if err := os.Remove(selected); err != nil {
		t.Fatal(err)
	}
	if resolved, err := resolveTeamupExecutable("", root); err == nil {
		t.Fatalf("missing selected core fell back to %q", resolved)
	}
	if _, err := resolveTeamupExecutable("", ""); err == nil {
		t.Fatal("default core accepted no room workdir")
	}
}

func TestProjectCoreSnapshotRebasesWithoutChangingExternalExecutable(t *testing.T) {
	base := t.TempDir()
	first := filepath.Join(base, "first")
	selected := filepath.Join(first, projectCoreRelativePath)
	if err := os.MkdirAll(filepath.Dir(selected), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(selected, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	external := executableFixture(t, base, "codex-external")
	externalTeamup := executableFixture(t, base, "teamup-external")
	snapshot, err := encodeProfileSnapshot(config.Profile{
		Adapter: config.CodexAdapterID, Workspace: first,
		CodexBinary: external, TeamupBinary: selected,
		Model: "fixture", ReasoningEffort: "low", Sandbox: "danger-full-access",
	}, "account-context")
	if err != nil {
		t.Fatal(err)
	}
	if string(snapshot) == "" || string(snapshot) == "null" ||
		containsSnapshotPath(snapshot, first) || containsSnapshotPath(snapshot, "workspace") {
		t.Fatalf("room path leaked into durable profile snapshot: %s", snapshot)
	}
	second := filepath.Join(base, "second")
	if err := os.Rename(first, second); err != nil {
		t.Fatal(err)
	}
	restored, _, err := decodeProfileSnapshot(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	restored.Workspace = second
	resolved, err := resolveTeamupExecutable(restored.TeamupBinary, restored.Workspace)
	if err != nil || resolved != filepath.Join(second, projectCoreRelativePath) {
		t.Fatalf("moved project core=%q err=%v", resolved, err)
	}
	if restored.CodexBinary != external {
		t.Fatalf("external harness executable changed: %q", restored.CodexBinary)
	}
	externalSnapshot, err := encodeProfileSnapshot(config.Profile{
		Adapter: config.CodexAdapterID, Workspace: first,
		CodexBinary: external, TeamupBinary: externalTeamup,
		Model: "fixture", ReasoningEffort: "low", Sandbox: "danger-full-access",
	}, "account-context")
	if err != nil {
		t.Fatal(err)
	}
	externalProfile, _, err := decodeProfileSnapshot(externalSnapshot)
	if err != nil || externalProfile.TeamupBinary != externalTeamup {
		t.Fatalf("explicit external Teamup executable changed: profile=%+v err=%v", externalProfile, err)
	}
	externalProfile.Workspace = second
	if resolved, err := resolveTeamupExecutable(externalProfile.TeamupBinary, second); err != nil || resolved != externalTeamup {
		t.Fatalf("external Teamup executable was rebased: %q err=%v", resolved, err)
	}
	if err := os.Remove(external); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveExecutable(restored.CodexBinary, "codex"); err == nil {
		t.Fatal("missing explicit harness executable silently fell back to PATH")
	}
	if err := os.Remove(externalTeamup); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveTeamupExecutable(externalProfile.TeamupBinary, second); err == nil {
		t.Fatal("missing explicit Teamup executable silently changed to the moved room core")
	}
}

func containsSnapshotPath(snapshot []byte, needle string) bool {
	return bytes.Contains(snapshot, []byte(needle))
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
		if _, err = runtime.PrepareContext(context.Background(), profile); err == nil {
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
	if _, err = runtime.Launch(authorizedContext(), testRegisteredBinding(runtime), profile); !errors.Is(err, launchResult) || stdioCalled != 1 || unixCalled != 0 {
		t.Fatalf("default launch err=%v stdio=%d unix=%d", err, stdioCalled, unixCalled)
	}
	profile.AllowExternalClients = true
	if _, err = runtime.Launch(authorizedContext(), testRegisteredBinding(runtime), profile); !errors.Is(err, launchResult) || stdioCalled != 1 || unixCalled != 1 {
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

type runtimeNativeController struct {
	*fakeNativeController
	observation codex.RuntimeObservation
	calls       int
}

func (c *runtimeNativeController) RuntimeObservation(_ context.Context, threadID string) (codex.RuntimeObservation, error) {
	c.calls++
	if threadID != nativeThread {
		return codex.RuntimeObservation{}, errors.New("wrong exact thread")
	}
	return c.observation.Clone(), nil
}
func TestDeferredCodexRuntimeExactControllerOwnership(t *testing.T) {
	deferred := newDeferredCodexController()
	native := &runtimeNativeController{fakeNativeController: &fakeNativeController{}, observation: codex.RuntimeObservation{Plan: &codex.RuntimePlan{Name: "pro"}}}
	if err := deferred.Bind(native, nativeThread); err != nil {
		t.Fatal(err)
	}
	got, err := deferred.RuntimeObservation(authorizedContext(), nativeThread)
	if err != nil || got.Plan == nil || got.Plan.Name != "pro" || native.calls != 1 {
		t.Fatalf("got=%+v err=%v", got, err)
	}
	if _, err := deferred.RuntimeObservation(authorizedContext(), nativeThread2); err == nil || native.calls != 1 {
		t.Fatal("wrong thread reached native runtime")
	}
	successor := &runtimeNativeController{fakeNativeController: &fakeNativeController{}}
	if err := deferred.Bind(successor, nativeThread); err == nil {
		t.Fatal("old deferred rebound")
	}
	deferred.Close()
	if _, err := deferred.RuntimeObservation(authorizedContext(), nativeThread); err == nil || native.calls != 1 {
		t.Fatal("closed acquisition reached runtime")
	}
	next := newDeferredCodexController()
	if err := next.Bind(successor, nativeThread); err != nil {
		t.Fatal(err)
	}
	got, err = next.RuntimeObservation(authorizedContext(), nativeThread)
	if err != nil || !got.Empty() || successor.calls != 1 {
		t.Fatal("successor inherited runtime")
	}
	if native.readCalls != 0 || native.steerCalls != 0 {
		t.Fatal("runtime requested native input/read")
	}
}
