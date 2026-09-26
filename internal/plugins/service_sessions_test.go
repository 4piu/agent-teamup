package plugins

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/session"
)

func TestServiceSessionIssueAuthenticateFenceAndStableIdentity(t *testing.T) {
	fixture := newProjectRepositoryFixture(t)
	ctx := context.Background()
	enabled, err := fixture.repository.Enable(ctx, fixture.actor, projectRepositoryPluginID, EnableRequest{
		ApprovedPermissions: projectRepositoryPermissions(),
	})
	if err != nil {
		t.Fatal(err)
	}
	bootstrap, err := fixture.repository.IssueServiceSession(ctx, projectRepositoryPluginID)
	if err != nil {
		t.Fatal(err)
	}
	if bootstrap.ServiceID != enabled.Enablement.ServiceID || bootstrap.Issued.Session.Role != session.RoleService ||
		bootstrap.Issued.Session.ActingServiceID != bootstrap.ServiceID ||
		!slicesEqual(bootstrap.Permissions, projectRepositoryPermissions()) {
		t.Fatalf("service bootstrap = %#v", bootstrap)
	}
	if _, err := fixture.repository.IssueServiceSession(ctx, projectRepositoryPluginID); !errors.Is(err, ErrServiceSessionConflict) {
		t.Fatalf("competing service issue error = %v", err)
	}
	authenticated, err := fixture.repository.AuthenticateService(ctx, bootstrap.Issued.Handle, PermissionServicePublish)
	if err != nil || authenticated.ServiceID != bootstrap.ServiceID || authenticated.PluginID != projectRepositoryPluginID {
		t.Fatalf("authenticated service = %#v, %v", authenticated, err)
	}
	if _, err := fixture.repository.AuthenticateService(ctx, bootstrap.Issued.Handle, PermissionEventsRead); !errors.Is(err, ErrEnablementForbidden) {
		t.Fatalf("unauthorized permission error = %v", err)
	}
	if err := fixture.repository.RevokeServiceSession(ctx, bootstrap.ServiceID, "test_stop"); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repository.AuthenticateService(ctx, bootstrap.Issued.Handle, PermissionServicePublish); !errors.Is(err, session.ErrSessionRevoked) {
		t.Fatalf("revoked service authentication = %v", err)
	}
	restarted, err := fixture.repository.IssueServiceSession(ctx, projectRepositoryPluginID)
	if err != nil || restarted.ServiceID != bootstrap.ServiceID || restarted.Issued.Session.ID == bootstrap.Issued.Session.ID {
		t.Fatalf("restarted service = %#v, %v", restarted, err)
	}
	if got := queryPluginCount(t, fixture.store, "SELECT count(*) FROM logical_sessions WHERE role IN ('operator', 'agent')"); got != 1 {
		t.Fatalf("room logical session count = %d, want operator only", got)
	}
}

func TestLookupServiceDoesNotRenewAndStillChecksPermissionAndFence(t *testing.T) {
	fixture := newProjectRepositoryFixture(t)
	ctx := context.Background()
	if _, err := fixture.repository.Enable(ctx, fixture.actor, projectRepositoryPluginID, EnableRequest{
		ApprovedPermissions: projectRepositoryPermissions(),
	}); err != nil {
		t.Fatal(err)
	}
	bootstrap, err := fixture.repository.IssueServiceSession(ctx, projectRepositoryPluginID)
	if err != nil {
		t.Fatal(err)
	}
	before := bootstrap.Issued.Session
	fixture.now = fixture.now.Add(10 * time.Second)
	lookedUp, err := fixture.repository.LookupService(ctx, bootstrap.Issued.Handle, PermissionServicePublish)
	if err != nil {
		t.Fatal(err)
	}
	if !lookedUp.Session.LastRenewedAt.Equal(before.LastRenewedAt) || !lookedUp.Session.ExpiresAt.Equal(before.ExpiresAt) {
		t.Fatalf("lookup renewed service: before=%#v after=%#v", before, lookedUp.Session)
	}
	if _, err := fixture.repository.LookupService(ctx, bootstrap.Issued.Handle, PermissionEventsRead); !errors.Is(err, ErrEnablementForbidden) {
		t.Fatalf("lookup missing permission = %v", err)
	}
	if err := fixture.repository.RevokeServiceSession(ctx, bootstrap.ServiceID, "test_stop"); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repository.LookupService(ctx, bootstrap.Issued.Handle, PermissionServicePublish); !errors.Is(err, session.ErrSessionRevoked) {
		t.Fatalf("lookup revoked service = %v", err)
	}
}

