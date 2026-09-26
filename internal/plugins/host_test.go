//go:build linux

package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/session"
)

func TestEnsurePluginConfigActiveCreatesOnlyPrivateOwnedTree(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(root, ".teamup")
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	active := filepath.Join(state, "plugin-config", "teamup.session-manager", "active")
	if err := ensurePluginConfigActive(root, "teamup.session-manager", active); err != nil {
		t.Fatal(err)
	}
	if err := ensurePluginConfigActive(root, "teamup.session-manager", active); err != nil {
		t.Fatalf("idempotent active directory: %v", err)
	}
	for _, directory := range []string{filepath.Dir(filepath.Dir(active)), filepath.Dir(active), active} {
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
	if err := ensurePluginConfigActive(root, "teamup.session-manager", active); err == nil {
		t.Fatal("followed symlinked active configuration")
	}
}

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

func TestBootstrapEnvironmentPreservesCodexHomeButNotAmbientTeamupValues(t *testing.T) {
	environment := bootstrapEnvironment([]string{
		"HOME=/home/test", "PATH=/bin", "CODEX_HOME=/private/codex",
		"TEAMUP_FIXTURE_SECRET=do-not-pass", bootstrapFDEnvironment + "=99",
	})
	joined := strings.Join(environment, "\n")
	for _, expected := range []string{"HOME=/home/test", "PATH=/bin", "CODEX_HOME=/private/codex", bootstrapFDEnvironment + "=3"} {
		if !strings.Contains(joined, expected) {
			t.Fatalf("bootstrap environment omitted %q: %q", expected, environment)
		}
	}
	if strings.Contains(joined, "TEAMUP_FIXTURE_SECRET") || strings.Contains(joined, bootstrapFDEnvironment+"=99") {
		t.Fatalf("bootstrap environment retained an ambient Teamup value: %q", environment)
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

func TestHostDisableSerializesWithProcessStart(t *testing.T) {
	fixture, host, _ := newHostFixture(t, StartupManual, false, false)
	reachedStart := make(chan struct{})
	releaseStart := make(chan struct{})
	startCommand := host.startCommand
	host.startCommand = func(command *exec.Cmd) error {
		close(reachedStart)
		<-releaseStart
		return startCommand(command)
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
	case <-reachedStart:
	case <-time.After(time.Second):
		t.Fatal("start did not reach the process boundary")
	}
	type disableResult struct {
		result EnablementResult
		err    error
	}
	disabled := make(chan disableResult, 1)
	go func() {
		result, err := host.Disable(context.Background(), fixture.actor, projectRepositoryPluginID)
		disabled <- disableResult{result: result, err: err}
	}()
	select {
	case result := <-disabled:
		t.Fatalf("disable overtook an issued but unpublished launch: %#v", result)
	case <-time.After(25 * time.Millisecond):
	}
	close(releaseStart)
	start := <-started
	if start.err != nil || start.status.State != RuntimeRunning {
		t.Fatalf("serialized start = %#v, %v", start.status, start.err)
	}
	disable := <-disabled
	if disable.err != nil || disable.result.Enablement.Enabled {
		t.Fatalf("serialized disable = %#v, %v", disable.result, disable.err)
	}
	if status := host.RuntimeStatus(projectRepositoryPluginID); status.State != RuntimeExited || status.Generation != start.status.Generation {
		t.Fatalf("disable left launched generation = %#v", status)
	}
	var sessionStatus, closeCode string
	if err := fixture.store.DB().QueryRow(
		"SELECT status, close_code FROM plugin_service_sessions WHERE session_id = ?", start.status.SessionID,
	).Scan(&sessionStatus, &closeCode); err != nil {
		t.Fatal(err)
	}
	if sessionStatus != string(session.StatusRevoked) || closeCode != "plugin_disabled" {
		t.Fatalf("disabled launch session status=%q close_code=%q", sessionStatus, closeCode)
	}
}

func TestHostLifecycleMutationsSerializeWithProcessStart(t *testing.T) {
	t.Run("restart", func(t *testing.T) {
		fixture, host, _ := newHostFixture(t, StartupManual, false, false)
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
		restarted := make(chan struct {
			status ProcessStatus
			err    error
		}, 1)
		go func() {
			status, err := host.Restart(context.Background(), fixture.actor, projectRepositoryPluginID)
			restarted <- struct {
				status ProcessStatus
				err    error
			}{status: status, err: err}
		}()
		assertHostMutationBlocked(t, restarted, "restart")
		close(releaseStart)
		first := <-started
		if first.err != nil || first.status.State != RuntimeRunning {
			t.Fatalf("initial start = %#v, %v", first.status, first.err)
		}
		second := <-restarted
		if second.err != nil || second.status.State != RuntimeRunning || second.status.Generation <= first.status.Generation {
			t.Fatalf("serialized restart = %#v, %v; first=%#v", second.status, second.err, first.status)
		}
		if final := host.RuntimeStatus(projectRepositoryPluginID); final.Generation != second.status.Generation || final.State != RuntimeRunning {
			t.Fatalf("restart final status = %#v", final)
		}
	})

	t.Run("shutdown", func(t *testing.T) {
		fixture, host, _ := newHostFixture(t, StartupManual, false, false)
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
		fixture, host, _ := newHostFixture(t, StartupManual, false, false)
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
		if final := host.RuntimeStatus(projectRepositoryPluginID); final.Generation != start.status.Generation || final.State != RuntimeRunning {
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
		ExpectedRevision: disabled.Enablement.Revision, ApprovedPermissions: projectRepositoryPermissions(),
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

func TestServicePublicationIsAuthenticatedManifestBoundedAndFresh(t *testing.T) {
	fixture, host, paths := newHostFixture(t, StartupManual, false, false)
	mutateStatusManifest(t, fixture.manifest, func(document map[string]any) {
		document["requested_permissions"] = []string{"service.commands", "service.publish"}
		document["operations"] = []any{map[string]any{
			"id": "fixture.echo", "version": 1, "description": "Echo text", "destructive": false,
			"allowed_callers": []string{"agent", "operator"},
			"input_schema":    map[string]any{"type": "object", "additionalProperties": false},
			"result_schema":   map[string]any{"type": "object", "additionalProperties": false},
		}}
	})
	if _, err := fixture.registry.Register(context.Background(), fixture.manifest, false); err != nil {
		t.Fatal(err)
	}
	if _, err := host.Enable(context.Background(), fixture.actor, projectRepositoryPluginID, EnableRequest{
		ExpectedRevision: 1, ApprovedPermissions: []Permission{PermissionServiceCommands, PermissionServicePublish},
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
		view.EnablementRevision != 2 || len(view.Operations) != 1 {
		t.Fatalf("service view = %#v, %v", view, err)
	}
	mutateStatusManifest(t, fixture.manifest, func(document map[string]any) {
		operation := document["operations"].([]any)[0].(map[string]any)
		operation["version"] = float64(2)
		operation["description"] = "Replacement operation"
	})
	if _, err := fixture.registry.Register(context.Background(), fixture.manifest, false); err != nil {
		t.Fatal(err)
	}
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
	if got := queryPluginCount(t, fixture.store, "SELECT count(*) FROM durable_events"); got != beforeEvents {
		t.Fatalf("health publications appended durable events: before=%d after=%d", beforeEvents, got)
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

type hostTestPaths struct {
	bootstrap, environment, arguments, starts, socket string
}

func newHostFixture(t *testing.T, startup StartupMode, exitAfterBootstrap, ignoreTerm bool) (*projectRepositoryFixture, *Host, hostTestPaths) {
	t.Helper()
	fixture := newProjectRepositoryFixture(t)
	if _, err := fixture.repository.Enable(context.Background(), fixture.actor, projectRepositoryPluginID, EnableRequest{
		ApprovedPermissions: projectRepositoryPermissions(),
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
	if _, err := fixture.registry.Register(context.Background(), fixture.manifest, false); err != nil {
		t.Fatal(err)
	}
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
