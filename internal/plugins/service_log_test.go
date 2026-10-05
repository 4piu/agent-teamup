//go:build linux

package plugins

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func serviceLogFixture(t *testing.T, secret string) *serviceLog {
	t.Helper()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".teamup"), 0o700); err != nil {
		t.Fatal(err)
	}
	log, err := openServiceLog(root, "teamup.fixture", secret)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = log.Close() })
	return log
}

func TestServiceLogRetainsBoundedRecentStderrAcrossGenerations(t *testing.T) {
	log := serviceLogFixture(t, "private-handle")
	if n, err := log.Write([]byte(strings.Repeat("x", 3*serviceLogBytes) + "recent diagnostic\n")); err != nil || n != 3*serviceLogBytes+len("recent diagnostic\n") {
		t.Fatalf("write=%d %v", n, err)
	}
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}
	root := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(log.path))))
	next, err := openServiceLog(root, "teamup.fixture", "next-handle")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := next.Write([]byte("next generation\n")); err != nil {
		t.Fatal(err)
	}
	if err := next.Close(); err != nil {
		t.Fatal(err)
	}
	current, err := os.ReadFile(log.path)
	if err != nil || !strings.Contains(string(current), "recent diagnostic\nnext generation\n") {
		t.Fatalf("recent generations=%q %v", current, err)
	}
	for _, path := range []string{log.path, log.path + ".1"} {
		info, err := os.Stat(path)
		if err != nil || info.Size() > serviceLogBytes || info.Mode().Perm() != 0o600 {
			t.Fatalf("log bound/mode %s: %v %v", path, info, err)
		}
	}
	for _, directory := range []string{filepath.Dir(log.path), filepath.Dir(filepath.Dir(log.path))} {
		info, err := os.Stat(directory)
		if err != nil || info.Mode().Perm() != 0o700 {
			t.Fatalf("private directory: %v %v", info, err)
		}
	}
}

func TestServiceLogRedactsBootstrapHandleAcrossChunksAndRotation(t *testing.T) {
	secret := "srv-private-fixture-session-handle"
	for split := 1; split < len(secret); split++ {
		log := serviceLogFixture(t, secret)
		for _, value := range []string{strings.Repeat("x", serviceLogBytes-4), secret[:split], secret[split:], " after\n", secret[:split]} {
			if _, err := log.Write([]byte(value)); err != nil {
				t.Fatal(err)
			}
		}
		if err := log.Close(); err != nil {
			t.Fatal(err)
		}
		var combined string
		for _, path := range []string{log.path + ".1", log.path} {
			value, err := os.ReadFile(path)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			combined += string(value)
		}
		if strings.Contains(combined, secret) || !strings.HasSuffix(combined, "[redacted] after\n[redacted]") {
			t.Fatalf("split %d leaked or lost redaction; suffix=%q", split, combined[max(0, len(combined)-100):])
		}
		if _, err := log.Write([]byte("closed")); !errors.Is(err, os.ErrClosed) {
			t.Fatalf("closed write=%v", err)
		}
	}
}

func TestServiceLogRejectsUnsafeExistingPaths(t *testing.T) {
	for _, name := range []string{"current symlink", "rotated symlink", "public file", "directory", "oversized"} {
		t.Run(name, func(t *testing.T) {
			log := serviceLogFixture(t, "handle")
			if err := log.Close(); err != nil {
				t.Fatal(err)
			}
			path := log.path
			if name == "rotated symlink" {
				path += ".1"
			} else if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			switch name {
			case "current symlink", "rotated symlink":
				if err := os.Symlink(filepath.Join(t.TempDir(), "foreign"), path); err != nil {
					t.Fatal(err)
				}
			case "public file":
				if err := os.WriteFile(path, nil, 0o644); err != nil {
					t.Fatal(err)
				}
			case "directory":
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
			case "oversized":
				if err := os.WriteFile(path, []byte(strings.Repeat("x", serviceLogBytes+1)), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			root := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(log.path))))
			if next, err := openServiceLog(root, "teamup.fixture", "handle"); err == nil {
				_ = next.Close()
				t.Fatal("accepted unsafe log path")
			}
		})
	}
}

func TestHostCapturesStderrAndClosesWriterBeforeRestartAfterPipeDrain(t *testing.T) {
	fixture, host, paths := newHostFixture(t, false, false)
	executable := filepath.Join(filepath.Dir(fixture.manifest), "fixture-service")
	script := `#!/bin/sh
cat <&3 > "$1"
if [ -f "$4" ]; then
  printf 'successor diagnostic\n' >&2
  printf 'started\n' >> "$4"
  trap 'exit 0' TERM
  while :; do sleep 1; done
fi
printf 'startup diagnostic\n' >&2
printf 'started\n' >> "$4"
# The descendant holds stderr open after the direct child exits. Keep it
# short and let it terminate naturally; it never touches the live room.
sleep 0.5 >&2 &
exit 0
`
	if err := os.WriteFile(executable, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	selectTestBundle(t, fixture.registry, fixture.manifest)
	// Allow inspection during drain even under race instrumentation.
	host.stopGrace = 150 * time.Millisecond
	started, err := host.Start(context.Background(), fixture.actor, projectRepositoryPluginID)
	if err != nil {
		t.Fatal(err)
	}
	_ = waitReadFile(t, paths.starts)
	host.mu.Lock()
	old := host.processes[projectRepositoryPluginID]
	if old != nil {
		old.stopReason = "operator_restart"
	}
	host.mu.Unlock()
	if old == nil {
		t.Fatal("child exited before bounded drain could be inspected")
	}
	before := time.Now()
	next, err := host.Restart(context.Background(), fixture.actor, projectRepositoryPluginID)
	if err != nil || next.Generation <= started.Generation || time.Since(before) > time.Second {
		t.Fatalf("restart=%+v %v duration=%v", next, err, time.Since(before))
	}
	old.diagnostics.mu.Lock()
	closed := old.diagnostics.closed
	old.diagnostics.mu.Unlock()
	if !closed {
		t.Fatal("successor opened log before old writer closed")
	}
	deadline := time.Now().Add(time.Second)
	for {
		value, err := os.ReadFile(old.diagnostics.path)
		if err == nil && strings.Contains(string(value), "successor diagnostic") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("successor did not publish stderr: %q %v", value, err)
		}
		time.Sleep(time.Millisecond)
	}
	if _, err := host.Stop(context.Background(), fixture.actor, projectRepositoryPluginID); err != nil {
		t.Fatal(err)
	}
	value, err := os.ReadFile(old.diagnostics.path)
	if err != nil || !strings.Contains(string(value), "startup diagnostic") || !strings.Contains(string(value), "successor diagnostic") {
		t.Fatalf("stderr generations=%q %v", value, err)
	}
}

func TestHostLogSetupFailureIsVisibleWithoutLaunching(t *testing.T) {
	fixture, host, _ := newHostFixture(t, false, false)
	directory := filepath.Join(fixture.registry.root, ".teamup", "logs", "plugins")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(t.TempDir(), "foreign"), filepath.Join(directory, projectRepositoryPluginID+".stderr.log")); err != nil {
		t.Fatal(err)
	}
	called := false
	original := host.startCommand
	host.startCommand = func(command *exec.Cmd) error {
		called = true
		return original(command)
	}
	if _, err := host.Start(context.Background(), fixture.actor, projectRepositoryPluginID); err == nil || !strings.Contains(err.Error(), "prepare plugin stderr log") {
		t.Fatalf("log setup failure lost: %v", err)
	}
	if called || len(host.processes) != 0 {
		t.Fatal("unsafe log caused a native service launch")
	}
}
