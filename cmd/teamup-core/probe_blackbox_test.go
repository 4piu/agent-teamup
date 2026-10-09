//go:build linux

package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"syscall"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/project"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
)

func runtimeListing(t *testing.T, directory string) []string {
	t.Helper()
	entries, err := os.ReadDir(directory)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	return names
}

func probePaths(t *testing.T, projectPath string) localruntime.Paths {
	t.Helper()
	selected, err := project.Discover(context.Background(), projectPath)
	if err != nil {
		t.Fatal(err)
	}
	paths, err := localruntime.ResolvePaths(selected.Root, selected.Binding.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	return paths
}

func probe(t *testing.T, projectPath string) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	started := time.Now()
	_, err := runtimecore.Probe(ctx, projectPath)
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("Probe blocked for %s", elapsed)
	}
	return err
}

// Probe never starts a server, never takes the lifecycle lock and never cleans
// runtime files. Absent, stale, stopping and mismatched servers all read as
// not running, and the same descriptor can succeed later.
func TestProbeNeverActivatesLocksOrCleans(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping process lifecycle fixture in short mode")
	}
	harness := newRuntimeHarness(t)

	// Absent: nothing starts and nothing is written.
	absent := harness.newProject(t, "probe-absent")
	paths := probePaths(t, absent)
	runtimeDir := filepath.Dir(paths.DescriptorPath)
	before := runtimeListing(t, runtimeDir)
	if err := probe(t, absent); !errors.Is(err, runtimecore.ErrNotRunning) {
		t.Fatalf("absent probe = %v", err)
	}
	if after := runtimeListing(t, runtimeDir); len(after) != len(before) {
		t.Fatalf("probe wrote runtime files: before=%v after=%v", before, after)
	}
	if statusField(harness.mustRun(t, absent, "server", "status"), "State") != "not_running" {
		t.Fatal("probe started a server")
	}

	// Running, while another process holds the lifecycle lock.
	running := harness.newProject(t, "probe-running")
	harness.mustRun(t, running, "server", "up", "-d")
	harness.deferDown(t, running)
	runningPaths := probePaths(t, running)
	lock, err := localruntime.AcquireLifecycleLock(context.Background(), runningPaths.LifecycleLock)
	if err != nil {
		t.Fatal(err)
	}
	if err := probe(t, running); err != nil {
		lock.Release()
		t.Fatalf("probe of a running server under a held lock = %v", err)
	}
	lock.Release()

	// Mismatched instance nonce, then the same descriptor restored.
	original, err := os.ReadFile(runningPaths.DescriptorPath)
	if err != nil {
		t.Fatal(err)
	}
	var descriptor map[string]any
	if err := json.Unmarshal(original, &descriptor); err != nil {
		t.Fatal(err)
	}
	descriptor["instance_nonce"] = "not-the-running-instance"
	forged, err := json.Marshal(descriptor)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(runningPaths.DescriptorPath, forged, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := probe(t, running); !errors.Is(err, runtimecore.ErrNotRunning) {
		t.Fatalf("mismatched probe = %v", err)
	}
	if err := os.WriteFile(runningPaths.DescriptorPath, original, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := probe(t, running); err != nil {
		t.Fatalf("restored descriptor probe = %v", err)
	}

	// Stopping: a delayed shutdown keeps the descriptor in stopping.
	stopping := harness.newProject(t, "probe-stopping")
	if output, err := harness.run(stopping, []string{"TEAMUP_TEST_SHUTDOWN_DELAY=600ms"}, "server", "up", "-d"); err != nil {
		t.Fatalf("start delayed server: %v\n%s", err, output)
	}
	stoppingPaths := probePaths(t, stopping)
	down := harness.command(stopping, nil, "server", "down")
	if err := down.Start(); err != nil {
		t.Fatal(err)
	}
	waitForDescriptorState(t, stoppingPaths.DescriptorPath, localruntime.StateStopping)
	if err := probe(t, stopping); !errors.Is(err, runtimecore.ErrNotRunning) {
		t.Fatalf("stopping probe = %v", err)
	}
	if err := down.Wait(); err != nil {
		t.Fatal(err)
	}

	// Stale: a killed server leaves its descriptor, and Probe leaves it too.
	stale := harness.newProject(t, "probe-stale")
	harness.mustRun(t, stale, "server", "up", "-d")
	stalePaths := probePaths(t, stale)
	staleDescriptor, err := localruntime.ReadDescriptor(stalePaths.DescriptorPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(staleDescriptor.PID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(3 * time.Second); syscall.Kill(staleDescriptor.PID, 0) == nil && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	if err := probe(t, stale); !errors.Is(err, runtimecore.ErrNotRunning) {
		t.Fatalf("stale probe = %v", err)
	}
	if _, err := os.Stat(stalePaths.DescriptorPath); err != nil {
		t.Fatalf("probe cleaned the stale descriptor: %v", err)
	}
	harness.mustRun(t, stale, "server", "status") // status may clean up; Probe did not
}
