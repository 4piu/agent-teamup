//go:build linux

package localruntime

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

func TestLifecycleLockContentionAndStableInode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lifecycle.lock")
	first, err := AcquireLifecycleLock(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	assertMode(t, path, 0o600)

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	if _, err := AcquireLifecycleLock(ctx, path); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("contending lock error = %v, want deadline", err)
	}
	if err := first.Release(); err != nil {
		t.Fatal(err)
	}
	second, err := AcquireLifecycleLock(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Release()
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) {
		t.Fatal("lifecycle lock inode changed across stop/start")
	}
}

func TestConcurrentFirstLockOpenersConverge(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lifecycle.lock")
	const callers = 24
	start := make(chan struct{})
	inodes := make(chan uint64, callers)
	errorsFound := make(chan error, callers)
	for range callers {
		go func() {
			<-start
			lock, err := AcquireLifecycleLock(context.Background(), path)
			if err != nil {
				errorsFound <- err
				return
			}
			var stat syscall.Stat_t
			if err := syscall.Fstat(int(lock.file.Fd()), &stat); err != nil {
				errorsFound <- err
			} else {
				inodes <- stat.Ino
			}
			if err := lock.Release(); err != nil {
				errorsFound <- err
			}
		}()
	}
	close(start)
	var winner uint64
	for range callers {
		select {
		case inode := <-inodes:
			if winner == 0 {
				winner = inode
			}
			if inode != winner {
				t.Errorf("lock inode = %d, want %d", inode, winner)
			}
		case err := <-errorsFound:
			t.Errorf("concurrent lock: %v", err)
		}
	}
}

func TestLifecycleLockHeldAcrossReadiness(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lifecycle.lock")
	lock, err := AcquireLifecycleLock(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	acquired := make(chan struct{})
	go func() {
		waiter, waitErr := AcquireLifecycleLock(context.Background(), path)
		if waitErr == nil {
			close(acquired)
			_ = waiter.Release()
		}
	}()
	select {
	case <-acquired:
		t.Fatal("second starter acquired before readiness completed")
	case <-time.After(30 * time.Millisecond):
	}
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-acquired:
	case <-time.After(time.Second):
		t.Fatal("second starter did not acquire after release")
	}
}

func TestLifecycleLockContentionAndCrashReleaseAcrossProcesses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lifecycle.lock")
	ready := filepath.Join(t.TempDir(), "ready")
	command := exec.Command(os.Args[0], "-test.run=^TestLifecycleLockProcessHelper$")
	command.Env = append(os.Environ(),
		"TEAMUP_LOCK_HELPER=1",
		"TEAMUP_LOCK_PATH="+path,
		"TEAMUP_LOCK_READY="+ready,
	)
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if command.ProcessState == nil {
			_ = command.Process.Kill()
			_ = command.Wait()
		}
	}()
	waitForFile(t, ready)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := AcquireLifecycleLock(ctx, path); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cross-process contention = %v", err)
	}
	if err := command.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := command.Wait(); err == nil {
		t.Fatal("killed helper exited successfully")
	}

	lock, err := AcquireLifecycleLock(context.Background(), path)
	if err != nil {
		t.Fatalf("lock after crash: %v", err)
	}
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
}

func TestLifecycleLockProcessHelper(t *testing.T) {
	if os.Getenv("TEAMUP_LOCK_HELPER") != "1" {
		return
	}
	lock, err := AcquireLifecycleLock(context.Background(), os.Getenv("TEAMUP_LOCK_PATH"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	if err := os.WriteFile(os.Getenv("TEAMUP_LOCK_READY"), []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		t.Fatal(err)
	}
	// Keep a live timer in the helper. A bare `select {}` can be diagnosed as a
	// process-wide deadlock in pure-Go builds, which releases the lock before
	// the parent has exercised cross-process contention.
	for {
		time.Sleep(time.Hour)
	}
}

func waitForFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", path)
}
