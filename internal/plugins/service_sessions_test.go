package plugins

import (
	"context"
	"errors"
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

func TestServiceSessionIssueAuthenticateFenceAndStableIdentity(t *testing.T) {
	fixture := newProjectRepositoryFixture(t)
	ctx := context.Background()
	enabled, err := fixture.repository.Enable(ctx, fixture.actor, projectRepositoryPluginID, EnableRequest{})
	if err != nil {
		t.Fatal(err)
	}
	bootstrap, err := fixture.repository.IssueServiceSession(ctx, projectRepositoryPluginID, LaunchRequested)
	if err != nil {
		t.Fatal(err)
	}
	if bootstrap.ServiceID != enabled.Enablement.ServiceID || bootstrap.Issued.Session.Role != session.RoleService ||
		bootstrap.Issued.Session.ActingServiceID != bootstrap.ServiceID {
		t.Fatalf("service bootstrap = %#v", bootstrap)
	}
	if _, err := fixture.repository.IssueServiceSession(ctx, projectRepositoryPluginID, LaunchRequested); !errors.Is(err, ErrServiceSessionConflict) {
		t.Fatalf("competing service issue error = %v", err)
	}
	authenticated, err := fixture.repository.AuthenticateService(ctx, bootstrap.Issued.Handle)
	if err != nil || authenticated.ServiceID != bootstrap.ServiceID || authenticated.PluginID != projectRepositoryPluginID {
		t.Fatalf("authenticated service = %#v, %v", authenticated, err)
	}
	if err := fixture.repository.RevokeServiceSession(ctx, bootstrap.ServiceID, "test_stop"); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repository.AuthenticateService(ctx, bootstrap.Issued.Handle); !errors.Is(err, session.ErrSessionRevoked) {
		t.Fatalf("revoked service authentication = %v", err)
	}
	restarted, err := fixture.repository.IssueServiceSession(ctx, projectRepositoryPluginID, LaunchRequested)
	if err != nil || restarted.ServiceID != bootstrap.ServiceID || restarted.Issued.Session.ID == bootstrap.Issued.Session.ID {
		t.Fatalf("restarted service = %#v, %v", restarted, err)
	}
	if got := len(fixture.sessions.Snapshots()); got != 1 {
		t.Fatalf("room logical session count = %d, want operator only", got)
	}
}

func TestSelectedServiceRetainsExecutableManifestFingerprint(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires Unix permission bits")
	}
	fixture := newProjectRepositoryFixture(t)
	ctx := context.Background()
	if err := os.Chmod(fixture.manifest, 0o500); err != nil {
		t.Fatal(err)
	}
	// This fixture's recorded fingerprint includes the manifest's execute bit.
	const installedDigest = "4a8395478ddeecec4aa6f55017d7c1765c3f76df578600e2379845e0ab160936"
	if err := toolchain.Update(fixture.registry.root, func(document *toolchain.Document) error {
		pin := document.Plugins[projectRepositoryPluginID]
		pin.BundleSHA256 = installedDigest
		document.Plugins[projectRepositoryPluginID] = pin
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repository.Enable(ctx, fixture.actor, projectRepositoryPluginID, EnableRequest{}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repository.IssueServiceSession(ctx, projectRepositoryPluginID, LaunchRequested); err != nil {
		t.Fatal(err)
	}
}

func TestLookupServiceDoesNotRenewAndStillChecksFence(t *testing.T) {
	fixture := newProjectRepositoryFixture(t)
	ctx := context.Background()
	if _, err := fixture.repository.Enable(ctx, fixture.actor, projectRepositoryPluginID, EnableRequest{}); err != nil {
		t.Fatal(err)
	}
	bootstrap, err := fixture.repository.IssueServiceSession(ctx, projectRepositoryPluginID, LaunchRequested)
	if err != nil {
		t.Fatal(err)
	}
	before := bootstrap.Issued.Session
	fixture.now = fixture.now.Add(10 * time.Second)
	lookedUp, err := fixture.repository.LookupService(ctx, bootstrap.Issued.Handle)
	if err != nil {
		t.Fatal(err)
	}
	if !lookedUp.Session.LastRenewedAt.Equal(before.LastRenewedAt) || !lookedUp.Session.ExpiresAt.Equal(before.ExpiresAt) {
		t.Fatalf("lookup renewed service: before=%#v after=%#v", before, lookedUp.Session)
	}
	if err := fixture.repository.RevokeServiceSession(ctx, bootstrap.ServiceID, "test_stop"); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repository.LookupService(ctx, bootstrap.Issued.Handle); !errors.Is(err, session.ErrSessionRevoked) {
		t.Fatalf("lookup revoked service = %v", err)
	}
}

func TestServiceContextProjectsRetainedIntentionalStopsUnderCurrentAuthority(t *testing.T) {
	fixture := newProjectRepositoryFixture(t)
	ctx := context.Background()
	enabled, err := fixture.repository.Enable(ctx, fixture.actor, projectRepositoryPluginID, EnableRequest{})
	if err != nil {
		t.Fatal(err)
	}
	issue := func() ServiceBootstrap {
		t.Helper()
		bootstrap, err := fixture.repository.IssueServiceSession(ctx, projectRepositoryPluginID, LaunchRequested)
		if err != nil {
			t.Fatal(err)
		}
		return bootstrap
	}
	assertContext := func(bootstrap ServiceBootstrap, revision, stopCount int64) {
		t.Helper()
		serviceContext, err := fixture.repository.ServiceContext(ctx, bootstrap.Issued.Handle)
		if err != nil {
			t.Fatal(err)
		}
		if serviceContext.ServiceID != enabled.Enablement.ServiceID ||
			serviceContext.EnablementRevision != revision || serviceContext.IntentionalStopCount != stopCount {
			t.Fatalf("service context = %#v, want service=%q revision=%d stops=%d",
				serviceContext, enabled.Enablement.ServiceID, revision, stopCount)
		}
	}
	closeAndReplace := func(bootstrap ServiceBootstrap, code string) ServiceBootstrap {
		t.Helper()
		if err := fixture.repository.RevokeServiceSession(ctx, bootstrap.ServiceID, code); err != nil {
			t.Fatal(err)
		}
		return issue()
	}

	current := issue()
	assertContext(current, 1, 0)
	current = closeAndReplace(current, "process_exit")
	assertContext(current, 1, 0)
	current = closeAndReplace(current, "operator_stop")
	assertContext(current, 1, 1)
	// A failed intermediate service generation cannot mask the earlier stop.
	current = closeAndReplace(current, "process_exit")
	assertContext(current, 1, 1)
	// An explicit process restart preserves worker recovery intent, so its
	// service-session close is retained but is not intentional-stop authority.
	current = closeAndReplace(current, "operator_restart")
	assertContext(current, 1, 1)
	current = closeAndReplace(current, "server_shutdown")
	// old server_shutdown history stays stored but no longer counts.
	assertContext(current, 1, 1)
	current = closeAndReplace(current, "server_stop")
	assertContext(current, 1, 1)

	disabled, err := fixture.repository.Disable(ctx, fixture.actor, projectRepositoryPluginID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repository.ServiceContext(ctx, current.Issued.Handle); !errors.Is(err, session.ErrSessionRevoked) {
		t.Fatalf("disabled service context authentication = %v", err)
	}
	reenabled, err := fixture.repository.Enable(ctx, fixture.actor, projectRepositoryPluginID, EnableRequest{
		ExpectedRevision: disabled.Enablement.Revision,
	})
	if err != nil {
		t.Fatal(err)
	}
	if reenabled.Enablement.ServiceID != enabled.Enablement.ServiceID {
		t.Fatalf("service identity changed across disable: before=%q after=%q",
			enabled.Enablement.ServiceID, reenabled.Enablement.ServiceID)
	}
	current = issue()
	assertContext(current, reenabled.Enablement.Revision, 2)
}

func TestDisableAtomicallyFencesServiceSession(t *testing.T) {
	fixture := newProjectRepositoryFixture(t)
	ctx := context.Background()
	if _, err := fixture.repository.Enable(ctx, fixture.actor, projectRepositoryPluginID, EnableRequest{}); err != nil {
		t.Fatal(err)
	}
	bootstrap, err := fixture.repository.IssueServiceSession(ctx, projectRepositoryPluginID, LaunchRequested)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repository.Disable(ctx, fixture.actor, projectRepositoryPluginID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repository.AuthenticateService(ctx, bootstrap.Issued.Handle); !errors.Is(err, session.ErrSessionRevoked) {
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

func TestRedundantEnableAfterSelectionKeepsServiceSession(t *testing.T) {
	fixture := newProjectRepositoryFixture(t)
	ctx := context.Background()
	if _, err := fixture.repository.Enable(ctx, fixture.actor, projectRepositoryPluginID, EnableRequest{}); err != nil {
		t.Fatal(err)
	}
	bootstrap, err := fixture.repository.IssueServiceSession(ctx, projectRepositoryPluginID, LaunchRequested)
	if err != nil {
		t.Fatal(err)
	}
	mutateStatusManifest(t, fixture.manifest, func(document map[string]any) {
		document["resource_disclosures"] = map[string]any{"change": "explicitly reapproved"}
	})
	selectTestBundle(t, fixture.registry, fixture.manifest)
	if _, err := fixture.repository.Enable(ctx, fixture.actor, projectRepositoryPluginID, EnableRequest{
		ExpectedRevision: 1,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repository.AuthenticateService(ctx, bootstrap.Issued.Handle); err != nil {
		t.Fatalf("redundant enable fenced service authentication: %v", err)
	}
	var revision int64
	var status, code string
	if err := fixture.store.DB().QueryRow(`SELECT enablement_revision, status, coalesce(close_code, '')
FROM plugin_service_sessions WHERE session_id = ?`, bootstrap.Issued.Session.ID).Scan(&revision, &status, &code); err != nil {
		t.Fatal(err)
	}
	if revision != 1 || status != "active" || code != "" {
		t.Fatalf("service session revision=%d status=%q code=%q", revision, status, code)
	}
}

func TestServiceSessionExpiryAndRestartReconciliation(t *testing.T) {
	fixture := newProjectRepositoryFixture(t)
	ctx := context.Background()
	if _, err := fixture.repository.Enable(ctx, fixture.actor, projectRepositoryPluginID, EnableRequest{}); err != nil {
		t.Fatal(err)
	}
	bootstrap, err := fixture.repository.IssueServiceSession(ctx, projectRepositoryPluginID, LaunchRequested)
	if err != nil {
		t.Fatal(err)
	}
	fixture.now = fixture.now.Add(session.DefaultLeaseDuration + time.Second)
	if err := fixture.repository.ReapExpiredServiceSessions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repository.AuthenticateService(ctx, bootstrap.Issued.Handle); !errors.Is(err, session.ErrSessionExpired) {
		t.Fatalf("expired service authentication = %v", err)
	}
	second, err := fixture.repository.IssueServiceSession(ctx, projectRepositoryPluginID, LaunchRequested)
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
	if _, err := fixture.repository.AuthenticateService(ctx, second.Issued.Handle); !errors.Is(err, ErrServiceSessionFence) {
		t.Fatalf("old service after reconciliation = %v", err)
	}
	third, err := restarted.IssueServiceSession(ctx, projectRepositoryPluginID, LaunchRequested)
	if err != nil || third.ServiceID != second.ServiceID || third.Issued.Session.ID == second.Issued.Session.ID {
		t.Fatalf("post-restart service = %#v, %v", third, err)
	}
}

func TestServiceSessionConditionalRevokeCannotFenceReplacement(t *testing.T) {
	fixture := newProjectRepositoryFixture(t)
	ctx := context.Background()
	if _, err := fixture.repository.Enable(ctx, fixture.actor, projectRepositoryPluginID, EnableRequest{}); err != nil {
		t.Fatal(err)
	}
	bootstrap, err := fixture.repository.IssueServiceSession(ctx, projectRepositoryPluginID, LaunchRequested)
	if err != nil {
		t.Fatal(err)
	}
	wrongSessionID := generatePluginTestID(t, "ses", 0x7f)
	if err := fixture.repository.RevokeServiceSessionIfCurrent(
		ctx, bootstrap.ServiceID, wrongSessionID, "stale_process_exit",
	); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repository.AuthenticateService(ctx, bootstrap.Issued.Handle); err != nil {
		t.Fatalf("stale conditional revoke fenced current session: %v", err)
	}
}

// ServiceContext carries the instant the room process started,
// fixed for the process and the same for every service session.
func TestServiceContextCarriesTheRoomProcessStartForEverySession(t *testing.T) {
	fixture := newProjectRepositoryFixture(t)
	ctx := context.Background()
	started := fixture.now.UnixMicro() // the repository was created now
	if _, err := fixture.repository.Enable(ctx, fixture.actor, projectRepositoryPluginID, EnableRequest{}); err != nil {
		t.Fatal(err)
	}
	for _, purpose := range []LaunchPurpose{LaunchServerStart, LaunchRequested} {
		fixture.now = fixture.now.Add(time.Minute)
		bootstrap, err := fixture.repository.IssueServiceSession(ctx, projectRepositoryPluginID, purpose)
		if err != nil {
			t.Fatal(err)
		}
		serviceContext, err := fixture.repository.ServiceContext(ctx, bootstrap.Issued.Handle)
		if err != nil {
			t.Fatal(err)
		}
		if serviceContext.ServerStartedAtUS != started {
			t.Fatalf("%s session: server_started_at_us=%d, want %d", purpose, serviceContext.ServerStartedAtUS, started)
		}
		if err = fixture.repository.RevokeServiceSession(ctx, bootstrap.ServiceID, "test_stop"); err != nil {
			t.Fatal(err)
		}
	}
}