func TestDisableAtomicallyFencesServiceSession(t *testing.T) {
	fixture := newProjectRepositoryFixture(t)
	ctx := context.Background()
	if _, err := fixture.repository.Enable(ctx, fixture.actor, projectRepositoryPluginID, EnableRequest{
		ApprovedPermissions: projectRepositoryPermissions(),
	}); err != nil {
		t.Fatal(err)
	}
	bootstrap, err := fixture.repository.IssueServiceSession(ctx, projectRepositoryPluginID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repository.Disable(ctx, fixture.actor, projectRepositoryPluginID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repository.AuthenticateService(ctx, bootstrap.Issued.Handle, PermissionServicePublish); !errors.Is(err, session.ErrSessionRevoked) {
		t.Fatalf("disabled service authentication = %v", err)
	}
	var status, code string
	if err := fixture.store.DB().QueryRow(
		"SELECT status, close_code FROM plugin_service_sessions WHERE session_id = ?", bootstrap.Issued.Session.ID,
	).Scan(&status, &code); err != nil {
		t.Fatal(err)
	}
	if status != "revoked" || code != "plugin_disabled" ||
		queryPluginCount(t, fixture.store, "SELECT count(*) FROM plugin_service_current_sessions") != 0 {
		t.Fatalf("durable service fence status=%q code=%q", status, code)
	}
}

func TestEnablementChangeAtomicallyFencesServiceSession(t *testing.T) {
	fixture := newProjectRepositoryFixture(t)
	ctx := context.Background()
	if _, err := fixture.repository.Enable(ctx, fixture.actor, projectRepositoryPluginID, EnableRequest{
		ApprovedPermissions: projectRepositoryPermissions(),
	}); err != nil {
		t.Fatal(err)
	}
	bootstrap, err := fixture.repository.IssueServiceSession(ctx, projectRepositoryPluginID)
	if err != nil {
		t.Fatal(err)
	}
	mutateStatusManifest(t, fixture.manifest, func(document map[string]any) {
		document["resource_disclosures"] = map[string]any{"change": "explicitly reapproved"}
	})
	if _, err := fixture.registry.Register(ctx, fixture.manifest, false); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repository.Enable(ctx, fixture.actor, projectRepositoryPluginID, EnableRequest{
		ExpectedRevision: 1, ApprovedPermissions: projectRepositoryPermissions(),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repository.AuthenticateService(ctx, bootstrap.Issued.Handle, PermissionServicePublish); !errors.Is(err, session.ErrSessionRevoked) {
		t.Fatalf("changed-enablement service authentication = %v", err)
	}
	var revision int64
	var status, code string
	if err := fixture.store.DB().QueryRow(`SELECT enablement_revision, status, close_code
FROM plugin_service_sessions WHERE session_id = ?`, bootstrap.Issued.Session.ID).Scan(&revision, &status, &code); err != nil {
		t.Fatal(err)
	}
	if revision != 1 || status != "revoked" || code != "enablement_changed" {
		t.Fatalf("service session revision=%d status=%q code=%q", revision, status, code)
	}
}

func TestServiceSessionExpiryAndRestartReconciliation(t *testing.T) {
	fixture := newProjectRepositoryFixture(t)
	ctx := context.Background()
	if _, err := fixture.repository.Enable(ctx, fixture.actor, projectRepositoryPluginID, EnableRequest{
		ApprovedPermissions: projectRepositoryPermissions(),
	}); err != nil {
		t.Fatal(err)
	}
	bootstrap, err := fixture.repository.IssueServiceSession(ctx, projectRepositoryPluginID)
	if err != nil {
		t.Fatal(err)
	}
	fixture.now = fixture.now.Add(session.DefaultLeaseDuration + time.Second)
	if err := fixture.repository.ReapExpiredServiceSessions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repository.AuthenticateService(ctx, bootstrap.Issued.Handle, ""); !errors.Is(err, session.ErrSessionExpired) {
		t.Fatalf("expired service authentication = %v", err)
	}
	second, err := fixture.repository.IssueServiceSession(ctx, projectRepositoryPluginID)
	if err != nil {
		t.Fatal(err)
	}
	manager, err := session.NewManager("replacement-instance", session.Config{})
	if err != nil {
		t.Fatal(err)
	}
	restarted, err := NewProjectRepository(fixture.store, fixture.registry, "replacement-instance", ProjectRepositoryConfig{
		Now: func() time.Time { return fixture.now }, ServiceSessionManager: manager,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repository.AuthenticateService(ctx, second.Issued.Handle, ""); !errors.Is(err, ErrServiceSessionFence) {
		t.Fatalf("old service after reconciliation = %v", err)
	}
	third, err := restarted.IssueServiceSession(ctx, projectRepositoryPluginID)
	if err != nil || third.ServiceID != second.ServiceID {
		t.Fatalf("post-restart service = %#v, %v", third, err)
	}
}

func TestServiceSessionConditionalRevokeCannotFenceReplacement(t *testing.T) {
	fixture := newProjectRepositoryFixture(t)
	ctx := context.Background()
	if _, err := fixture.repository.Enable(ctx, fixture.actor, projectRepositoryPluginID, EnableRequest{
		ApprovedPermissions: projectRepositoryPermissions(),
	}); err != nil {
		t.Fatal(err)
	}
	bootstrap, err := fixture.repository.IssueServiceSession(ctx, projectRepositoryPluginID)
	if err != nil {
		t.Fatal(err)
	}
	wrongSessionID := generatePluginTestID(t, "ses", 0x7f)
	if err := fixture.repository.RevokeServiceSessionIfCurrent(
		ctx, bootstrap.ServiceID, wrongSessionID, "stale_process_exit",
	); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repository.AuthenticateService(ctx, bootstrap.Issued.Handle, PermissionServicePublish); err != nil {
		t.Fatalf("stale conditional revoke fenced current session: %v", err)
	}
}
