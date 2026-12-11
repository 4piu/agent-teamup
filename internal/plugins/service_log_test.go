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

func serviceLogFixture(t *testing.T) *serviceLog {
	t.Helper()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".teamup"), 0o700); err != nil {
		t.Fatal(err)
	}
	log, err := openServiceLog(root, "teamup.fixture")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = log.Close() })
	return log
}

func TestServiceLogRetainsBoundedRecentStderrAcrossGenerations(t *testing.T) {
	log := serviceLogFixture(t)
	if n, err := log.Write([]byte(strings.Repeat("x", 3*serviceLogBytes))); err != nil || n != 3*serviceLogBytes {
		t.Fatalf("write=%d %v", n, err)
	}
	for _, suffix := range []string{"", ".1"} {
		info, err := os.Stat(log.path + suffix)
		if err != nil || info.Size() > serviceLogBytes {
			t.Fatalf("unbounded no-newline stderr: %v %v", info, err)
		}
	}
	if _, err := log.Write([]byte("recent diagnostic\n")); err != nil {
		t.Fatal(err)
	}
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}
	root := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(log.path))))
	next, err := openServiceLog(root, "teamup.fixture")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := next.Write([]byte("next generation\n")); err != nil {
		t.Fatal(err)
	}
	if err := next.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := next.Write([]byte("closed")); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("closed write=%v", err)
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

func TestServiceLogAcceptsExistingReadableFiles(t *testing.T) {
	for _, name := range []string{"current symlink", "rotated symlink", "public file", "directory"} {
		t.Run(name, func(t *testing.T) {
			log := serviceLogFixture(t)
			if err := log.Close(); err != nil {
				t.Fatal(err)
			}
			path := log.path
			if name == "rotated symlink" {
				path += ".1"
			} else if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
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
				if err := os.Chmod(path, 0644); err != nil {
					t.Fatal(err)
				}
			case "directory":
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			root := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(log.path))))
			next, err := openServiceLog(root, "teamup.fixture")
			if name == "directory" {
				if err == nil {
					next.Close()
					t.Fatal("accepted directory as log")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := next.Close(); err != nil {
				t.Fatal(err)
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
	if err != nil || next.SessionID == started.SessionID || time.Since(before) > time.Second {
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

func TestHostLogSetupFailureDoesNotStopWork(t *testing.T) {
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
	if _, err := host.Start(context.Background(), fixture.actor, projectRepositoryPluginID); err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("log setup failure stopped plugin work")
	}
	if _, err := host.Stop(context.Background(), fixture.actor, projectRepositoryPluginID); err != nil {
		t.Fatal(err)
	}
}
