//go:build linux

package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
)

func TestProbeClassifiesInvalidDescriptorAsNotRunning(t *testing.T) {
	root := t.TempDir()
	selected, err := Init(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	paths, err := localruntime.ResolvePaths(selected.Root, selected.Binding.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	descriptor, err := localruntime.NewDescriptor(paths.ProjectRoot, selected.Binding.ProjectID, paths.SocketPath, localruntime.StateReady)
	if err != nil {
		t.Fatal(err)
	}
	descriptor.InstanceNonce = "invalid"
	encoded, err := json.Marshal(descriptor)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.DescriptorPath, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = Probe(context.Background(), root)
	if !errors.Is(err, ErrNotRunning) {
		t.Fatalf("Probe error = %v, want ErrNotRunning classification", err)
	}
	if _, statErr := os.Stat(paths.DescriptorPath); statErr != nil {
		t.Fatalf("Probe changed invalid descriptor: %v", statErr)
	}
	_, state, err := InspectPassive(context.Background(), root)
	if state != PassiveServerUnknown || err == nil {
		t.Fatalf("InspectPassive = %q, %v; want unknown with error", state, err)
	}
}

func TestInspectPassiveDistinguishesMissingAndConfirmedDead(t *testing.T) {
	root := t.TempDir()
	selected, err := Init(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if _, state, err := InspectPassive(context.Background(), root); state != PassiveServerAbsent || err != nil {
		t.Fatalf("missing descriptor = %q, %v; want absent", state, err)
	}
	paths, err := localruntime.ResolvePaths(selected.Root, selected.Binding.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	descriptor, err := localruntime.NewDescriptor(paths.ProjectRoot, selected.Binding.ProjectID, paths.SocketPath, localruntime.StateReady)
	if err != nil {
		t.Fatal(err)
	}
	descriptor.ProcessStartTicks++
	encoded, err := json.Marshal(descriptor)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.DescriptorPath, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, state, err := InspectPassive(context.Background(), root); state != PassiveServerAbsent || err != nil {
		t.Fatalf("confirmed-dead descriptor = %q, %v; want absent", state, err)
	}
	resolved, err := resolveLifecycle(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	status, _, err := inspectDescriptorLocked(context.Background(), resolved, true)
	if err != nil || status.State != "not_running" {
		t.Fatalf("legacy stale cleanup = %#v, %v; want not_running", status, err)
	}
	if _, err := os.Stat(paths.DescriptorPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("legacy stale cleanup left descriptor: %v", err)
	}
}

func TestInspectPassivePreservesProcessStatInspectionFailure(t *testing.T) {
	root := t.TempDir()
	selected, err := Init(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	paths, err := localruntime.ResolvePaths(selected.Root, selected.Binding.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	descriptor, err := localruntime.NewDescriptor(paths.ProjectRoot, selected.Binding.ProjectID, paths.SocketPath, localruntime.StateReady)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(descriptor)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.DescriptorPath, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	original := inspectLiveProcess
	t.Cleanup(func() { inspectLiveProcess = original })
	for _, injected := range []error{syscall.EACCES, syscall.EIO} {
		calls := 0
		inspectLiveProcess = func(localruntime.Descriptor) (localruntime.LiveProcessState, error) {
			calls++
			return localruntime.LiveProcessUnknown, fmt.Errorf("local runtime: stale descriptor: %w", injected)
		}
		_, state, err := InspectPassive(context.Background(), root)
		if state != PassiveServerUnknown || !errors.Is(err, injected) || calls != 1 {
			t.Fatalf("injected %v => state=%q err=%v calls=%d; want unknown preserving one observation", injected, state, err, calls)
		}
		if _, statErr := os.Stat(paths.DescriptorPath); statErr != nil {
			t.Fatalf("InspectPassive changed descriptor after %v: %v", injected, statErr)
		}
		calls = 0
		if _, err := Probe(context.Background(), root); !errors.Is(err, ErrNotRunning) || calls != 1 {
			t.Fatalf("legacy Probe with %v = %v calls=%d; want ErrNotRunning from one observation", injected, err, calls)
		}
	}
}

func TestStatusDoesNotClaimLiveDataFromUnreachableProcess(t *testing.T) {
	root := t.TempDir()
	selected, err := Init(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	paths, err := localruntime.ResolvePaths(selected.Root, selected.Binding.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	descriptor, err := localruntime.NewDescriptor(paths.ProjectRoot, selected.Binding.ProjectID, paths.SocketPath, localruntime.StateReady)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(descriptor)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.DescriptorPath, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	status, err := GetStatus(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if status.State != "stale" || status.Reachable || status.LiveDataAvailable ||
		status.PID != os.Getpid() || status.ProcessStartTicks != descriptor.ProcessStartTicks ||
		status.Compatibility != "compatible" {
		t.Fatalf("unreachable status = %#v", status)
	}
}

func TestServerLogAppendsThroughLinkedFile(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	logDir := filepath.Join(root, "logs")
	if err := os.Mkdir(logDir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, legacy := range []string{"server.stderr.log", "latest-startup.json"} {
		if err := os.WriteFile(filepath.Join(logDir, legacy), []byte("legacy"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	target := filepath.Join(t.TempDir(), "unrelated.txt")
	if err := os.WriteFile(target, []byte("keep this unrelated file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(logDir, serverLog)); err != nil {
		t.Fatal(err)
	}
	file, err := openServerLog(logDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString("teamup: server child: a long reason " + strings.Repeat("é", 3000) + "\n"); err != nil {
		t.Fatal(err)
	}
	file.Close()
	for _, legacy := range []string{"server.stderr.log", "latest-startup.json"} {
		if _, err := os.Lstat(filepath.Join(logDir, legacy)); !os.IsNotExist(err) {
			t.Fatalf("legacy log %s remains: %v", legacy, err)
		}
	}
	if kept, _ := os.ReadFile(target); !strings.HasPrefix(string(kept), "keep this unrelated file\nteamup: server child:") {
		t.Fatal("log did not append to the link target")
	}
	info, err := os.Stat(filepath.Join(logDir, serverLog))
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		t.Fatalf("log = %v, %v", info, err)
	}
	// The whole last line comes back, without the child's own prefix.
	if got := serverStartupFailure(logDir); got != "server child: a long reason "+strings.Repeat("é", 3000) {
		t.Fatalf("failure line has %d bytes", len(got))
	}
	file, err = openServerLog(logDir)
	if err != nil {
		t.Fatal(err)
	}
	file.Close()
	previous, err := os.ReadFile(filepath.Join(logDir, serverLog))
	if err != nil || !strings.Contains(string(previous), "server child: a long reason") {
		t.Fatalf("appended log = %q, %v", previous, err)
	}
	if _, err := os.Stat(filepath.Join(logDir, serverPreviousLog)); !os.IsNotExist(err) {
		t.Fatal("retired previous log exists")
	}
}

func TestPrepareServerLogWritesVersionAndRFC3339Header(t *testing.T) {
	t.Run("off", func(t *testing.T) {
		t.Setenv("TEAMUP_PROFILING", "0")
		testServerLogHeader(t, "")
	})
	t.Run("on", func(t *testing.T) {
		t.Setenv("TEAMUP_PROFILING", "1")
		testServerLogHeader(t, " (profiling on)")
	})
}

func testServerLogHeader(t *testing.T, suffix string) {
	t.Helper()
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	logDir := filepath.Join(root, "logs")
	if err := os.Mkdir(logDir, 0700); err != nil {
		t.Fatal(err)
	}
	started := time.Date(2026, 10, 27, 15, 45, 12, 0, time.UTC)
	var warning strings.Builder
	file, err := prepareServerLog(logDir, "v1.2.3", started, &warning)
	if err != nil {
		t.Fatal(err)
	}
	file.Close()
	data, err := os.ReadFile(filepath.Join(logDir, serverLog))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(data), "Teamup v1.2.3 starting at 2026-10-27T15:45:12Z"+suffix+"\n"; got != want {
		t.Fatalf("server log header = %q, want %q", got, want)
	}
	if warning.Len() != 0 {
		t.Fatalf("successful log warned: %q", warning.String())
	}
}

func TestPrepareServerLogFailureWarnsAndReturnsSink(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	logDir := filepath.Join(root, "logs")
	if err := os.Mkdir(logDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(logDir, serverLog), 0o700); err != nil {
		t.Fatal(err)
	}
	var warning strings.Builder
	file, err := prepareServerLog(logDir, "v1.2.3", time.Now(), &warning)
	if err != nil {
		t.Fatalf("prepare server log = %v; want running without a log", err)
	}
	defer file.Close()
	if _, err := file.WriteString("discarded"); err != nil {
		t.Fatalf("fallback sink write = %v", err)
	}
	if got := warning.String(); !strings.HasPrefix(got, "Couldn't write logs/server.log: ") || !strings.HasSuffix(got, ". Teamup is running without a log.\n") {
		t.Fatalf("warning = %q", got)
	}
}
