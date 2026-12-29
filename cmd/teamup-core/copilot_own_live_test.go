//go:build linux

package main

import (
	"bytes"
	"context"
	_ "embed"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

//go:embed testdata/copilot-own-live.mjs
var liveCopilotScript []byte

func TestLiveCopilotOwnRoundTripAndResume(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_COPILOT_OWN_LIVE") != "1" {
		t.Skip("set TEAMUP_RUN_COPILOT_OWN_LIVE=1 to run the authenticated Copilot connector smoke")
	}
	copilot, err := exec.LookPath("copilot")
	if err != nil {
		t.Fatal(err)
	}
	versionOutput, err := exec.Command(copilot, "--version").Output()
	if err != nil {
		t.Fatalf("read installed Copilot version: %v", err)
	}
	version := regexp.MustCompile(`(?m)^GitHub Copilot CLI ([0-9]+\.[0-9]+\.[0-9]+)\.?[ \t]*$`).FindSubmatch(versionOutput)
	if version == nil {
		t.Fatalf("unrecognized Copilot version output: %q", versionOutput)
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	arch := map[string]string{"amd64": "x64", "arm64": "arm64"}[runtime.GOARCH]
	if arch == "" {
		t.Fatalf("no native Copilot SDK path for %s", runtime.GOARCH)
	}
	sdk := filepath.Join(cache, "copilot", "pkg", "linux-"+arch, string(version[1]), "copilot-sdk", "index.js")
	if _, err := os.Stat(sdk); err != nil {
		t.Fatalf("installed Copilot SDK: %v", err)
	}

	// Capture the native sign-in environment before the room harness
	// replaces its home and XDG directories. Ignore inherited token overrides.
	var nativeEnv []string
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, "TEAMUP_") || strings.HasPrefix(key, "COPILOT_") ||
			key == "GH_TOKEN" || key == "GITHUB_TOKEN" || key == "PWD" || key == "TMPDIR" {
			continue
		}
		nativeEnv = append(nativeEnv, entry)
	}
	preflight, err := os.MkdirTemp("", "tu-copilot-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(preflight); err != nil {
			t.Errorf("remove Copilot preflight scratch: %v", err)
		}
	})
	t.Logf("installed Copilot %s; preflight scratch %s", version[1], preflight)
	runCopilotOwnDriver(t, preflight, 30*time.Second, nativeEnv, copilot, sdk, "", preflight)

	room := newRuntimeHarness(t)
	project := room.newProject(t, "copilot-own")
	room.mustRun(t, project, "connector", "copilot", "install")
	var roomPID int
	t.Cleanup(func() {
		if output, err := room.run(project, nil, "stop", "--force"); err != nil {
			t.Errorf("stop scratch room: %v\n%s", err, output)
			return
		}
		if roomPID != 0 && syscall.Kill(roomPID, 0) == nil {
			t.Errorf("scratch room PID %d still exists after stop", roomPID)
			return
		}
		t.Logf("scratch room PID %d stopped", roomPID)
	})
	room.mustRun(t, project, "start")
	roomPID = statusPID(t, room.mustRun(t, project, "status"))
	t.Logf("scratch room=%s pid=%d", project, roomPID)
	runCopilotOwnDriver(t, project, 3*time.Minute, nativeEnv, copilot, sdk, room.projectBinary(project), room.root)
}

func runCopilotOwnDriver(t *testing.T, workingDir string, timeout time.Duration, env []string, copilot, sdk, core, scratch string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "--input-type=module", "-", copilot, sdk, core, scratch)
	cmd.Stdin = bytes.NewReader(liveCopilotScript)
	cmd.Dir = workingDir
	cmd.Env = append(append([]string(nil), env...), "PWD="+workingDir, "TMPDIR="+scratch)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = 10 * time.Second
	output, err := cmd.CombinedOutput()
	if cmd.Process != nil {
		t.Logf("native SDK driver PID %d exited", cmd.Process.Pid)
	}
	t.Logf("Copilot native evidence:\n%s", output)
	if err != nil {
		t.Fatalf("Copilot connector smoke: %v", err)
	}
}
