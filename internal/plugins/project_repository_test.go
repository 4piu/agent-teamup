package plugins

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/storage"
)

const projectRepositoryPluginID = "fixture.service"

type projectRepositoryFixture struct {
	store          *storage.Store
	registry       *Registry
	repository     *ProjectRepository
	actor          session.Session
	manifest       string
	now            time.Time
	durableChanges int
}

type projectRepositoryClock func() time.Time

func (clock projectRepositoryClock) Now() time.Time { return clock() }

func TestProjectRepositoryEnableCASActivityAndStableTombstone(t *testing.T) {
	fixture := newProjectRepositoryFixture(t)
	ctx := context.Background()

	created, err := fixture.repository.Enable(ctx, fixture.actor, projectRepositoryPluginID, EnableRequest{
		ExpectedRevision: 0, StartupMode: StartupManual, ApprovedPermissions: projectRepositoryPermissions(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !created.Changed || created.Enablement.Revision != 1 || created.Enablement.ServiceID == "" || !created.Enablement.Enabled {
		t.Fatalf("created enablement = %#v", created)
	}
	serviceID := created.Enablement.ServiceID
	if got := activityCount(t, fixture.store); got != 1 {
		t.Fatalf("activity count = %d, want 1", got)
	}

	replayed, err := fixture.repository.Enable(ctx, fixture.actor, projectRepositoryPluginID, EnableRequest{
		ExpectedRevision: 1, StartupMode: StartupManual, ApprovedPermissions: projectRepositoryPermissions(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if replayed.Changed || replayed.Enablement.Revision != 1 || !replayed.Enablement.UpdatedAt.Equal(created.Enablement.UpdatedAt) {
		t.Fatalf("idempotent enable = %#v", replayed)
	}
	if _, err := fixture.repository.Enable(ctx, fixture.actor, projectRepositoryPluginID, EnableRequest{
		ExpectedRevision: 0, StartupMode: StartupManual, ApprovedPermissions: projectRepositoryPermissions(),
	}); !errors.Is(err, ErrEnablementRevisionConflict) {
		t.Fatalf("stale enable error = %v", err)
	}

	fixture.now = fixture.now.Add(time.Second)
	disabled, err := fixture.repository.Disable(ctx, fixture.actor, projectRepositoryPluginID)
	if err != nil {
		t.Fatal(err)
	}
	if !disabled.Changed || disabled.Enablement.Enabled || disabled.Enablement.Revision != 2 ||
		disabled.Enablement.ServiceID != serviceID || disabled.Enablement.DisabledAt.IsZero() {
		t.Fatalf("disabled enablement = %#v", disabled)
	}
	replayedDisable, err := fixture.repository.Disable(ctx, fixture.actor, projectRepositoryPluginID)
	if err != nil || replayedDisable.Changed || replayedDisable.Enablement.Revision != 2 {
		t.Fatalf("idempotent disable = %#v, %v", replayedDisable, err)
	}

	fixture.now = fixture.now.Add(time.Second)
	reenabled, err := fixture.repository.Enable(ctx, fixture.actor, projectRepositoryPluginID, EnableRequest{
		ExpectedRevision: 2, StartupMode: StartupWithProject, ApprovedPermissions: projectRepositoryPermissions(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reenabled.Changed || reenabled.Enablement.Revision != 3 ||
		reenabled.Enablement.ServiceID != serviceID || !reenabled.Enablement.Enabled {
		t.Fatalf("reenabled enablement = %#v", reenabled)
	}
	if got := activityCount(t, fixture.store); got != 3 {
		t.Fatalf("activity count = %d, want 3", got)
	}
	var actions string
	if err := fixture.store.DB().QueryRow(`SELECT group_concat(action, ',') FROM (
SELECT action FROM activity_records ORDER BY occurred_at_us, rowid)`).Scan(&actions); err != nil {
		t.Fatal(err)
	}
	if actions != "plugin.enable,plugin.disable,plugin.enable" {
		t.Fatalf("activity actions = %q", actions)
	}
	var events int
	if err := fixture.store.DB().QueryRow(
		"SELECT count(*) FROM durable_events WHERE event_type = 'service.enablement.updated'",
	).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if events != 3 {
		t.Fatalf("service enablement event count = %d, want 3", events)
	}
	if fixture.durableChanges != 3 {
		t.Fatalf("durable change notifications = %d, want 3", fixture.durableChanges)
	}
}

func TestProjectRepositoryRejectsPermissionApprovalDrift(t *testing.T) {
	fixture := newProjectRepositoryFixture(t)
	mutateStatusManifest(t, fixture.manifest, func(document map[string]any) {
		document["requested_permissions"] = []string{"service.publish", "events.read"}
	})
	if _, err := fixture.registry.Register(context.Background(), fixture.manifest, false); err != nil {
		t.Fatal(err)
	}
	_, err := fixture.repository.Enable(context.Background(), fixture.actor, projectRepositoryPluginID, EnableRequest{
		StartupMode: StartupManual, ApprovedPermissions: projectRepositoryPermissions(),
	})
	if !errors.Is(err, ErrEnablementApprovalConflict) {
		t.Fatalf("permission drift error = %v", err)
	}
	if _, err := fixture.repository.Get(context.Background(), projectRepositoryPluginID); !errors.Is(err, ErrEnablementNotFound) {
		t.Fatalf("permission drift created enablement: %v", err)
	}
}

func TestProjectRepositoryCanonicalizesConfigAndRejectsInvalidPaths(t *testing.T) {
	fixture := newProjectRepositoryFixture(t)
	target := filepath.Join(t.TempDir(), "plugin-config.json")
	if err := os.WriteFile(target, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "config-link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	result, err := fixture.repository.Enable(context.Background(), fixture.actor, projectRepositoryPluginID, EnableRequest{
		ExpectedRevision: 0, StartupMode: StartupManual, ConfigPath: link, ApprovedPermissions: projectRepositoryPermissions(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Enablement.ConfigPath != target {
		t.Fatalf("config path = %q, want canonical %q", result.Enablement.ConfigPath, target)
	}

	other := newProjectRepositoryFixture(t)
	if _, err := other.repository.Enable(context.Background(), other.actor, projectRepositoryPluginID, EnableRequest{
		StartupMode: StartupManual, ConfigPath: "relative.json", ApprovedPermissions: projectRepositoryPermissions(),
	}); err == nil {
		t.Fatal("relative config path was accepted")
	}
	if _, err := other.repository.Enable(context.Background(), other.actor, projectRepositoryPluginID, EnableRequest{
		StartupMode: StartupManual, ConfigPath: filepath.Join(t.TempDir(), "missing.json"), ApprovedPermissions: projectRepositoryPermissions(),
	}); err == nil {
		t.Fatal("missing config path was accepted")
	}
}

func TestProjectRepositoryRequiresCurrentOperatorAndHonorsDrain(t *testing.T) {
	fixture := newProjectRepositoryFixture(t)
	wrongRole := fixture.actor
	wrongRole.Role = session.RoleAgent
	if _, err := fixture.repository.Enable(context.Background(), wrongRole, projectRepositoryPluginID, EnableRequest{
		StartupMode: StartupManual, ApprovedPermissions: projectRepositoryPermissions(),
	}); !errors.Is(err, ErrEnablementForbidden) {
		t.Fatalf("wrong-role error = %v", err)
	}
	if _, err := fixture.store.DB().Exec(`UPDATE logical_sessions
SET status = 'revoked', closed_at_us = ?, close_code = 'test-revoked'
WHERE session_id = ?`, fixture.now.UnixMicro(), fixture.actor.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repository.Enable(context.Background(), fixture.actor, projectRepositoryPluginID, EnableRequest{
		StartupMode: StartupManual, ApprovedPermissions: projectRepositoryPermissions(),
	}); !errors.Is(err, ErrEnablementForbidden) {
		t.Fatalf("revoked durable session error = %v", err)
	}
	if !fixture.repository.BeginDrain() || fixture.repository.BeginDrain() {
		t.Fatal("unexpected drain transition results")
	}
	if _, err := fixture.repository.Enable(context.Background(), fixture.actor, projectRepositoryPluginID, EnableRequest{
		StartupMode: StartupManual, ApprovedPermissions: projectRepositoryPermissions(),
	}); !errors.Is(err, ErrEnablementDraining) {
		t.Fatalf("enable while draining error = %v", err)
	}
	if _, err := fixture.repository.Disable(context.Background(), fixture.actor, projectRepositoryPluginID); !errors.Is(err, ErrEnablementDraining) {
		t.Fatalf("disable while draining error = %v", err)
	}
}

func TestProjectRepositoryActivityFailureRollsBackEnablement(t *testing.T) {
	fixture := newProjectRepositoryFixture(t)
	if _, err := fixture.store.DB().Exec(`CREATE TRIGGER reject_plugin_activity
BEFORE INSERT ON activity_records WHEN NEW.action = 'plugin.enable'
BEGIN SELECT RAISE(ABORT, 'activity rejected'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repository.Enable(context.Background(), fixture.actor, projectRepositoryPluginID, EnableRequest{
		StartupMode: StartupManual, ApprovedPermissions: projectRepositoryPermissions(),
	}); err == nil {
		t.Fatal("enable succeeded despite activity failure")
	}
	if _, err := fixture.repository.Get(context.Background(), projectRepositoryPluginID); !errors.Is(err, ErrEnablementNotFound) {
		t.Fatalf("rolled-back enablement error = %v", err)
	}
	if got := queryPluginCount(t, fixture.store, "SELECT count(*) FROM durable_events WHERE event_type = 'service.enablement.updated'"); got != 0 {
		t.Fatalf("rolled-back enablement retained %d durable events", got)
	}
}

func TestProjectRepositoryConcurrentFirstEnableHasSingleWinner(t *testing.T) {
	fixture := newProjectRepositoryFixture(t)
	start := make(chan struct{})
	errorsByCaller := make([]error, 2)
	var wait sync.WaitGroup
	for index := range errorsByCaller {
		wait.Add(1)
		go func() {
			defer wait.Done()
			<-start
			_, errorsByCaller[index] = fixture.repository.Enable(
				context.Background(), fixture.actor, projectRepositoryPluginID,
				EnableRequest{ExpectedRevision: 0, StartupMode: StartupManual, ApprovedPermissions: projectRepositoryPermissions()},
			)
		}()
	}
	close(start)
	wait.Wait()

	succeeded, conflicted := 0, 0
	for _, err := range errorsByCaller {
		switch {
		case err == nil:
			succeeded++
		case errors.Is(err, ErrEnablementRevisionConflict):
			conflicted++
		default:
			t.Fatalf("concurrent enable error = %v", err)
		}
	}
	if succeeded != 1 || conflicted != 1 {
		t.Fatalf("concurrent results: succeeded=%d conflicted=%d errors=%v", succeeded, conflicted, errorsByCaller)
	}
	if got := activityCount(t, fixture.store); got != 1 {
		t.Fatalf("activity count = %d, want 1", got)
	}
}

func TestProjectRepositoryActivityFailureRollsBackDisablement(t *testing.T) {
	fixture := newProjectRepositoryFixture(t)
	if _, err := fixture.repository.Enable(context.Background(), fixture.actor, projectRepositoryPluginID, EnableRequest{
		StartupMode: StartupManual, ApprovedPermissions: projectRepositoryPermissions(),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.DB().Exec(`CREATE TRIGGER reject_plugin_disable_activity
BEFORE INSERT ON activity_records WHEN NEW.action = 'plugin.disable'
BEGIN SELECT RAISE(ABORT, 'activity rejected'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repository.Disable(context.Background(), fixture.actor, projectRepositoryPluginID); err == nil {
		t.Fatal("disable succeeded despite activity failure")
	}
	stored, err := fixture.repository.Get(context.Background(), projectRepositoryPluginID)
	if err != nil {
		t.Fatal(err)
	}
	if !stored.Enabled || stored.Revision != 1 {
		t.Fatalf("disable was not rolled back: %#v", stored)
	}
}

func TestProjectRepositoryStatusMergesRegistrationAndTombstone(t *testing.T) {
	fixture := newProjectRepositoryFixture(t)
	status, err := fixture.repository.Status(context.Background(), projectRepositoryPluginID)
	if err != nil || status.State != PluginStateRegistered {
		t.Fatalf("registered status = %#v, %v", status, err)
	}
	if _, err := fixture.repository.Enable(context.Background(), fixture.actor, projectRepositoryPluginID, EnableRequest{
		StartupMode: StartupManual, ApprovedPermissions: projectRepositoryPermissions(),
	}); err != nil {
		t.Fatal(err)
	}
	status, err = fixture.repository.Status(context.Background(), projectRepositoryPluginID)
	if err != nil || status.State != PluginStateInactive {
		t.Fatalf("enabled status = %#v, %v", status, err)
	}
	if _, err := fixture.repository.Disable(context.Background(), fixture.actor, projectRepositoryPluginID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.registry.Unregister(context.Background(), projectRepositoryPluginID); err != nil {
		t.Fatal(err)
	}
	status, err = fixture.repository.Status(context.Background(), projectRepositoryPluginID)
	if err != nil || status.State != PluginStateUnavailable || status.EnablementRevision != 2 {
		t.Fatalf("tombstone status = %#v, %v", status, err)
	}
	statuses, err := fixture.repository.Statuses(context.Background())
	if err != nil || len(statuses) != 1 || statuses[0].PluginID != projectRepositoryPluginID {
		t.Fatalf("statuses = %#v, %v", statuses, err)
	}
	if _, err := fixture.repository.Status(context.Background(), "unknown.plugin"); !errors.Is(err, ErrEnablementNotFound) {
		t.Fatalf("unknown status error = %v", err)
	}
}

func newProjectRepositoryFixture(t *testing.T) *projectRepositoryFixture {
	t.Helper()
	projectID := generatePluginTestID(t, "prj", 0x31)
	store, err := storage.Open(projectID, filepath.Join(t.TempDir(), "data", projectDatabaseName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	registry, err := NewProjectRegistry(privateRegistryDirectory(t), noProjectReferences())
	if err != nil {
		t.Fatal(err)
	}
	manifest, _ := writeRegistryTestManifest(t, filepath.Join(t.TempDir(), "plugin"), projectRepositoryPluginID, "1.0.0", "")
	if _, err := registry.Register(context.Background(), manifest, false); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, time.September, 20, 12, 0, 0, 0, time.UTC)
	sessionID := generatePluginTestID(t, "ses", 0x32)
	const serverInstanceID = "server-test-instance"
	if _, err := store.DB().Exec(`INSERT INTO logical_sessions(
session_id, server_instance_id, role, acting_member_id, adapter_id, adapter_version,
status, issued_at_us, last_renewed_at_us, expires_at_us, closed_at_us, close_code
) VALUES(?, ?, 'operator', NULL, NULL, NULL, 'active', ?, ?, ?, NULL, NULL)`,
		sessionID, serverInstanceID, now.Add(-time.Minute).UnixMicro(), now.UnixMicro(), now.Add(time.Hour).UnixMicro()); err != nil {
		t.Fatal(err)
	}
	fixture := &projectRepositoryFixture{
		store: store, registry: registry, manifest: manifest, now: now,
		actor: session.Session{
			ID: sessionID, ServerInstanceID: serverInstanceID, Role: session.RoleOperator,
			Status: session.StatusActive, ExpiresAt: now.Add(time.Hour),
		},
	}
	serviceEntropy := make([]byte, 4096)
	for index := range serviceEntropy {
		serviceEntropy[index] = byte(index)
	}
	serviceManager, err := session.NewManager(serverInstanceID, session.Config{
		Clock:   projectRepositoryClock(func() time.Time { return fixture.now }),
		Entropy: bytes.NewReader(serviceEntropy),
	})
	if err != nil {
		t.Fatal(err)
	}
	entropy := make([]byte, 1024)
	for index := range entropy {
		entropy[index] = byte(index)
	}
	fixture.repository, err = NewProjectRepository(store, registry, serverInstanceID, ProjectRepositoryConfig{
		Now: func() time.Time { return fixture.now }, Entropy: bytes.NewReader(entropy), ServiceSessionManager: serviceManager,
		OnDurableEventCommitted: func() { fixture.durableChanges++ },
	})
	if err != nil {
		t.Fatal(err)
	}
	return fixture
}

func activityCount(t *testing.T, store *storage.Store) int {
	t.Helper()
	var count int
	if err := store.DB().QueryRow("SELECT count(*) FROM activity_records WHERE target_type = 'plugin'").Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func queryPluginCount(t *testing.T, store *storage.Store, query string) int {
	t.Helper()
	var count int
	if err := store.DB().QueryRow(query).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func projectRepositoryPermissions() []Permission {
	return []Permission{PermissionServicePublish}
}

func generatePluginTestID(t *testing.T, prefix string, value byte) string {
	t.Helper()
	identifier, err := identity.GenerateFrom(prefix, bytes.NewReader(bytes.Repeat([]byte{value}, 16)))
	if err != nil {
		t.Fatal(err)
	}
	return identifier
}
