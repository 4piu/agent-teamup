//go:build linux || darwin

package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/4piu/agent-teamup/internal/settings"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/session"
)

func TestEnsurePluginConfigActiveCreatesOnlyPrivateOwnedTree(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(root, ".teamup")
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	active := filepath.Join(state, "data", "plugins", "teamup.session-manager")
	if err := ensurePluginConfigActive(root, "teamup.session-manager", active); err != nil {
		t.Fatal(err)
	}
	if err := ensurePluginConfigActive(root, "teamup.session-manager", active); err != nil {
		t.Fatalf("idempotent active directory: %v", err)
	}
	for _, directory := range []string{filepath.Join(state, "data"), filepath.Dir(active), active} {
		info, err := os.Lstat(directory)
		if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
			t.Fatalf("configuration directory %s = %v, %v", directory, info, err)
		}
	}
	if err := ensurePluginConfigActive(root, "teamup.session-manager", filepath.Join(state, "other")); err == nil {
		t.Fatal("accepted caller-supplied plugin config path")
	}
	otherRoot := t.TempDir()
	if err := os.Remove(active); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(otherRoot, active); err != nil {
		t.Fatal(err)
	}
	if err := ensurePluginConfigActive(root, "teamup.session-manager", active); err != nil {
		t.Fatal(err)
	}
}

func TestHostPassesSecretOnlyThroughInheritedBootstrapAndStopsOwnedProcess(t *testing.T) {
	fixture, host, paths := newHostFixture(t, false, false)
	status, err := host.Start(context.Background(), fixture.actor, projectRepositoryPluginID)
	if err != nil {
		t.Fatal(err)
	}
	document := readHostBootstrap(t, paths.bootstrap)
	if document.ProjectID != fixture.store.ProjectID() || document.SocketPath != paths.socket ||
		document.PluginID != projectRepositoryPluginID || document.ServiceID != status.ServiceID ||
		document.SessionHandle == "" || document.HeartbeatIntervalMS <= 0 {
		t.Fatal("bootstrap document has incorrect public metadata")
	}
	// The fixture writes this sentinel only after both captures are complete.
	// Waiting for mere file creation can observe env's truncate-before-write
	// window under race instrumentation and report a false credential leak.
	_ = waitReadFile(t, paths.starts)
	environment := waitReadFile(t, paths.environment)
	arguments := waitReadFile(t, paths.arguments)
	if !strings.Contains(environment, bootstrapFDEnvironment+"=3") ||
		strings.Contains(environment, document.SessionHandle) || strings.Contains(arguments, document.SessionHandle) ||
		strings.Contains(environment, "ambient-plugin-secret") {
		t.Fatal("credential escaped the inherited bootstrap pipe")
	}
	credential := parseServiceCredential(t, document.SessionHandle)
	if _, err := fixture.repository.AuthenticateService(context.Background(), credential); err != nil {
		t.Fatalf("authenticate running service: %v", err)
	}
	identity := host.ResourceProcess(projectRepositoryPluginID)
	if current, err := localruntime.IdentifyProcess(identity.PID); err != nil || current != identity {
		t.Fatalf("owned process = %+v, current = %+v, error = %v", identity, current, err)
	}
	stopped, err := host.Stop(context.Background(), fixture.actor, projectRepositoryPluginID)
	if err != nil {
		t.Fatal(err)
	}
	if stopped.State != RuntimeExited || stopped.SessionID != status.SessionID {
		t.Fatalf("stopped process = %#v", stopped)
	}
	if host.ResourceProcess(projectRepositoryPluginID).PID != 0 {
		t.Fatal("stopped service still has an owned process")
	}
	if _, err := fixture.repository.AuthenticateService(context.Background(), credential); !errors.Is(err, session.ErrSessionRevoked) {
		t.Fatalf("stopped credential authentication = %v", err)
	}
}

func TestBootstrapEnvironmentPreservesNativeConfigDirectories(t *testing.T) {
	environment := bootstrapEnvironment([]string{
		"HOME=/home/test", "PATH=/bin", "CODEX_HOME=/private/codex", "CLAUDE_CONFIG_DIR=/private/claude",
		"COPILOT_HOME=/private/copilot",
		"TEAMUP_FIXTURE_SECRET=do-not-pass", bootstrapFDEnvironment + "=99", "TEAMUP_WAKE_TRACE=1",
	})
	joined := strings.Join(environment, "\n")
	for _, expected := range []string{
		"HOME=/home/test", "PATH=/bin", "CODEX_HOME=/private/codex", "CLAUDE_CONFIG_DIR=/private/claude",
		"COPILOT_HOME=/private/copilot", bootstrapFDEnvironment + "=3",
	} {
		if !strings.Contains(joined, expected) {
			t.Fatalf("bootstrap environment omitted %q: %q", expected, environment)
		}
	}
	if strings.Contains(joined, "TEAMUP_WAKE_TRACE") || strings.Contains(joined, "TEAMUP_FIXTURE_SECRET") || strings.Contains(joined, bootstrapFDEnvironment+"=99") {
		t.Fatalf("bootstrap environment retained an ambient Teamup value: %q", environment)
	}
}

func TestHostKillsUncooperativeOwnedProcessWithinGrace(t *testing.T) {
	fixture, host, _ := newHostFixture(t, false, true)
	started, err := host.Start(context.Background(), fixture.actor, projectRepositoryPluginID)
	if err != nil {
		t.Fatal(err)
	}
	begin := time.Now()
	stopped, err := host.Stop(context.Background(), fixture.actor, projectRepositoryPluginID)
	if err != nil {
		t.Fatal(err)
	}
	if stopped.State != RuntimeExited || stopped.SessionID != started.SessionID || time.Since(begin) > time.Second {
		t.Fatalf("forced stop = %#v after %s", stopped, time.Since(begin))
	}
	if stopped.LastFailure != "" {
		t.Fatalf("expected stop recorded failure %q", stopped.LastFailure)
	}
}

func TestHostAutomaticStartOwnsEnabledService(t *testing.T) {
	fixture, host, paths := newHostFixture(t, false, false)
	if failures := host.StartAutomatic(context.Background()); len(failures) != 0 {
		t.Fatalf("automatic start failures = %v", failures)
	}
	_ = waitReadFile(t, paths.starts)
	if status := host.RuntimeStatus(projectRepositoryPluginID); status.SessionID == "" {
		t.Fatalf("automatic start status = %#v", status)
	}
	if _, err := host.Stop(context.Background(), fixture.actor, projectRepositoryPluginID); err != nil {
		t.Fatal(err)
	}
}

