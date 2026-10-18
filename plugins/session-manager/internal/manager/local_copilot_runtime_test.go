package manager

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
)

func TestCopilotArgumentsPinManagedACPControls(t *testing.T) {
	profile := config.Profile{
		Adapter: config.CopilotAdapterID, SupportedVersion: config.CopilotPinnedVersion,
		Workspace: "/tmp/work", Model: "auto", ReasoningEffort: "low",
		Sandbox: "danger-full-access", ApprovalPolicy: "never",
	}
	arguments, err := copilotArguments(profile)
	if err != nil {
		t.Fatal(err)
	}
	for _, required := range []string{"--acp", "--allow-all", "--model", "auto", "--reasoning-effort", "low", "--disable-builtin-mcps", "--no-experimental", "--no-custom-instructions", "--no-auto-update", "-C", "/tmp/work"} {
		if !slices.Contains(arguments, required) {
			t.Fatalf("arguments omit %q: %v", required, arguments)
		}
	}
}

func TestCopilotArgumentsAllowNativeDefaultWithoutInventedFlags(t *testing.T) {
	profile := config.Profile{
		Adapter: config.CopilotAdapterID, SupportedVersion: config.CopilotPinnedVersion,
		Workspace: "/tmp/work", Sandbox: "danger-full-access", ApprovalPolicy: "never",
	}
	arguments, err := copilotArguments(profile)
	if err != nil || slices.Contains(arguments, "--model") || slices.Contains(arguments, "--reasoning-effort") {
		t.Fatalf("native-default Copilot arguments=%v err=%v", arguments, err)
	}
}

func TestCopilotArgumentsRejectIncompleteOrNarrowProfile(t *testing.T) {
	valid := config.Profile{
		Adapter: config.CopilotAdapterID, SupportedVersion: config.CopilotPinnedVersion,
		Workspace: "/tmp/work", Model: "auto", ReasoningEffort: "low",
		Sandbox: "danger-full-access", ApprovalPolicy: "never",
	}
	for name, mutate := range map[string]func(*config.Profile){
		"adapter":  func(value *config.Profile) { value.Adapter = config.CodexAdapterID },
		"model":    func(value *config.Profile) { value.Model = "" },
		"effort":   func(value *config.Profile) { value.ReasoningEffort = "" },
		"sandbox":  func(value *config.Profile) { value.Sandbox = "read-only" },
		"approval": func(value *config.Profile) { value.ApprovalPolicy = "on-request" },
	} {
		t.Run(name, func(t *testing.T) {
			profile := valid
			mutate(&profile)
			if _, err := copilotArguments(profile); err == nil {
				t.Fatal("invalid profile accepted")
			}
		})
	}
}

func TestLocalCopilotPrepareObservesExactResolvedBinaryVersion(t *testing.T) {
	directory := t.TempDir()
	copilot := filepath.Join(directory, "copilot")
	teamup := filepath.Join(directory, "teamup")
	if err := os.WriteFile(copilot, []byte("#!/bin/sh\nprintf 'GitHub Copilot CLI 1.2.3.\\n'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(teamup, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	prepared, err := NewLocalCopilotRuntime(nil).PrepareContext(context.Background(), config.Profile{Adapter: config.CopilotAdapterID, CopilotBinary: copilot, TeamupBinary: teamup})
	if err != nil || prepared.SupportedVersion != "1.2.3" || prepared.CopilotBinary != copilot {
		t.Fatalf("prepared=%+v err=%v", prepared, err)
	}
}

func TestPrepareVersionObservationHonorsCallerDeadlineAndKillsGroup(t *testing.T) {
	directory := t.TempDir()
	pidFile := filepath.Join(directory, "child.pid")
	copilot := filepath.Join(directory, "copilot")
	teamup := filepath.Join(directory, "teamup")
	script := "#!/bin/sh\nsleep 30 &\necho $! > " + pidFile + "\nwait\n"
	if err := os.WriteFile(copilot, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(teamup, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	started := time.Now()
	prepared, err := NewLocalCopilotRuntime(nil).PrepareContext(ctx, config.Profile{Adapter: config.CopilotAdapterID, CopilotBinary: copilot, TeamupBinary: teamup})
	if err != nil || time.Since(started) > time.Second || prepared.SupportedVersion != "" {
		t.Fatalf("prepared=%+v err=%v elapsed=%v", prepared, err, time.Since(started))
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for syscall.Kill(pid, 0) == nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if syscall.Kill(pid, 0) == nil {
		t.Fatalf("version child %d survived caller deadline", pid)
	}
}
