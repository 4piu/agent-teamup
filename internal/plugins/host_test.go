//go:build linux

package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/session"
)

func TestHostPassesSecretOnlyThroughInheritedBootstrapAndStopsOwnedProcess(t *testing.T) {
	fixture, host, paths := newHostFixture(t, StartupManual, false, false)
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
	environment := waitReadFile(t, paths.environment)
	arguments := waitReadFile(t, paths.arguments)
	if !strings.Contains(environment, bootstrapFDEnvironment+"=3") ||
		strings.Contains(environment, document.SessionHandle) || strings.Contains(arguments, document.SessionHandle) ||
		strings.Contains(environment, "ambient-plugin-secret") {
		t.Fatal("credential escaped the inherited bootstrap pipe")
	}
	credential := parseServiceCredential(t, document.SessionHandle)
	if _, err := fixture.repository.AuthenticateService(context.Background(), credential, PermissionServicePublish); err != nil {
		t.Fatalf("authenticate running service: %v", err)
	}
	stopped, err := host.Stop(context.Background(), fixture.actor, projectRepositoryPluginID)
	if err != nil {
		t.Fatal(err)
	}
	if stopped.State != RuntimeExited || stopped.Generation != status.Generation {
		t.Fatalf("stopped process = %#v", stopped)
	}
	if _, err := fixture.repository.AuthenticateService(context.Background(), credential, ""); !errors.Is(err, session.ErrSessionRevoked) {
		t.Fatalf("stopped credential authentication = %v", err)
	}
}

func TestHostKillsUncooperativeOwnedProcessWithinGrace(t *testing.T) {
	fixture, host, _ := newHostFixture(t, StartupManual, false, true)
	started, err := host.Start(context.Background(), fixture.actor, projectRepositoryPluginID)
	if err != nil {
		t.Fatal(err)
	}
	begin := time.Now()
	stopped, err := host.Stop(context.Background(), fixture.actor, projectRepositoryPluginID)
	if err != nil {
		t.Fatal(err)
	}
	if stopped.State != RuntimeExited || stopped.Generation != started.Generation || time.Since(begin) > time.Second {
		t.Fatalf("forced stop = %#v after %s", stopped, time.Since(begin))
	}
	if stopped.LastFailure != "" {
		t.Fatalf("expected stop recorded failure %q", stopped.LastFailure)
	}
}

func TestHostAutomaticStartAttemptsOnceAndExplicitStartStillWorks(t *testing.T) {
	fixture, host, paths := newHostFixture(t, StartupWithProject, true, false)
	if failures := host.StartAutomatic(context.Background()); len(failures) != 0 {
		t.Fatalf("automatic start failures = %v", failures)
	}
	waitProcessState(t, host, projectRepositoryPluginID, RuntimeExited)
	if failures := host.StartAutomatic(context.Background()); len(failures) != 0 {
		t.Fatalf("second automatic start failures = %v", failures)
	}
	if starts := strings.Count(waitReadFile(t, paths.starts), "started\n"); starts != 1 {
		t.Fatalf("automatic process starts = %d, want 1", starts)
	}
	if _, err := host.Start(context.Background(), fixture.actor, projectRepositoryPluginID); err != nil {
		t.Fatal(err)
	}
	waitProcessState(t, host, projectRepositoryPluginID, RuntimeExited)
	if starts := strings.Count(waitReadFile(t, paths.starts), "started\n"); starts != 2 {
		t.Fatalf("starts after explicit launch = %d, want 2", starts)
	}
}

func TestHostAutomaticStartFailureIsVisibleAndNotRetried(t *testing.T) {
	fixture, host, _ := newHostFixture(t, StartupWithProject, false, false)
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
	if failures := host.StartAutomatic(context.Background()); len(failures) != 0 {
		t.Fatalf("automatic attempt was retried: %v", failures)
	}
}

func TestHostConcurrentStartHasOneOwnedGeneration(t *testing.T) {
	fixture, host, _ := newHostFixture(t, StartupManual, false, false)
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
		case errors.Is(err, ErrProcessAlreadyRunning):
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

func TestHostForegroundRunCancellationStopsExactGeneration(t *testing.T) {
	fixture, host, paths := newHostFixture(t, StartupManual, false, true)
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		_, err := host.Run(ctx, fixture.actor, projectRepositoryPluginID)
		result <- err
	}()
	_ = readHostBootstrap(t, paths.bootstrap)
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("foreground cancellation error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("foreground run did not stop after cancellation")
	}
	waitProcessState(t, host, projectRepositoryPluginID, RuntimeExited)
}

func TestHostDisableAndLeaseExpiryStopOwnedProcesses(t *testing.T) {
	fixture, host, _ := newHostFixture(t, StartupManual, false, false)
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
		ExpectedRevision: disabled.Enablement.Revision, StartupMode: StartupManual,
		ApprovedPermissions: projectRepositoryPermissions(),
	}); err != nil {
		t.Fatal(err)
	}
	restarted, err := host.Start(context.Background(), fixture.actor, projectRepositoryPluginID)
	if err != nil {
		t.Fatal(err)
	}
	if restarted.Generation == started.Generation {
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
	fixture, host, _ := newHostFixture(t, StartupManual, false, true)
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
	fixture, host, paths := newHostFixture(t, StartupManual, true, false)
	if _, err := fixture.store.DB().Exec(`CREATE TRIGGER reject_service_fence
BEFORE DELETE ON plugin_service_current_sessions
BEGIN SELECT RAISE(ABORT, 'fence unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	_, _ = host.Start(context.Background(), fixture.actor, projectRepositoryPluginID)
	waitProcessState(t, host, projectRepositoryPluginID, RuntimeExited)
	document := readHostBootstrap(t, paths.bootstrap)
	credential := parseServiceCredential(t, document.SessionHandle)
	if _, err := fixture.repository.AuthenticateService(context.Background(), credential, ""); !errors.Is(err, session.ErrSessionRevoked) {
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

type hostTestPaths struct {
	bootstrap, environment, arguments, starts, socket string
}

func newHostFixture(t *testing.T, startup StartupMode, exitAfterBootstrap, ignoreTerm bool) (*projectRepositoryFixture, *Host, hostTestPaths) {
	t.Helper()
	fixture := newProjectRepositoryFixture(t)
	if _, err := fixture.repository.Enable(context.Background(), fixture.actor, projectRepositoryPluginID, EnableRequest{
		StartupMode: startup, ApprovedPermissions: projectRepositoryPermissions(),
	}); err != nil {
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
	t.Setenv("TEAMUP_TEST_AMBIENT_SECRET", "ambient-plugin-secret")
	host, err := NewHost(fixture.repository, HostConfig{
		ProjectID: fixture.store.ProjectID(), SocketPath: paths.socket,
		StopGrace: 25 * time.Millisecond, BootstrapTimeout: time.Second,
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
	data := []byte(waitReadFile(t, path))
	var document bootstrapDocument
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatalf("decode captured bootstrap: %v", err)
	}
	return document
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
