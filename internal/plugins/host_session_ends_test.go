//go:build !windows

package plugins

import (
	"context"
	"errors"
	"os/exec"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/session"
)

func TestHostSessionEndCallbackSeesCommitWithoutPluginLocks(t *testing.T) {
	for _, end := range []string{"revoke", "disable", "expire", "replace", "shutdown"} {
		t.Run(end, func(t *testing.T) {
			f := newProjectRepositoryFixture(t)
			ctx := context.Background()
			if _, err := f.repository.Enable(ctx, f.actor, projectRepositoryPluginID, EnableRequest{}); err != nil {
				t.Fatal(err)
			}
			first, err := f.repository.IssueServiceSession(ctx, projectRepositoryPluginID, LaunchRequested)
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			f.repository.onHostSessionEnded = func(serviceID, sessionID string) {
				calls++
				if serviceID != first.ServiceID || sessionID != first.Issued.Session.ID {
					t.Errorf("ended %s %s", serviceID, sessionID)
				}
				// Re-enter all repository/registration locks synchronously.
				f.repository.admissionMu.Lock()
				defer f.repository.admissionMu.Unlock()
				if err := f.registry.WithRegistration(ctx, projectRepositoryPluginID, func(Registration) error { f.repository.mu.Lock(); defer f.repository.mu.Unlock(); return nil }); err != nil {
					t.Error(err)
				}
				var status string
				if err := f.store.DB().QueryRow(`SELECT status FROM plugin_service_sessions WHERE session_id=?`, sessionID).Scan(&status); err != nil || status == "active" {
					t.Errorf("uncommitted end %s %v", status, err)
				}
			}
			switch end {
			case "revoke":
				err = f.repository.RevokeServiceSession(ctx, first.ServiceID, "test")
			case "disable":
				_, err = f.repository.Disable(ctx, f.actor, projectRepositoryPluginID)
			case "expire":
				f.now = first.Issued.Session.ExpiresAt
				err = f.repository.ReapExpiredServiceSessions(ctx)
			case "replace":
				f.now = first.Issued.Session.ExpiresAt
				_, err = f.repository.IssueServiceSession(ctx, projectRepositoryPluginID, LaunchRecovery)
			case "shutdown":
				err = f.repository.ShutdownServiceSessions(ctx)
			}
			if err != nil || calls != 1 {
				t.Fatalf("end=%v callbacks=%d", err, calls)
			}
			if err := f.repository.RevokeServiceSessionIfCurrent(ctx, first.ServiceID, first.Issued.Session.ID, "again"); err != nil {
				t.Fatal(err)
			}
			if err := f.repository.ReapExpiredServiceSessions(ctx); err != nil {
				t.Fatal(err)
			}
			if calls != 1 {
				t.Fatalf("terminal replay emitted %d callbacks", calls)
			}
		})
	}
}

func TestHostSessionEndRollbackAndConstructorReconciliation(t *testing.T) {
	f := newProjectRepositoryFixture(t)
	ctx := context.Background()
	if _, err := f.repository.Enable(ctx, f.actor, projectRepositoryPluginID, EnableRequest{}); err != nil {
		t.Fatal(err)
	}
	first, err := f.repository.IssueServiceSession(ctx, projectRepositoryPluginID, LaunchRequested)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	f.repository.onHostSessionEnded = func(string, string) { calls++ }
	if _, err := f.store.DB().Exec(`CREATE TRIGGER refuse_service_end BEFORE UPDATE OF status ON plugin_service_sessions BEGIN SELECT RAISE(ABORT,'terminal fault'); END`); err != nil {
		t.Fatal(err)
	}
	if err := f.repository.RevokeServiceSession(ctx, first.ServiceID, "test"); err == nil || calls != 0 {
		t.Fatalf("faulted end %v callbacks=%d", err, calls)
	}
	if _, err := f.store.DB().Exec(`DROP TRIGGER refuse_service_end`); err != nil {
		t.Fatal(err)
	}
	manager, err := session.NewManager("next-server", session.Config{})
	if err != nil {
		t.Fatal(err)
	}
	config := ProjectRepositoryConfig{Now: func() time.Time { return f.now }, ServiceSessionManager: manager, OnHostSessionEnded: func(hostID, sessionID string) {
		calls++
		if hostID != first.ServiceID || sessionID != first.Issued.Session.ID {
			t.Errorf("constructor ended %s %s", hostID, sessionID)
		}
	}}
	if _, err := NewProjectRepository(f.store, f.registry, "next-server", config); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("constructor callback count=%d", calls)
	}
	if _, err := NewProjectRepository(f.store, f.registry, "next-server", config); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatal("already terminal session replayed at startup")
	}
}

func TestHostSessionEndCallbacksSurviveLaterErrorAndReleaseHostLocks(t *testing.T) {
	f, host, _ := newHostFixture(t, false, false)
	ctx := context.Background()
	first, err := host.Start(ctx, f.actor, projectRepositoryPluginID)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	f.repository.onHostSessionEnded = func(serviceID, sessionID string) {
		calls++
		if serviceID != first.ServiceID || sessionID == "" {
			t.Errorf("ended %s %s", serviceID, sessionID)
		}
		host.lifecycleMu.Lock()
		defer host.lifecycleMu.Unlock()
		host.mu.Lock()
		defer host.mu.Unlock()
		if len(host.transitions) != 0 {
			t.Errorf("transition retained in callback: %v", host.transitions)
		}
	}
	// Restart commits the old end, then this fixture rejects the successor.
	host.startCommand = func(*exec.Cmd) error { return errors.New("injected successor launch failure") }
	if _, err := host.Restart(ctx, f.actor, projectRepositoryPluginID); err == nil {
		t.Fatal("restart unexpectedly succeeded")
	}
	// The failed successor also has its own committed end.
	if calls != 2 {
		t.Fatalf("committed ends lost after launch failure: %d", calls)
	}
}
