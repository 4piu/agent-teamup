package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWindowsConnectorReachesProjectDispatch(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const marker = "TEAMUP_TEST_CONNECTOR_DISPATCH"
	if name := os.Getenv(marker); name != "" {
		os.Exit(runCommand(strings.Fields(name)))
	}
	for _, args := range []string{"connector", "connector claude install", "connector codex mcp", "connector copilot hook"} {
		t.Run(args, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), executable, "-test.run=^TestWindowsConnectorReachesProjectDispatch$")
			cmd.Dir = t.TempDir()
			cmd.Env = append(os.Environ(), marker+"="+args)
			out, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 4 || !strings.Contains(string(out), "teamup: project core is unavailable: project: no binding found") {
				t.Fatalf("%q returned %v, output %q", args, err, out)
			}
		})
	}
}

func TestWindowsReplaceRunningLauncher(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const marker = "TEAMUP_TEST_RUNNING_LAUNCHER"
	if ready := os.Getenv(marker); ready != "" {
		if err := os.WriteFile(ready, nil, 0600); err != nil {
			t.Fatal(err)
		}
		time.Sleep(30 * time.Second)
		return
	}
	root := t.TempDir()
	target, staged := filepath.Join(root, "teamup.exe"), filepath.Join(root, "replacement.exe")
	original, err := os.ReadFile(executable)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, original, 0600); err != nil {
		t.Fatal(err)
	}
	replacement := []byte("replacement bytes")
	if err := os.WriteFile(staged, replacement, 0600); err != nil {
		t.Fatal(err)
	}
	ready := filepath.Join(root, "ready")
	child := exec.CommandContext(t.Context(), target, "-test.run=^TestWindowsReplaceRunningLauncher$")
	child.Env = append(os.Environ(), marker+"="+ready)
	child.Stderr = os.Stderr
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = child.Process.Kill(); _ = child.Wait() })
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("old launcher did not start")
		}
	}
	if err := publishLauncher(staged, target); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(target)
	if err != nil || string(data) != string(replacement) {
		t.Fatalf("new launcher has %q, %v", data, err)
	}
	old, err := os.Stat(filepath.Join(root, "teamup.old.exe"))
	if err != nil || old.Size() != int64(len(original)) {
		t.Fatalf("old launcher was not retained: %v, %v", old, err)
	}
}