func TestHostAutomaticStartFailureIsVisible(t *testing.T) {
	fixture, host, _ := newHostFixture(t, false, false)
	executable := filepath.Join(filepath.Dir(fixture.manifest), "fixture-service")
	if err := os.WriteFile(executable, []byte("not an executable format"), 0o700); err != nil {
		t.Fatal(err)
	}
	failures := host.StartAutomatic(context.Background())
	if failures[projectRepositoryPluginID] == nil {
		t.Fatalf("automatic failures = %v", failures)
	}
	status, err := host.Status(context.Background(), projectRepositoryPluginID)
	if err != nil {
		t.Fatal(err)
	}
	if status.RuntimeState != RuntimeNotStarted || status.LastFailure != "automatic_start_failed" || status.RuntimeStartedAt != nil {
		t.Fatalf("failed automatic status = %#v", status)
	}
	if status.RunningVersion != "" {
		t.Fatalf("failed start was displayed as a running bundle: %#v", status)
	}
}

func TestHostStartsWithChangedAncillaryBundleBytes(t *testing.T) {
	t.Run("before first pin", func(t *testing.T) {
		fixture, host, _ := newHostFixture(t, false, false)
		ancillary := filepath.Join(filepath.Dir(fixture.manifest), "defaults.json")
		if err := os.WriteFile(ancillary, []byte(`{"value":1}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := host.Start(context.Background(), fixture.actor, projectRepositoryPluginID); err != nil {
			t.Fatalf("start with changed ancillary file: %v", err)
		}
	})
	t.Run("between generations", func(t *testing.T) {
		fixture, host, _ := newHostFixture(t, false, false)
		ancillary := filepath.Join(filepath.Dir(fixture.manifest), "defaults.json")
		if err := os.WriteFile(ancillary, []byte(`{"value":1}`), 0o600); err != nil {
			t.Fatal(err)
		}
		first, err := host.Start(context.Background(), fixture.actor, projectRepositoryPluginID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := host.Stop(context.Background(), fixture.actor, projectRepositoryPluginID); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(ancillary, []byte(`{"value":2}`), 0o600); err != nil {
			t.Fatal(err)
		}
		next, err := host.Start(context.Background(), fixture.actor, projectRepositoryPluginID)
		if err != nil || next.SessionID == first.SessionID {
			t.Fatalf("start a new generation after editing ancillary file: %#v, %v", next, err)
		}
	})
}

func TestHostUnexpectedExitGetsBoundedRestart(t *testing.T) {
	fixture, host, paths := newHostFixture(t, true, false)
	// Force every replacement's wait callback to complete before the
	// recovery goroutine clears its pending bit. No restart may be lost at
	// that handoff even when the child exits immediately after bootstrap.
	var missedExit atomic.Bool
	host.afterRecoveryStart = func() {
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			if host.RuntimeStatus(projectRepositoryPluginID).State == RuntimeExited {
				return
			}
			time.Sleep(time.Millisecond)
		}
		missedExit.Store(true)
	}
	if failures := host.StartAutomatic(context.Background()); len(failures) != 0 {
		t.Fatalf("startup failures = %v", failures)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(paths.starts)
		if err == nil && strings.Count(string(data), "started\n") >= 1+maxUnexpectedRestarts {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	data := waitReadFile(t, paths.starts)
	if got := strings.Count(data, "started\n"); got != 1+maxUnexpectedRestarts {
		t.Fatalf("bounded restart count = %d, want %d", got, 1+maxUnexpectedRestarts)
	}
	time.Sleep(300 * time.Millisecond)
	if data = waitReadFile(t, paths.starts); strings.Count(data, "started\n") != 1+maxUnexpectedRestarts {
		t.Fatalf("unexpected restart kept looping: %q", data)
	}
	if status := host.RuntimeStatus(projectRepositoryPluginID); status.State != RuntimeExited || status.LastFailure == "" {
		t.Fatalf("exhausted restart status = %#v", status)
	}
	if missedExit.Load() {
		t.Fatal("fast-exit scheduling seam did not observe completed wait")
	}
	_ = fixture
}

func TestHostUnexpectedRecoveryUsesPinnedBundleAfterSelection(t *testing.T) {
	fixture, host, _ := newHostFixture(t, false, false)
	first, err := host.Start(context.Background(), fixture.actor, projectRepositoryPluginID)
	if err != nil {
		t.Fatal(err)
	}
	newManifest, _ := writeRegistryTestManifest(t,
		testManagedBundleDirectory(fixture.registry.root, projectRepositoryPluginID, "2.0.0"),
		projectRepositoryPluginID, "2.0.0", "")
	selectTestBundle(t, fixture.registry, newManifest)
	host.mu.Lock()
	process := host.processes[projectRepositoryPluginID]
	host.mu.Unlock()
	if err := process.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		status := host.RuntimeStatus(projectRepositoryPluginID)
		if status.SessionID != first.SessionID && status.State == RuntimeRunning {
			if status.Version != "1.0.0" || status.ManifestPath != fixture.manifest {
				t.Fatalf("unexpected recovery selected newer bytes: %#v", status)
			}
			if _, err := host.Stop(context.Background(), fixture.actor, projectRepositoryPluginID); err != nil {
				t.Fatal(err)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("unexpected recovery did not start: %#v", host.RuntimeStatus(projectRepositoryPluginID))
}

func TestStaleRecoveryTimerDoesNotClearCurrentEpoch(t *testing.T) {
	fixture, host, _ := newHostFixture(t, false, false)
	enablement, err := fixture.repository.Get(context.Background(), projectRepositoryPluginID)
	if err != nil {
		t.Fatal(err)
	}
	// A prior timer belongs to epoch zero. Operator restart invalidates it;
	// a later crash has queued a new retry under epoch one.
	host.mu.Lock()
	host.recoveryEpoch[projectRepositoryPluginID] = 1
	host.recoveryPending[projectRepositoryPluginID] = true
	host.mu.Unlock()
	host.recoverAfterDelay(projectRepositoryPluginID, enablement.ServiceID, 0, 1)
	host.mu.Lock()
	pending := host.recoveryPending[projectRepositoryPluginID]
	host.mu.Unlock()
	if !pending {
		t.Fatal("stale timer cleared the current epoch's recovery")
	}
	host.recoverAfterDelay(projectRepositoryPluginID, enablement.ServiceID, 1, 1)
	if status := host.RuntimeStatus(projectRepositoryPluginID); status.State != RuntimeRunning {
		t.Fatalf("current epoch retry did not launch: %#v", status)
	}
	if _, err := host.Stop(context.Background(), fixture.actor, projectRepositoryPluginID); err != nil {
		t.Fatal(err)
	}
}

func TestStopCancelsPendingUnexpectedRecovery(t *testing.T) {
	fixture, host, paths := newHostFixture(t, false, false)
	if _, err := host.Start(context.Background(), fixture.actor, projectRepositoryPluginID); err != nil {
		t.Fatal(err)
	}
	_ = waitReadFile(t, paths.starts)
	host.mu.Lock()
	process := host.processes[projectRepositoryPluginID]
	host.mu.Unlock()
	if err := process.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		host.mu.Lock()
		pending := host.recoveryPending[projectRepositoryPluginID]
		host.mu.Unlock()
		if pending {
			break
		}
		time.Sleep(time.Millisecond)
	}
	host.mu.Lock()
	pending := host.recoveryPending[projectRepositoryPluginID]
	host.mu.Unlock()
	if !pending {
		t.Fatal("unexpected exit did not queue a retry")
	}
	stopped, err := host.Stop(context.Background(), fixture.actor, projectRepositoryPluginID)
	if err != nil || stopped.State != RuntimeExited {
		t.Fatalf("stop pending recovery = %#v, %v", stopped, err)
	}
	time.Sleep(300 * time.Millisecond)
	if got := strings.Count(waitReadFile(t, paths.starts), "started\n"); got != 1 {
		t.Fatalf("cancelled recovery launched another generation: starts=%d", got)
	}
}

func TestHostConcurrentStartHasOneOwnedGeneration(t *testing.T) {
	fixture, host, _ := newHostFixture(t, false, false)
	start := make(chan struct{})
	errorsByCall := make(chan error, 2)
	for range 2 {
		go func() {
			<-start
			_, err := host.Start(context.Background(), fixture.actor, projectRepositoryPluginID)
			errorsByCall <- err
		}()
	}
	close(start)
	var succeeded, conflicted int
	for range 2 {
		err := <-errorsByCall
		switch {
		case err == nil:
			succeeded++
		case errors.Is(err, ErrProcessAlreadyRunning), errors.Is(err, ErrPluginBusy):
			conflicted++
		default:
			t.Fatalf("concurrent start error = %v", err)
		}
	}
	if succeeded != 1 || conflicted != 1 {
		t.Fatalf("concurrent starts succeeded=%d conflicted=%d", succeeded, conflicted)
	}
	if _, err := host.Stop(context.Background(), fixture.actor, projectRepositoryPluginID); err != nil {
		t.Fatal(err)
	}
}

// A Disable while a start is in flight is refused as busy, not queued; the
// start completes untouched.
func TestHostDisableDuringStartIsBusy(t *testing.T) {
	fixture, host, _ := newHostFixture(t, false, false)
	reachedCapture := make(chan struct{})
	releaseCapture := make(chan struct{})
	host.afterLaunchCapture = func() {
		close(reachedCapture)
		<-releaseCapture
	}
	type startResult struct {
		status ProcessStatus
		err    error
	}
	started := make(chan startResult, 1)
	go func() {
		status, err := host.Start(context.Background(), fixture.actor, projectRepositoryPluginID)
		started <- startResult{status: status, err: err}
	}()
	select {
	case <-reachedCapture:
	case <-time.After(time.Second):
		t.Fatal("start did not capture its bundle")
	}
	if _, err := host.Disable(context.Background(), fixture.actor, projectRepositoryPluginID); !errors.Is(err, ErrPluginBusy) {
		t.Fatalf("disable during start = %v", err)
	}
	close(releaseCapture)
	start := <-started
	if start.err != nil || start.status.State != RuntimeRunning {
		t.Fatalf("start = %#v, %v", start.status, start.err)
	}
	if enablement, err := fixture.repository.Get(context.Background(), projectRepositoryPluginID); err != nil || !enablement.Enabled {
		t.Fatalf("busy disable changed enablement: %#v, %v", enablement, err)
	}
}

func TestHostLifecycleMutationsSerializeWithProcessStart(t *testing.T) {
	t.Run("shutdown", func(t *testing.T) {
		fixture, host, _ := newHostFixture(t, false, false)
		reachedStart, releaseStart := blockFirstHostStart(host)
		started := make(chan error, 1)
		go func() {
			_, err := host.Start(context.Background(), fixture.actor, projectRepositoryPluginID)
			started <- err
		}()
		waitForHostStartBoundary(t, reachedStart)
		shutdown := make(chan error, 1)
		go func() { shutdown <- host.Shutdown(context.Background()) }()
		assertHostMutationBlocked(t, shutdown, "shutdown")
		close(releaseStart)
		if err := <-started; err != nil {
			t.Fatalf("start before shutdown: %v", err)
		}
		if err := <-shutdown; err != nil {
			t.Fatalf("serialized shutdown: %v", err)
		}
		if final := host.RuntimeStatus(projectRepositoryPluginID); final.State != RuntimeExited {
			t.Fatalf("shutdown final status = %#v", final)
		}
	})

	t.Run("reap", func(t *testing.T) {
		fixture, host, _ := newHostFixture(t, false, false)
		reachedStart, releaseStart := blockFirstHostStart(host)
		started := make(chan struct {
			status ProcessStatus
			err    error
		}, 1)
		go func() {
			status, err := host.Start(context.Background(), fixture.actor, projectRepositoryPluginID)
			started <- struct {
				status ProcessStatus
				err    error
			}{status: status, err: err}
		}()
		waitForHostStartBoundary(t, reachedStart)
		reaped := make(chan error, 1)
		go func() { reaped <- host.ReapExpired(context.Background()) }()
		assertHostMutationBlocked(t, reaped, "reap")
		close(releaseStart)
		start := <-started
		if start.err != nil || start.status.State != RuntimeRunning {
			t.Fatalf("start before reap = %#v, %v", start.status, start.err)
		}
		if err := <-reaped; err != nil {
			t.Fatalf("serialized reap: %v", err)
		}
		if final := host.RuntimeStatus(projectRepositoryPluginID); final.SessionID != start.status.SessionID || final.State != RuntimeRunning {
			t.Fatalf("reap final status = %#v", final)
		}
	})
}

func blockFirstHostStart(host *Host) (<-chan struct{}, chan<- struct{}) {
	reachedStart := make(chan struct{})
	releaseStart := make(chan struct{})
	startCommand := host.startCommand
	var calls atomic.Int32
	host.startCommand = func(command *exec.Cmd) error {
		if calls.Add(1) == 1 {
			close(reachedStart)
			<-releaseStart
		}
		return startCommand(command)
	}
	return reachedStart, releaseStart
}

func waitForHostStartBoundary(t *testing.T, reached <-chan struct{}) {
	t.Helper()
	select {
	case <-reached:
	case <-time.After(time.Second):
		t.Fatal("start did not reach the process boundary")
	}
}

func assertHostMutationBlocked[T any](t *testing.T, result <-chan T, operation string) {
	t.Helper()
	select {
	case value := <-result:
		t.Fatalf("%s overtook an issued but unpublished launch: %#v", operation, value)
	case <-time.After(25 * time.Millisecond):
	}
}

func TestHostDisableAndLeaseExpiryStopOwnedProcesses(t *testing.T) {
	fixture, host, _ := newHostFixture(t, false, false)
	started, err := host.Start(context.Background(), fixture.actor, projectRepositoryPluginID)
	if err != nil {
		t.Fatal(err)
	}
	disabled, err := host.Disable(context.Background(), fixture.actor, projectRepositoryPluginID)
	if err != nil {
		t.Fatal(err)
	}
	if disabled.Enablement.Enabled || host.RuntimeStatus(projectRepositoryPluginID).State != RuntimeExited {
		t.Fatal("disable did not fence and stop the owned process")
	}
	if _, err := fixture.repository.Enable(context.Background(), fixture.actor, projectRepositoryPluginID, EnableRequest{
		ExpectedRevision: disabled.Enablement.Revision,
	}); err != nil {
		t.Fatal(err)
	}
	restarted, err := host.Start(context.Background(), fixture.actor, projectRepositoryPluginID)
	if err != nil {
		t.Fatal(err)
	}
	if restarted.SessionID == started.SessionID {
		t.Fatal("explicit restart reused the process generation")
	}
	fixture.now = fixture.now.Add(session.DefaultLeaseDuration + time.Second)
	if err := host.ReapExpired(context.Background()); err != nil {
		t.Fatal(err)
	}
	if host.RuntimeStatus(projectRepositoryPluginID).State != RuntimeExited {
		t.Fatal("expired service session left its owned process running")
	}
}

func TestHostShutdownHonorsCancelledDeadlineAndStillKills(t *testing.T) {
	fixture, host, _ := newHostFixture(t, false, true)
	if _, err := host.Start(context.Background(), fixture.actor, projectRepositoryPluginID); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	begin := time.Now()
	if err := host.Shutdown(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled shutdown error = %v", err)
	}
	if time.Since(begin) > 250*time.Millisecond {
		t.Fatalf("cancelled shutdown exceeded bound: %s", time.Since(begin))
	}
	waitProcessState(t, host, projectRepositoryPluginID, RuntimeExited)
}

func TestHostExitFenceFailsClosedAndRetriesDurably(t *testing.T) {
	fixture, host, paths := newHostFixture(t, true, false)
	if _, err := fixture.store.DB().Exec(`CREATE TRIGGER reject_service_fence
BEFORE DELETE ON plugin_service_current_sessions
BEGIN SELECT RAISE(ABORT, 'fence unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	_, _ = host.Start(context.Background(), fixture.actor, projectRepositoryPluginID)
	waitProcessState(t, host, projectRepositoryPluginID, RuntimeExited)
	document := readHostBootstrap(t, paths.bootstrap)
	credential := parseServiceCredential(t, document.SessionHandle)
	if _, err := fixture.repository.AuthenticateService(context.Background(), credential); !errors.Is(err, session.ErrSessionRevoked) {
		t.Fatalf("failed durable fence did not fail closed in memory: %v", err)
	}
	if _, err := fixture.store.DB().Exec("DROP TRIGGER reject_service_fence"); err != nil {
		t.Fatal(err)
	}
	if err := fixture.repository.ReapExpiredServiceSessions(context.Background()); err != nil {
		t.Fatal(err)
	}
	var status, code string
	if err := fixture.store.DB().QueryRow(`SELECT status, close_code FROM plugin_service_sessions
WHERE session_id = ?`, documentSessionID(t, fixture, document.ServiceID)).Scan(&status, &code); err != nil {
		t.Fatal(err)
	}
	if status != "revoked" || code != "process_exit" {
		t.Fatalf("retried durable fence status=%q code=%q", status, code)
	}
}

func TestServicePublicationIsAuthenticatedManifestBoundedAndFresh(t *testing.T) {
	fixture, host, paths := newHostFixture(t, false, false)
	mutateStatusManifest(t, fixture.manifest, func(document map[string]any) {

		document["operations"] = []any{map[string]any{
			"id": "fixture.echo", "version": 1, "description": "Echo text", "destructive": false,
			"allowed_callers": []string{"agent", "operator"},
			"input_schema":    map[string]any{"type": "object", "additionalProperties": false},
			"result_schema":   map[string]any{"type": "object", "additionalProperties": false},
		}}
	})
	selectTestBundle(t, fixture.registry, fixture.manifest)
	if _, err := host.Enable(context.Background(), fixture.actor, projectRepositoryPluginID, EnableRequest{
		ExpectedRevision: 1,
	}); err != nil {
		t.Fatal(err)
	}
	document := readHostBootstrap(t, paths.bootstrap)
	credential := parseServiceCredential(t, document.SessionHandle)
	status, err := host.Status(context.Background(), projectRepositoryPluginID)
	if err != nil || status.State != PluginStateInactive || status.ServiceAvailability != ServiceAvailabilityAwaitingHealth {
		t.Fatalf("awaiting-health plugin status = %#v, %v", status, err)
	}
	beforeEvents := queryPluginCount(t, fixture.store, "SELECT count(*) FROM durable_events")
	publication, err := host.PublishService(context.Background(), credential, document.ServiceID, ServicePublicationRequest{
		Ready: boolPointer(true), Operations: []PublishedOperation{{
			ID: "fixture.echo", Version: 1, AllowedCallers: []CallerRole{CallerOperator},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(publication.Operations) != 1 || len(publication.Operations[0].InputSchema) == 0 ||
		len(publication.Operations[0].AllowedCallers) != 1 || publication.Operations[0].AllowedCallers[0] != CallerOperator {
		t.Fatalf("bounded publication = %#v", publication)
	}
	status, err = host.Status(context.Background(), projectRepositoryPluginID)
	if err != nil || status.State != PluginStateActive || status.ServiceAvailability != ServiceAvailabilityReady {
		t.Fatalf("active plugin status = %#v, %v", status, err)
	}
	view, err := host.Service(context.Background(), document.ServiceID)
	if err != nil || !view.Fresh || view.Availability != ServiceAvailabilityReady ||
		view.EnablementRevision != 1 || len(view.Operations) != 1 {
		t.Fatalf("service view = %#v, %v", view, err)
	}
	mutateStatusManifest(t, fixture.manifest, func(document map[string]any) {
		operation := document["operations"].([]any)[0].(map[string]any)
		operation["version"] = float64(2)
		operation["description"] = "Replacement operation"
	})
	selectTestBundle(t, fixture.registry, fixture.manifest)
	fixture.now = fixture.now.Add(30 * time.Second)
	notReady, err := host.PublishService(context.Background(), credential, document.ServiceID, ServicePublicationRequest{
		Ready: boolPointer(false), Operations: []PublishedOperation{{
			ID: "fixture.echo", Version: 1, AllowedCallers: []CallerRole{CallerAgent},
		}},
	})
	if err != nil || notReady.Ready || notReady.Operations[0].Description != "Echo text" ||
		!notReady.SessionExpiresAt.After(publication.SessionExpiresAt) {
		t.Fatalf("activation-snapshot publication = %#v, %v", notReady, err)
	}
	view, err = host.Service(context.Background(), document.ServiceID)
	if err != nil || view.Availability != ServiceAvailabilityNotReady {
		t.Fatalf("not-ready service view = %#v, %v", view, err)
	}
	publication, err = host.PublishService(context.Background(), credential, document.ServiceID, ServicePublicationRequest{
		Ready: boolPointer(true), Operations: []PublishedOperation{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := queryPluginCount(t, fixture.store, "SELECT count(*) FROM durable_events"); got != beforeEvents+2 {
		t.Fatalf("health publications durable events: before=%d after=%d, want first ready and reset events", beforeEvents, got)
	}
	if _, err := host.PublishService(context.Background(), credential, document.ServiceID, ServicePublicationRequest{
		Ready: boolPointer(true), Operations: []PublishedOperation{{
			ID: "fixture.echo", Version: 1, AllowedCallers: []CallerRole{CallerRole("owner")},
		}},
	}); !errors.Is(err, ErrServicePublicationInvalid) {
		t.Fatalf("broadened catalog error = %v", err)
	}
	for name, request := range map[string]ServicePublicationRequest{
		"missing operations": {Ready: boolPointer(true)},
		"unknown operation": {Ready: boolPointer(true), Operations: []PublishedOperation{{
			ID: "fixture.unknown", Version: 1, AllowedCallers: []CallerRole{CallerAgent},
		}}},
		"wrong version": {Ready: boolPointer(true), Operations: []PublishedOperation{{
			ID: "fixture.echo", Version: 2, AllowedCallers: []CallerRole{CallerAgent},
		}}},
		"duplicate operation": {Ready: boolPointer(true), Operations: []PublishedOperation{
			{ID: "fixture.echo", Version: 1, AllowedCallers: []CallerRole{CallerAgent}},
			{ID: "fixture.echo", Version: 1, AllowedCallers: []CallerRole{CallerOperator}},
		}},
		"duplicate caller": {Ready: boolPointer(true), Operations: []PublishedOperation{{
			ID: "fixture.echo", Version: 1, AllowedCallers: []CallerRole{CallerAgent, CallerAgent},
		}}},
	} {
		if _, err := host.PublishService(context.Background(), credential, document.ServiceID, request); !errors.Is(err, ErrServicePublicationInvalid) {
			t.Fatalf("%s error = %v", name, err)
		}
	}
	if _, err := host.PublishService(context.Background(), credential,
		generatePluginTestID(t, "svc", 0x71), ServicePublicationRequest{Ready: boolPointer(true), Operations: []PublishedOperation{}},
	); !errors.Is(err, ErrEnablementForbidden) {
		t.Fatalf("cross-service publication error = %v", err)
	}
	if _, err := host.PublishService(context.Background(), credential, document.ServiceID, ServicePublicationRequest{
		Operations: []PublishedOperation{},
	}); !errors.Is(err, ErrServicePublicationInvalid) {
		t.Fatalf("missing ready error = %v", err)
	}
	fixture.now = publication.FreshUntil
	status, err = host.Status(context.Background(), projectRepositoryPluginID)
	if err != nil || status.State != PluginStateUnavailable || status.ServiceAvailability != ServiceAvailabilityStale {
		t.Fatalf("stale plugin status = %#v, %v", status, err)
	}
	view, err = host.Service(context.Background(), document.ServiceID)
	if err != nil || view.Fresh || view.Availability != ServiceAvailabilityStale {
		t.Fatalf("stale service view = %#v, %v", view, err)
	}
	if _, err := host.Stop(context.Background(), fixture.actor, projectRepositoryPluginID); err != nil {
		t.Fatal(err)
	}
	view, err = host.Service(context.Background(), document.ServiceID)
	if err != nil || view.RuntimeState != RuntimeExited ||
		view.Availability != ServiceAvailabilityOffline || len(view.Operations) != 0 {
		t.Fatalf("stopped service view = %#v, %v", view, err)
	}
	if _, err := host.PublishService(context.Background(), credential, document.ServiceID, ServicePublicationRequest{
		Ready: boolPointer(true), Operations: []PublishedOperation{},
	}); !errors.Is(err, session.ErrSessionRevoked) {
		t.Fatalf("stopped service publication error = %v", err)
	}
}

func boolPointer(value bool) *bool {
	return &value
}

func configurePublishedBindingManifest(t *testing.T, fixture *projectRepositoryFixture) {
	t.Helper()
	mutateStatusManifest(t, fixture.manifest, func(document map[string]any) {
		document["operations"] = []any{map[string]any{
			"id": "binding.read", "version": 1, "description": "Read one binding", "destructive": false,
			"allowed_callers": []any{"operator", "agent"},
			"input_schema":    map[string]any{"type": "object", "required": []any{"binding_id"}, "properties": map[string]any{"binding_id": map[string]any{"type": "string"}}},
			"result_schema": map[string]any{"type": "object", "required": []any{"service_generation", "resource_id", "resource_revision"}, "properties": map[string]any{
				"service_generation": map[string]any{"type": "integer", "minimum": 1}, "resource_id": map[string]any{"type": "string"}, "resource_revision": map[string]any{"type": "integer", "minimum": 1},
			}},
		}}
		document["published_resources"] = []any{map[string]any{
			"type": "binding", "id_pattern": `^.*$`, "max_active": 1000,
			"read_operation": map[string]any{"operation_id": "binding.read", "operation_version": 1, "id_field": "binding_id"},
		}}
	})
	selectTestBundle(t, fixture.registry, fixture.manifest)
}

func TestServiceChangeRateBucketChargesEveryChange(t *testing.T) {
	fixture, host, paths := newHostFixture(t, false, false)
	configurePublishedBindingManifest(t, fixture)
	fixture.repository.settings.UpdateForTest(func(s *settings.Settings) { s.ServiceChangeBurst = 3 })
	fixture.repository.settings.UpdateForTest(func(s *settings.Settings) { s.ServiceChangeRatePerS = 1 })
	if _, err := host.Start(context.Background(), fixture.actor, projectRepositoryPluginID); err != nil {
		t.Fatal(err)
	}
	document := readHostBootstrap(t, paths.bootstrap)
	credential := parseServiceCredential(t, document.SessionHandle)
	if _, err := host.PublishService(context.Background(), credential, document.ServiceID, ServicePublicationRequest{Ready: boolPointer(true), Operations: []PublishedOperation{{ID: "binding.read", Version: 1, AllowedCallers: []CallerRole{CallerOperator, CallerAgent}}}}); err != nil {
		t.Fatal(err)
	}
	batch := func(prefix string) ServiceChangesRequest {
		return ServiceChangesRequest{Changes: []ServiceChange{{ResourceType: "binding", ResourceID: prefix + "1", Revision: 1}, {ResourceType: "binding", ResourceID: prefix + "2", Revision: 1}}}
	}
	if _, err := host.PublishServiceChanges(context.Background(), credential, document.ServiceID, batch("a")); err != nil {
		t.Fatal(err)
	}
	if _, err := host.PublishServiceChanges(context.Background(), credential, document.ServiceID, batch("b")); err == nil {
		t.Fatal("second two-change batch passed with only one token remaining")
	} else {
		var limited *ServiceChangeRateLimited
		if !errors.As(err, &limited) || limited.RetryAfter != 1 {
			t.Fatalf("rate error = %v", err)
		}
	}
}

func TestServiceChangeBatchOverBurstIsTooLarge(t *testing.T) {
	fixture, host, paths := newHostFixture(t, false, false)
	configurePublishedBindingManifest(t, fixture)
	fixture.repository.settings.UpdateForTest(func(s *settings.Settings) { s.ServiceChangeBurst = 3 })
	fixture.repository.settings.UpdateForTest(func(s *settings.Settings) { s.ServiceChangeRatePerS = 1 })
	if _, err := host.Start(context.Background(), fixture.actor, projectRepositoryPluginID); err != nil {
		t.Fatal(err)
	}
	document := readHostBootstrap(t, paths.bootstrap)
	credential := parseServiceCredential(t, document.SessionHandle)
	if _, err := host.PublishService(context.Background(), credential, document.ServiceID, ServicePublicationRequest{Ready: boolPointer(true), Operations: []PublishedOperation{{ID: "binding.read", Version: 1, AllowedCallers: []CallerRole{CallerOperator, CallerAgent}}}}); err != nil {
		t.Fatal(err)
	}
	changes := make([]ServiceChange, 4)
	for i := range changes {
		changes[i] = ServiceChange{ResourceType: "binding", ResourceID: fmt.Sprintf("big-%d", i), Revision: 1}
	}
	_, err := host.PublishServiceChanges(context.Background(), credential, document.ServiceID, ServiceChangesRequest{Changes: changes})
	var tooLarge *ServiceChangeTooLarge
	if !errors.As(err, &tooLarge) || tooLarge.Burst != 3 || tooLarge.Count != 4 {
		t.Fatalf("burst+1 batch error = %v, want ServiceChangeTooLarge{Burst: 3, Count: 4}", err)
	}
	var limited *ServiceChangeRateLimited
	if errors.As(err, &limited) {
		t.Fatalf("burst+1 batch was answered as a rate limit: %v", err)
	}
	// The refusal spent nothing: a batch of exactly the burst is still admitted.
	if _, err := host.PublishServiceChanges(context.Background(), credential, document.ServiceID, ServiceChangesRequest{Changes: changes[:3]}); err != nil {
		t.Fatalf("burst-sized batch after the refusal: %v", err)
	}
}

func TestRefusedServiceChangeBatchesDoNotSpendTokens(t *testing.T) {
	fixture, host, paths := newHostFixture(t, false, false)
	configurePublishedBindingManifest(t, fixture)
	fixture.repository.settings.UpdateForTest(func(s *settings.Settings) { s.ServiceChangeBurst = 3 })
	fixture.repository.settings.UpdateForTest(func(s *settings.Settings) { s.ServiceChangeRatePerS = 1 })
	if _, err := host.Start(context.Background(), fixture.actor, projectRepositoryPluginID); err != nil {
		t.Fatal(err)
	}
	document := readHostBootstrap(t, paths.bootstrap)
	credential := parseServiceCredential(t, document.SessionHandle)
	if _, err := host.PublishService(context.Background(), credential, document.ServiceID, ServicePublicationRequest{Ready: boolPointer(true), Operations: []PublishedOperation{{ID: "binding.read", Version: 1, AllowedCallers: []CallerRole{CallerOperator, CallerAgent}}}}); err != nil {
		t.Fatal(err)
	}
	tokens := func() float64 {
		t.Helper()
		bucket := host.changeBuckets[document.ServiceID]
		if bucket.updated.IsZero() {
			return float64(fixture.repository.settings.Get().ServiceChangeBurst)
		}
		return bucket.tokens
	}
	assertFree := func(name string, request ServiceChangesRequest, serviceID string, want error) {
		t.Helper()
		if _, err := host.PublishServiceChanges(context.Background(), credential, serviceID, request); !errors.Is(err, want) {
			t.Fatalf("%s error = %v, want %v", name, err, want)
		}
		if got := tokens(); got != 3 {
			t.Fatalf("%s left %v tokens, want 3", name, got)
		}
	}
	assertFree("400", ServiceChangesRequest{}, document.ServiceID, ErrServiceChangeInvalid)
	assertFree("422", ServiceChangesRequest{Changes: []ServiceChange{{ResourceType: "undeclared", ResourceID: "x", Revision: 1}}}, document.ServiceID, ErrResourceTypeUndeclared)
	assertFree("403", ServiceChangesRequest{Changes: []ServiceChange{{ResourceType: "binding", ResourceID: "x", Revision: 1}}}, generatePluginTestID(t, "svc", 0x77), ErrServiceChangeFence)

	host.mu.Lock()
	process := host.processes[projectRepositoryPluginID]
	process.publication.Ready = false
	host.mu.Unlock()
	assertFree("409", ServiceChangesRequest{Changes: []ServiceChange{{ResourceType: "binding", ResourceID: "x", Revision: 1}}}, document.ServiceID, ErrServiceNotReady)
	host.mu.Lock()
	process.publication.Ready = true
	process.publishedResources[0].MaxActive = 0
	host.mu.Unlock()
	assertFree("409 quota", ServiceChangesRequest{Changes: []ServiceChange{{ResourceType: "binding", ResourceID: "quota", Revision: 1}}}, document.ServiceID, ErrResourceQuotaExceeded)
	host.mu.Lock()
	process.publishedResources[0].MaxActive = 1000
	host.mu.Unlock()

	valid := ServiceChangesRequest{Changes: []ServiceChange{
		{ResourceType: "binding", ResourceID: "a", Revision: 1},
		{ResourceType: "binding", ResourceID: "b", Revision: 1},
	}}
	if _, err := host.PublishServiceChanges(context.Background(), credential, document.ServiceID, valid); err != nil {
		t.Fatal(err)
	}
	if got := tokens(); got != 1 {
		t.Fatalf("valid batch left %v tokens, want 1", got)
	}
	if _, err := host.PublishServiceChanges(context.Background(), credential, document.ServiceID, ServiceChangesRequest{Changes: []ServiceChange{
		{ResourceType: "binding", ResourceID: "c", Revision: 1},
		{ResourceType: "binding", ResourceID: "d", Revision: 1},
	}}); err == nil {
		t.Fatal("two-change batch passed with one token")
	} else {
		var limited *ServiceChangeRateLimited
		if !errors.As(err, &limited) || limited.RetryAfter != 1 {
			t.Fatalf("rate error = %v", err)
		}
	}
	if got := tokens(); got != 1 {
		t.Fatalf("429 left %v tokens, want unchanged 1", got)
	}
}

func TestConcurrentServiceChangeAdmissionChargesOnlyTheCommittedBatch(t *testing.T) {
	fixture, host, paths := newHostFixture(t, false, false)
	configurePublishedBindingManifest(t, fixture)
	fixture.repository.settings.UpdateForTest(func(s *settings.Settings) { s.ServiceChangeBurst = 1 })
	fixture.repository.settings.UpdateForTest(func(s *settings.Settings) { s.ServiceChangeRatePerS = 1 })
	if _, err := host.Start(context.Background(), fixture.actor, projectRepositoryPluginID); err != nil {
		t.Fatal(err)
	}
	document := readHostBootstrap(t, paths.bootstrap)
	credential := parseServiceCredential(t, document.SessionHandle)
	if _, err := host.PublishService(context.Background(), credential, document.ServiceID, ServicePublicationRequest{Ready: boolPointer(true), Operations: []PublishedOperation{{ID: "binding.read", Version: 1, AllowedCallers: []CallerRole{CallerOperator, CallerAgent}}}}); err != nil {
		t.Fatal(err)
	}
	admitted, release := make(chan struct{}), make(chan struct{})
	var hold sync.Once
	host.afterServiceChangeAdmission = func() {
		hold.Do(func() { close(admitted); <-release })
	}
	first := make(chan error, 1)
	go func() {
		_, err := host.PublishServiceChanges(context.Background(), credential, document.ServiceID, ServiceChangesRequest{Changes: []ServiceChange{{ResourceType: "binding", ResourceID: "concurrent-a", Revision: 1}}})
		first <- err
	}()
	select {
	case <-admitted:
	case <-time.After(time.Second):
		t.Fatal("first batch did not reach the held post-admission write")
	}
	second := make(chan error, 1)
	go func() {
		_, err := host.PublishServiceChanges(context.Background(), credential, document.ServiceID, ServiceChangesRequest{Changes: []ServiceChange{{ResourceType: "binding", ResourceID: "concurrent-b", Revision: 1}}})
		second <- err
	}()
	select {
	case err := <-second:
		t.Fatalf("second batch completed before the first commit: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	close(release)
	if err := <-first; err != nil {
		t.Fatalf("first batch = %v", err)
	}
	var rate *ServiceChangeRateLimited
	if err := <-second; !errors.As(err, &rate) {
		t.Fatalf("overlapping second batch = %v, want rate limit", err)
	}
	if _, err := host.PublishServiceChanges(context.Background(), credential, document.ServiceID, ServiceChangesRequest{Changes: []ServiceChange{{ResourceType: "binding", ResourceID: "same-time-probe", Revision: 1}}}); err == nil {
		t.Fatal("capacity remained after one committed one-change batch")
	} else {
		var rate *ServiceChangeRateLimited
		if !errors.As(err, &rate) || rate.RetryAfter != 1 {
			t.Fatalf("same-time capacity probe = %v", err)
		}
	}
}

func TestServiceChangeCommitFailureRefundsRealBucket(t *testing.T) {
	fixture, host, paths := newHostFixture(t, false, false)
	configurePublishedBindingManifest(t, fixture)
	fixture.repository.settings.UpdateForTest(func(s *settings.Settings) { s.ServiceChangeBurst = 1 })
	fixture.repository.settings.UpdateForTest(func(s *settings.Settings) { s.ServiceChangeRatePerS = 1 })
	if _, err := host.Start(context.Background(), fixture.actor, projectRepositoryPluginID); err != nil {
		t.Fatal(err)
	}
	document := readHostBootstrap(t, paths.bootstrap)
	credential := parseServiceCredential(t, document.SessionHandle)
	if _, err := host.PublishService(context.Background(), credential, document.ServiceID, ServicePublicationRequest{Ready: boolPointer(true), Operations: []PublishedOperation{{ID: "binding.read", Version: 1, AllowedCallers: []CallerRole{CallerOperator, CallerAgent}}}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	host.afterServiceChangeAdmission = cancel
	request := ServiceChangesRequest{Changes: []ServiceChange{{ResourceType: "binding", ResourceID: "commit-failure", Revision: 1}}}
	if _, err := host.PublishServiceChanges(ctx, credential, document.ServiceID, request); err == nil {
		t.Fatal("canceled post-admission write unexpectedly committed")
	}
	fixture.repository.mu.Lock()
	bucket := host.changeBuckets[document.ServiceID]
	fixture.repository.mu.Unlock()
	if bucket.updated.IsZero() || !bucket.updated.Equal(fixture.now) || bucket.tokens != 1 {
		t.Fatalf("failed commit bucket = %+v, want one token at %s", bucket, fixture.now)
	}
	host.afterServiceChangeAdmission = nil
	if _, err := host.PublishServiceChanges(context.Background(), credential, document.ServiceID, request); err != nil {
		t.Fatalf("refunded capacity could not publish at the same fake time: %v", err)
	}
}

func TestReadyMissingPublishedReadOperationHasNoLifecycleEffects(t *testing.T) {
	fixture, host, paths := newHostFixture(t, false, false)
	configurePublishedBindingManifest(t, fixture)
	if _, err := host.Start(context.Background(), fixture.actor, projectRepositoryPluginID); err != nil {
		t.Fatal(err)
	}
	first := readHostBootstrap(t, paths.bootstrap)
	if _, err := host.Stop(context.Background(), fixture.actor, projectRepositoryPluginID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.DB().Exec(`INSERT INTO service_resources(service_id,resource_type,resource_id,revision,tombstone,retired,sequence,updated_at_us) VALUES(?, 'binding', 'old', 1, 0, 0, 1, ?)`, first.ServiceID, fixture.now.UnixMicro()); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(paths.bootstrap); err != nil {
		t.Fatal(err)
	}
	if _, err := host.Start(context.Background(), fixture.actor, projectRepositoryPluginID); err != nil {
		t.Fatal(err)
	}
	document := readHostBootstrap(t, paths.bootstrap)
	credential := parseServiceCredential(t, document.SessionHandle)
	readyBefore := queryPluginCount(t, fixture.store, `SELECT count(*) FROM durable_events WHERE affected_entity_id='`+document.ServiceID+`' AND lifecycle_state='ready'`)
	resetBefore := queryPluginCount(t, fixture.store, `SELECT count(*) FROM durable_events WHERE affected_entity_id='`+document.ServiceID+`' AND event_type='service.resources.reset'`)
	if _, err := host.PublishService(context.Background(), credential, document.ServiceID, ServicePublicationRequest{Ready: boolPointer(true), Operations: []PublishedOperation{}}); !errors.Is(err, ErrPublishedReadMissing) {
		t.Fatalf("missing read operation error = %v", err)
	}
	var ready, reset, retired int
	if err := fixture.store.DB().QueryRow(`SELECT count(*) FROM durable_events WHERE affected_entity_id=? AND lifecycle_state='ready'`, document.ServiceID).Scan(&ready); err != nil {
		t.Fatal(err)
	}
	if err := fixture.store.DB().QueryRow(`SELECT count(*) FROM durable_events WHERE affected_entity_id=? AND event_type='service.resources.reset'`, document.ServiceID).Scan(&reset); err != nil {
		t.Fatal(err)
	}
	if err := fixture.store.DB().QueryRow(`SELECT retired FROM service_resources WHERE service_id=? AND resource_id='old'`, document.ServiceID).Scan(&retired); err != nil {
		t.Fatal(err)
	}
	if ready != readyBefore || reset != resetBefore || retired != 0 {
		t.Fatalf("missing-read ready had effects: ready=%d/%d reset=%d/%d retired=%d", readyBefore, ready, resetBefore, reset, retired)
	}
}

func TestHostLifecycleEdgesPersistOnce(t *testing.T) {
	fixture, host, paths := newHostFixture(t, false, false)
	if _, err := host.Start(context.Background(), fixture.actor, projectRepositoryPluginID); err != nil {
		t.Fatal(err)
	}
	document := readHostBootstrap(t, paths.bootstrap)
	credential := parseServiceCredential(t, document.SessionHandle)
	publication, err := host.PublishService(context.Background(), credential, document.ServiceID, ServicePublicationRequest{Ready: boolPointer(true), Operations: []PublishedOperation{}})
	if err != nil {
		t.Fatal(err)
	}
	fixture.now = publication.FreshUntil
	if err := host.ReapExpired(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := host.ReapExpired(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := queryPluginCount(t, fixture.store, `SELECT count(*) FROM durable_events WHERE lifecycle_state='stale'`); got != 1 {
		t.Fatalf("stale events = %d, want one per edge", got)
	}
	if _, err := host.Stop(context.Background(), fixture.actor, projectRepositoryPluginID); err != nil {
		t.Fatal(err)
	}
	if got := queryPluginCount(t, fixture.store, `SELECT count(*) FROM durable_events WHERE lifecycle_state='exited'`); got != 1 {
		t.Fatalf("exited events = %d", got)
	}
}

func TestUnexpectedHostExitPersistsCrashed(t *testing.T) {
	fixture, host, _ := newHostFixture(t, true, false)
	if _, err := host.Start(context.Background(), fixture.actor, projectRepositoryPluginID); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if queryPluginCount(t, fixture.store, `SELECT count(*) FROM durable_events WHERE lifecycle_state='crashed'`) == 1 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("crashed lifecycle event was not persisted by host wait")
}

type hostTestPaths struct {
	bootstrap, environment, arguments, starts, socket string
}

func newHostFixture(t *testing.T, exitAfterBootstrap, ignoreTerm bool) (*projectRepositoryFixture, *Host, hostTestPaths) {
	t.Helper()
	fixture := newProjectRepositoryFixture(t)
	if _, err := fixture.repository.Enable(context.Background(), fixture.actor, projectRepositoryPluginID, EnableRequest{}); err != nil {
		t.Fatal(err)
	}
	directory := filepath.Dir(fixture.manifest)
	executable := filepath.Join(directory, "fixture-service")
	root := t.TempDir()
	paths := hostTestPaths{
		bootstrap: filepath.Join(root, "bootstrap.json"), environment: filepath.Join(root, "environment.txt"),
		arguments: filepath.Join(root, "arguments.txt"), starts: filepath.Join(root, "starts.txt"),
		socket: filepath.Join(root, "teamup.sock"),
	}
	script := `#!/bin/sh
cat <&3 > "$1"
env > "$2"
: > "$3"
for argument in "$@"; do printf '%s\n' "$argument" >> "$TEAMUP_TEST_ARGUMENTS_FILE"; done
printf 'started\n' >> "$4"
if [ "$5" = "exit" ]; then exit 0; fi
if [ "$6" = "ignore-term" ]; then trap '' TERM; else trap 'exit 0' TERM; fi
while :; do sleep 1; done
`
	script = strings.ReplaceAll(script, "$TEAMUP_TEST_ARGUMENTS_FILE", "$3")
	if err := os.WriteFile(executable, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	exitMode, termMode := "hold", "handle-term"
	if exitAfterBootstrap {
		exitMode = "exit"
	}
	if ignoreTerm {
		termMode = "ignore-term"
	}
	mutateStatusManifest(t, fixture.manifest, func(document map[string]any) {
		document["entrypoint"].(map[string]any)["arguments"] = []string{
			paths.bootstrap, paths.environment, paths.arguments, paths.starts, exitMode, termMode,
		}
	})
	selectTestBundle(t, fixture.registry, fixture.manifest)
	t.Setenv("TEAMUP_TEST_AMBIENT_SECRET", "ambient-plugin-secret")
	host, err := NewHost(fixture.repository, HostConfig{
		ProjectID: fixture.store.ProjectID(), SocketPath: paths.socket,
		StopGrace: 25 * time.Millisecond, BootstrapTimeout: time.Second,
		Now: func() time.Time { return fixture.now },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = host.Shutdown(ctx)
	})
	return fixture, host, paths
}

func readHostBootstrap(t *testing.T, path string) bootstrapDocument {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path)
		if err == nil {
			var document bootstrapDocument
			if err := json.Unmarshal(data, &document); err == nil {
				return document
			} else {
				lastErr = err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("read captured bootstrap: %v", err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("decode captured bootstrap before deadline: %v", lastErr)
	return bootstrapDocument{}
}

func waitReadFile(t *testing.T, path string) string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		data, err := os.ReadFile(path)
		if err == nil {
			return string(data)
		}
		if !errors.Is(err, os.ErrNotExist) || time.Now().After(deadline) {
			t.Fatalf("read process fixture %s: %v", path, err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func waitProcessState(t *testing.T, host *Host, pluginID string, expected RuntimeState) ProcessStatus {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		status := host.RuntimeStatus(pluginID)
		if status.State == expected {
			return status
		}
		if time.Now().After(deadline) {
			t.Fatalf("process state = %s, want %s", status.State, expected)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func parseServiceCredential(t *testing.T, value string) session.Credential {
	t.Helper()
	header := make(http.Header)
	header.Set("Authorization", session.AuthorizationScheme+" "+value)
	credential, err := session.ParseAuthorizationHeader(header)
	if err != nil {
		t.Fatal(err)
	}
	return credential
}

func documentSessionID(t *testing.T, fixture *projectRepositoryFixture, serviceID string) string {
	t.Helper()
	var sessionID string
	if err := fixture.store.DB().QueryRow(`SELECT session_id FROM plugin_service_sessions
WHERE service_id = ? ORDER BY issued_at_us DESC LIMIT 1`, serviceID).Scan(&sessionID); err != nil {
		t.Fatal(err)
	}
	return sessionID
}

func TestBootstrapEnvironmentPassesTheHostStreamHoldOnlyWithTestCommands(t *testing.T) {
	base := []string{"HOME=/home/test", "TEAMUP_TEST_HOLD_HOST_STREAM=/hold"}
	if joined := strings.Join(bootstrapEnvironment(base), "\n"); strings.Contains(joined, "TEAMUP_TEST") {
		t.Fatalf("a test variable reached the host without test commands: %q", joined)
	}
	joined := strings.Join(bootstrapEnvironment(append([]string{"TEAMUP_ENABLE_TEST_COMMANDS=1"}, base...)), "\n")
	for _, expected := range []string{"TEAMUP_ENABLE_TEST_COMMANDS=1", "TEAMUP_TEST_HOLD_HOST_STREAM=/hold"} {
		if !strings.Contains(joined, expected) {
			t.Fatalf("host environment omitted %q: %q", expected, joined)
		}
	}
}
