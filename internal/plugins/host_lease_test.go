//go:build linux

package plugins

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/session"
)

func TestHostLeaseExpiryIsUnexpectedLoss(t *testing.T) {
	_, host, _ := newHostFixture(t, false, false)
	for _, reason := range []string{"", "lease_expired", "operator_stop", "operator_restart", "plugin_disabled", "server_shutdown", "bootstrap_failed"} {
		t.Run(reason, func(t *testing.T) {
			unexpected := reason == "" || reason == "lease_expired"
			if got := unexpectedProcessLoss(reason); got != unexpected {
				t.Fatalf("unexpectedProcessLoss(%q) = %v", reason, got)
			}
			status := host.processStatusLocked(&ownedProcess{stopReason: reason}, time.Time{}, "")
			if status.ExpectedStop == unexpected {
				t.Fatalf("stop reason %q has ExpectedStop = %v", reason, status.ExpectedStop)
			}
		})
	}
}

func TestHostLeaseExpiryRecoversPinnedGenerationAfterExit(t *testing.T) {
	fixture, host, paths := newHostFixture(t, false, false)
	var old *ownedProcess
	var starts atomic.Int32
	startCommand := host.startCommand
	host.startCommand = func(command *exec.Cmd) error {
		if starts.Add(1) > 1 {
			// startCommand is called with host.mu held. The exit callback must
			// have observed Wait's result and removed the old generation first.
			if old == nil || old.cmd.ProcessState == nil || old.state != RuntimeExited || host.processes[projectRepositoryPluginID] != nil {
				t.Error("replacement attempted before the old owned child exited")
				return errors.New("old generation still alive")
			}
			if status := host.last[projectRepositoryPluginID]; status.ExpectedStop || status.LastFailure != "lease_expired" {
				t.Errorf("expired generation was classified as an intentional stop: %#v", status)
			}
		}
		return startCommand(command)
	}
	first, err := host.Start(context.Background(), fixture.actor, projectRepositoryPluginID)
	if err != nil {
		t.Fatal(err)
	}
	host.mu.Lock()
	old = host.processes[projectRepositoryPluginID]
	host.mu.Unlock()
	document := readHostBootstrap(t, paths.bootstrap)
	// The child writes its start marker after the bootstrap capture. Expiry
	// below kills it, so wait for the marker or the count of two never comes.
	waitHostStartCount(t, host, paths, 1)
	credential := parseServiceCredential(t, document.SessionHandle)
	settingsPath := filepath.Join(document.ConfigPath, "settings.json")
	if err := os.WriteFile(settingsPath, []byte(`{"retained":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	newManifest, _ := writeRegistryTestManifest(t,
		testManagedBundleDirectory(fixture.registry.root, projectRepositoryPluginID, "2.0.0"),
		projectRepositoryPluginID, "2.0.0", "")
	selectTestBundle(t, fixture.registry, newManifest)
	fixture.now = fixture.now.Add(session.DefaultLeaseDuration + time.Second)
	if err := host.ReapExpired(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repository.AuthenticateService(context.Background(), credential); !errors.Is(err, session.ErrSessionExpired) {
		t.Fatalf("old service session remains usable after expiry: %v", err)
	}
	select {
	case <-old.done:
	default:
		t.Fatal("expiry returned before the retained child exited")
	}
	// Multiple scans of the retired session must neither cancel its pending
	// replacement nor start additional recovery workers.
	for range 3 {
		if err := host.ReapExpired(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	second := waitHostNewGeneration(t, host, first.Generation)
	if second.ServiceID != first.ServiceID || second.SessionID == first.SessionID ||
		second.Version != first.Version || second.ManifestPath != first.ManifestPath {
		t.Fatalf("replacement lost stable identity or lifetime pin: first=%#v second=%#v", first, second)
	}
	waitHostStartCount(t, host, paths, 2)
	nextDocument := readHostBootstrap(t, paths.bootstrap)
	if nextDocument.SessionHandle == document.SessionHandle || nextDocument.ConfigPath != document.ConfigPath {
		t.Fatal("replacement reused old credentials or changed active configuration")
	}
	service, err := fixture.repository.AuthenticateService(context.Background(), parseServiceCredential(t, nextDocument.SessionHandle))
	if err != nil || service.Session.ID != second.SessionID {
		t.Fatalf("replacement service session = %#v, %v", service, err)
	}
	if settings, err := os.ReadFile(settingsPath); err != nil || string(settings) != `{"retained":true}` {
		t.Fatalf("replacement changed active settings: %q, %v", settings, err)
	}
	for range 3 {
		if err := host.ReapExpired(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	host.mu.Lock()
	pending := host.recoveryPending[projectRepositoryPluginID]
	host.mu.Unlock()
	if starts.Load() != 2 || pending || host.RuntimeStatus(projectRepositoryPluginID).Generation != second.Generation {
		t.Fatalf("repeated reap duplicated recovery: starts=%d pending=%v", starts.Load(), pending)
	}
}

func TestHostRenewedHeartbeatPreservesGeneration(t *testing.T) {
	fixture, host, paths := newHostFixture(t, false, false)
	first, err := host.Start(context.Background(), fixture.actor, projectRepositoryPluginID)
	if err != nil {
		t.Fatal(err)
	}
	document := readHostBootstrap(t, paths.bootstrap)
	fixture.now = fixture.now.Add(60 * time.Second)
	if _, err := fixture.repository.AuthenticateService(context.Background(), parseServiceCredential(t, document.SessionHandle)); err != nil {
		t.Fatal(err)
	}
	fixture.now = fixture.now.Add(35 * time.Second)
	if err := host.ReapExpired(context.Background()); err != nil {
		t.Fatal(err)
	}
	if current := host.RuntimeStatus(projectRepositoryPluginID); current.Generation != first.Generation || current.State != RuntimeRunning {
		t.Fatalf("fresh heartbeat did not preserve the child: %#v", current)
	}
	host.mu.Lock()
	pending := host.recoveryPending[projectRepositoryPluginID]
	host.mu.Unlock()
	waitHostStartCount(t, host, paths, 1)
	if pending {
		t.Fatal("fresh service session queued a recovery")
	}
}

func TestHostLeaseExpiryRecoveryCancelledByIntentionalStop(t *testing.T) {
	for _, action := range []string{"disable", "stop", "drain"} {
		t.Run(action, func(t *testing.T) {
			fixture, host, paths := newHostFixture(t, false, false)
			if _, err := host.Start(context.Background(), fixture.actor, projectRepositoryPluginID); err != nil {
				t.Fatal(err)
			}
			waitHostStartCount(t, host, paths, 1)
			fixture.now = fixture.now.Add(session.DefaultLeaseDuration + time.Second)
			if err := host.ReapExpired(context.Background()); err != nil {
				t.Fatal(err)
			}
			host.mu.Lock()
			pending := host.recoveryPending[projectRepositoryPluginID]
			host.mu.Unlock()
			if !pending {
				t.Fatal("expiry failed to queue replacement")
			}
			switch action {
			case "disable":
				if _, err := host.Disable(context.Background(), fixture.actor, projectRepositoryPluginID); err != nil {
					t.Fatal(err)
				}
			case "stop":
				if _, err := host.Stop(context.Background(), fixture.actor, projectRepositoryPluginID); err != nil {
					t.Fatal(err)
				}
			case "drain":
				host.BeginDrain()
			}
			// Exercise the invalidated epoch directly instead of relying on
			// sleeps to establish that it has no launch authority.
			host.recoverAfterDelay(projectRepositoryPluginID, "", 0, 1)
			if current := host.RuntimeStatus(projectRepositoryPluginID); current.State != RuntimeExited {
				t.Fatalf("intentional %s allowed replacement: %#v", action, current)
			}
			if count := strings.Count(waitReadFile(t, paths.starts), "started\n"); count != 1 {
				t.Fatalf("intentional %s produced %d starts", action, count)
			}
		})
	}
}

func TestHostLeaseExpiryRecoveryKeepsExistingBackoffAndBudget(t *testing.T) {
	fixture, host, paths := newHostFixture(t, false, false)
	if _, err := host.Start(context.Background(), fixture.actor, projectRepositoryPluginID); err != nil {
		t.Fatal(err)
	}
	waitHostStartCount(t, host, paths, 1)
	attempts := make(chan time.Time, maxUnexpectedRestarts+1)
	host.startCommand = func(*exec.Cmd) error {
		attempts <- time.Now()
		return errors.New("fixture replacement start failed")
	}
	fixture.now = fixture.now.Add(session.DefaultLeaseDuration + time.Second)
	begin := time.Now()
	if err := host.ReapExpired(context.Background()); err != nil {
		t.Fatal(err)
	}
	previous := begin
	for attempt := 1; attempt <= maxUnexpectedRestarts; attempt++ {
		select {
		case at := <-attempts:
			minimumDelay := time.Duration(1<<(attempt-1)) * 200 * time.Millisecond
			if elapsed := at.Sub(previous); elapsed < minimumDelay {
				t.Fatalf("retry %d arrived after %s, before existing %s backoff", attempt, elapsed, minimumDelay)
			}
			previous = at
		case <-time.After(3 * time.Second):
			t.Fatalf("retry %d did not occur", attempt)
		}
	}
	deadline := time.Now().Add(time.Second)
	for {
		host.mu.Lock()
		pending := host.recoveryPending[projectRepositoryPluginID]
		consumed := host.recoveryAttempts[projectRepositoryPluginID]
		host.mu.Unlock()
		if !pending && consumed == maxUnexpectedRestarts {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("failed replacements did not settle at the existing retry budget")
		}
		time.Sleep(time.Millisecond)
	}
	if status, err := host.Status(context.Background(), projectRepositoryPluginID); err != nil ||
		status.State != PluginStateUnavailable || status.LastFailure != "unexpected_restart_failed" {
		t.Fatalf("exhausted replacement was not visibly unavailable: %#v, %v", status, err)
	}
	if err := host.ReapExpired(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-attempts:
		t.Fatal("expired session bypassed the exhausted retry budget")
	default:
	}
}

func waitHostNewGeneration(t *testing.T, host *Host, previous uint64) ProcessStatus {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		status := host.RuntimeStatus(projectRepositoryPluginID)
		if status.State == RuntimeRunning && status.Generation > previous {
			return status
		}
		if time.Now().After(deadline) {
			t.Fatalf("replacement generation did not start: %#v", status)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func waitHostStartCount(t *testing.T, host *Host, paths hostTestPaths, count int) {
	t.Helper()
	began := time.Now()
	deadline := began.Add(3 * time.Second)
	for {
		data, err := os.ReadFile(paths.starts)
		if err == nil && strings.Count(string(data), "started\n") == count {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("fixture did not record %d starts: %q, %v\n%s", count, data, err, hostStartEvidence(host, paths, began))
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// hostStartEvidence describes how far the fixture child got and what the host
// believed at that moment. It is read-only and redacts bootstrap credentials.
// The child steps run in order: bootstrap, environment, arguments, starts.
func hostStartEvidence(host *Host, paths hostTestPaths, began time.Time) string {
	var report strings.Builder
	fmt.Fprintf(&report, "evidence after %s:\n", time.Since(began).Round(time.Millisecond))

	host.mu.Lock()
	process := host.processes[projectRepositoryPluginID]
	var current ProcessStatus
	var pid int
	var done <-chan struct{}
	if process != nil {
		current = host.processStatusLocked(process, time.Time{}, "")
		if process.cmd != nil && process.cmd.Process != nil {
			pid = process.cmd.Process.Pid
		}
		done = process.done
	}
	last, hasLast := host.last[projectRepositoryPluginID]
	host.mu.Unlock()

	if process == nil {
		report.WriteString("  host process: none\n")
	} else {
		fmt.Fprintf(&report, "  host process: generation=%d state=%s session=%s last_failure=%q expected_stop=%v pid=%d\n",
			current.Generation, current.State, current.SessionID, current.LastFailure, current.ExpectedStop, pid)
		select {
		case <-done:
			// Wait has returned, so ProcessState is published.
			fmt.Fprintf(&report, "  child exit: confirmed, %v\n", process.cmd.ProcessState)
		default:
			report.WriteString("  child exit: not confirmed\n")
		}
		if pid > 0 {
			// A point-in-time probe only; it does not prove the PID is still ours.
			fmt.Fprintf(&report, "  kill(pid, 0) probe: %v\n", syscall.Kill(pid, 0))
		}
	}
	if hasLast {
		fmt.Fprintf(&report, "  host last: generation=%d state=%s session=%s last_failure=%q expected_stop=%v\n",
			last.Generation, last.State, last.SessionID, last.LastFailure, last.ExpectedStop)
	} else {
		report.WriteString("  host last: none\n")
	}

	for _, file := range []struct{ name, path string }{
		{"bootstrap", paths.bootstrap}, {"environment", paths.environment},
		{"arguments", paths.arguments}, {"starts", paths.starts},
	} {
		info, err := os.Stat(file.path)
		if err != nil {
			fmt.Fprintf(&report, "  %s: %v\n", file.name, err)
			continue
		}
		fmt.Fprintf(&report, "  %s: size=%d mtime=%s", file.name, info.Size(), info.ModTime().Format(time.RFC3339Nano))
		data, err := os.ReadFile(file.path)
		switch {
		case err != nil:
			fmt.Fprintf(&report, " read=%v", err)
		case file.name == "bootstrap":
			// Never print bootstrap bytes: a partial file may hold a truncated credential.
			var document bootstrapDocument
			if err := json.Unmarshal(data, &document); err != nil {
				fmt.Fprintf(&report, " parse=%v", err)
			} else {
				digest := sha256.Sum256([]byte(document.SessionHandle))
				fmt.Fprintf(&report, " session_handle_present=%v session_handle_sha256=%x config_path=%q",
					document.SessionHandle != "", digest[:4], document.ConfigPath)
			}
		case file.name == "environment":
			// The environment may hold secrets; only its size is useful here.
			fmt.Fprintf(&report, " lines=%d", strings.Count(string(data), "\n"))
		default:
			fmt.Fprintf(&report, " content=%q", data)
		}
		report.WriteString("\n")
	}
	return report.String()
}
