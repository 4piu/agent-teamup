//go:build unix

package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestVersionCommandDistinguishesMissingFromNonExecutable(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	args := []string{"version-test-app", "--version"}
	if _, err := readVersion(args, runVersionCommand); !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("missing executable: %v", err)
	}
	if err := os.WriteFile(filepath.Join(bin, args[0]), []byte("#!/bin/sh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readVersion(args, runVersionCommand); err == nil || errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("non-executable app treated as missing or readable: %v", err)
	}
}

func TestVersionCommandTimeoutStopsWrapperChild(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	_, _ = runVersionCommand(ctx, []string{"/bin/sh", "-c", `sleep 60 & printf '%s\n' "$!" > "$1"; wait`, "version-test-app", pidFile})
	if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("wrapper returned before the deadline: %v", ctx.Err())
	}
	assertVersionChildStopped(t, pidFile)
}

func TestVersionCommandDrainTimeoutStopsWrapperChild(t *testing.T) {
	for _, status := range []string{"0", "7"} {
		t.Run("exit-"+status, func(t *testing.T) {
			pidFile := filepath.Join(t.TempDir(), "child.pid")
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			start := time.Now()
			_, err := runVersionCommand(ctx, []string{"/bin/sh", "-c", `sleep 60 & printf '%s\n' "$!" > "$1"; printf '1.2.3\n'; exit "$2"`, "version-test-app", pidFile, status})
			elapsed := time.Since(start)
			assertVersionChildStopped(t, pidFile)
			if !errors.Is(err, exec.ErrWaitDelay) || elapsed >= 2*time.Second {
				t.Fatalf("wrapper output drain returned %v after %s", err, elapsed)
			}
			var exitErr *exec.ExitError
			if status != "0" && (!errors.As(err, &exitErr) || exitErr.ExitCode() != 7) {
				t.Fatalf("wrapper exit status lost: %v", err)
			}
		})
	}
}

func assertVersionChildStopped(t *testing.T, pidFile string) {
	t.Helper()
	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 1 {
		t.Fatalf("invalid child PID %q", data)
	}
	// A dead descendant can briefly remain as a zombie until its new parent reaps it.
	deadline := time.Now().Add(time.Second)
	for {
		output, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
		switch {
		case err == nil && strings.HasPrefix(strings.TrimSpace(string(output)), "Z"):
			return
		case err != nil && len(output) == 0:
			var exit *exec.ExitError
			if errors.As(err, &exit) && exit.ExitCode() == 1 && len(exit.Stderr) == 0 {
				return
			}
			t.Fatalf("inspect wrapper child %d: %v", pid, err)
		case time.Now().After(deadline):
			process, err := os.FindProcess(pid)
			if err == nil {
				err = process.Kill()
			}
			t.Fatalf("wrapper child PID %d survived timeout (%s); cleanup: %v", pid, strings.TrimSpace(string(output)), err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
