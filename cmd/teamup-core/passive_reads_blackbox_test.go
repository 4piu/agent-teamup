package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// AT-162 case 1: `chat watch` started while the server is stopped only
// waits. It never starts the server (same oracle as
// TestReadOnlyCommandsNeverStartTheServer: `server status` stays
// not_running) and it does not return; it tells the user on stderr that it
// is waiting, and ends cleanly on interrupt.
func TestWatchOnStoppedServerNeverStartsIt(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping executable chat fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	project := harness.newProject(t, "watch-stopped")
	harness.deferDown(t, project)
	harness.mustRun(t, project, "config", "set", "on_demand", "true")
	harness.mustRun(t, project, "server", "ensure")
	harness.mustRun(t, project, "server", "down")
	starts := serverStarts(t, project)

	watch := harness.command(project, nil, "chat", "watch")
	var stdout, stderr bytes.Buffer
	watch.Stdout, watch.Stderr = &stdout, &stderr
	if err := watch.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- watch.Wait() }()
	killed := false
	defer func() {
		if !killed {
			_ = watch.Process.Kill()
		}
	}()

	// Several idle-timeouts (200ms) and watch retries pass.
	select {
	case err := <-exited:
		killed = true
		t.Fatalf("watch returned on a stopped server (%v); it must keep waiting\nstdout=%q stderr=%q", err, stdout.String(), stderr.String())
	case <-time.After(1500 * time.Millisecond):
	}
	if state := statusField(harness.mustRun(t, project, "server", "status"), "State"); state != "not_running" {
		t.Fatalf("chat watch started the server: state=%s", state)
	}
	if got := serverStarts(t, project); got != starts {
		t.Fatalf("chat watch started the server (start count changed): %d -> %d", starts, got)
	}
	if err := watch.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	select {
	case <-exited:
		killed = true
	case <-time.After(5 * time.Second):
		t.Fatal("watch did not end on interrupt")
	}
	if stdout.Len() != 0 || !strings.Contains(stderr.String(), "the project server is not running; waiting for it to start") {
		t.Fatalf("watch output: stdout=%q stderr=%q", stdout.String(), stderr.String())
	}
	if state := statusField(harness.mustRun(t, project, "server", "status"), "State"); state != "not_running" {
		t.Fatalf("server state after the watch ended: %s", state)
	}
	if got := serverStarts(t, project); got != starts {
		t.Fatalf("the watch's end or retries started the server (start count changed): %d -> %d", starts, got)
	}
}

// AT-162 case 2: passive reads are not use. With the server running (started
// by one use) and its idle time at the harness's short TEAMUP_TEST_IDLE_TIMEOUT
// (200ms), reads polled through the idle expiry leave it running while they
// last and do not postpone its stop: once they end the server stops.
func TestPassiveReadPollingDoesNotKeepServerUp(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping executable chat fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	project := harness.newProject(t, "poll-idle")
	harness.deferDown(t, project)
	harness.mustRun(t, project, "config", "set", "on_demand", "true")
	harness.mustRun(t, project, "server", "ensure")
	starts := serverStarts(t, project)

	// Poll for ~2s, ten times the idle time. The server may stop during the
	// poll (that is the point); a read then reports "not running", which is
	// fine, and it must never restart it.
	stoppedAt := time.Duration(-1)
	begin := time.Now()
	for time.Since(begin) < 2*time.Second {
		output, err := harness.run(project, nil, "chat", "members")
		if err != nil {
			if !strings.Contains(output, "the project server is not running") {
				t.Fatalf("a read failed for a reason other than the server being stopped: %v\n%s", err, output)
			}
			if stoppedAt < 0 {
				stoppedAt = time.Since(begin)
			}
		} else if stoppedAt >= 0 {
			t.Fatalf("a read succeeded at %s after one failed at %s: the server was restarted by reads", time.Since(begin), stoppedAt)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if stoppedAt < 0 {
		t.Fatal("polling passive reads through the idle expiry kept the server running")
	}
	if got := serverStarts(t, project); got != starts {
		t.Fatalf("a read restarted the server (start count changed): %d -> %d", starts, got)
	}
	if state := statusField(harness.mustRun(t, project, "server", "status"), "State"); state != "not_running" {
		t.Fatalf("server did not stop after its idle time: state=%s", state)
	}
}

// serverStarts counts the "starting at" lines in logs/server.log, one per
// server start (the log is appended to). An unchanged count proves no start
// happened, even one the idle timeout has already undone.
func serverStarts(t *testing.T, project string) int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(project, ".teamup", "logs", "server.log"))
	if err != nil {
		t.Fatalf("read server.log: %v", err)
	}
	return strings.Count(string(data), " starting at ")
}
