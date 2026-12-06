//go:build !windows

package plugins

import (
	"context"
	"github.com/4piu/agent-teamup/internal/session"
	"testing"
	"time"
)

func TestServerStopsHaveOneCodeAndDoNotCountAsIntent(t *testing.T) {
	for _, graceful := range []bool{true, false} {
		t.Run(fmtBool(graceful), func(t *testing.T) {
			f := newProjectRepositoryFixture(t)
			ctx := context.Background()
			if _, err := f.repository.Enable(ctx, f.actor, projectRepositoryPluginID, EnableRequest{}); err != nil {
				t.Fatal(err)
			}
			issued, err := f.repository.IssueServiceSession(ctx, projectRepositoryPluginID, LaunchServerStart)
			if err != nil {
				t.Fatal(err)
			}
			if graceful {
				if err = f.repository.ShutdownServiceSessions(ctx); err != nil {
					t.Fatal(err)
				}
			}
			sessions, err := session.NewManager("next-server", session.Config{})
			if err != nil {
				t.Fatal(err)
			}
			next, err := NewProjectRepository(f.store, f.registry, "next-server", ProjectRepositoryConfig{Now: func() time.Time { return f.now }, ServiceSessionManager: sessions})
			if err != nil {
				t.Fatal(err)
			}
			var code string
			if err = f.store.DB().QueryRow("SELECT close_code FROM plugin_service_sessions WHERE session_id=?", issued.Issued.Session.ID).Scan(&code); err != nil || code != "server_stop" {
				t.Fatalf("terminal code=%s, %v", code, err)
			}
			issued, err = next.IssueServiceSession(ctx, projectRepositoryPluginID, LaunchServerStart)
			if err != nil {
				t.Fatal(err)
			}
			current, err := next.ServiceContext(ctx, issued.Issued.Handle)
			if err != nil || current.IntentionalStopCount != 0 || current.LaunchPurpose != LaunchServerStart {
				t.Fatalf("context=%+v, %v", current, err)
			}
		})
	}
}
func fmtBool(v bool) string {
	if v {
		return "graceful"
	}
	return "abrupt"
}

// Agents keep running intent across a restart that switched bundles, and
// lose it when the owner stops the service (R3, core side).
func TestRestartAcrossBundleSwitchKeepsIntentionalStopCount(t *testing.T) {
	fixture, host, paths := newHostFixture(t, false, false)
	ctx := context.Background()
	// currentCount reads the running generation's own service context.
	currentCount := func(generation string) int64 {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for {
			document := readHostBootstrap(t, paths.bootstrap)
			current, err := fixture.repository.ServiceContext(ctx, parseServiceCredential(t, document.SessionHandle))
			if err == nil {
				return current.IntentionalStopCount
			}
			if time.Now().After(deadline) {
				t.Fatalf("service context of session %s: %v", generation, err)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	started, err := host.Start(ctx, fixture.actor, projectRepositoryPluginID)
	if err != nil {
		t.Fatal(err)
	}
	before := currentCount(started.SessionID)
	selectTestBundle(t, fixture.registry, writeHostBundle(t, fixture, "2.0.0", nil))
	restarted, err := host.Restart(ctx, fixture.actor, projectRepositoryPluginID)
	if err != nil || restarted.Version != "2.0.0" {
		t.Fatalf("restart = %#v, %v", restarted, err)
	}
	if after := currentCount(restarted.SessionID); after != before {
		t.Fatalf("a restart across a bundle switch counted a stop: %d -> %d", before, after)
	}
	if _, err := host.Stop(ctx, fixture.actor, projectRepositoryPluginID); err != nil {
		t.Fatal(err)
	}
	again, err := host.Start(ctx, fixture.actor, projectRepositoryPluginID)
	if err != nil {
		t.Fatal(err)
	}
	if after := currentCount(again.SessionID); after != before+1 {
		t.Fatalf("an owner stop was not counted: %d -> %d", before, after)
	}
}
