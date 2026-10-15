package plugins

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/session"
)

// nextInstance opens the project as a new server instance would, reading
// the setting through read.
func nextInstance(t *testing.T, fixture *projectRepositoryFixture, name string,
	read func() (AgentsAfterServerRestart, error), failures *[]error,
) *ProjectRepository {
	t.Helper()
	manager, err := session.NewManager(name, session.Config{})
	if err != nil {
		t.Fatal(err)
	}
	repository, err := NewProjectRepository(fixture.store, fixture.registry, name, ProjectRepositoryConfig{
		Now: func() time.Time { return fixture.now }, ServiceSessionManager: manager,
		AgentsAfterServerRestart: read,
		OnSettingFailure: func(err error) {
			if failures != nil {
				*failures = append(*failures, err)
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return repository
}

func fixedSetting(choice AgentsAfterServerRestart) func() (AgentsAfterServerRestart, error) {
	return func() (AgentsAfterServerRestart, error) { return choice, nil }
}

func sessionCloseCode(t *testing.T, fixture *projectRepositoryFixture, sessionID string) string {
	t.Helper()
	var code string
	if err := fixture.store.DB().QueryRow("SELECT close_code FROM plugin_service_sessions WHERE session_id = ?", sessionID).Scan(&code); err != nil {
		t.Fatal(err)
	}
	return code
}

// intentionalStops reads the count a fresh session of the next instance sees.
func intentionalStops(t *testing.T, repository *ProjectRepository) int64 {
	t.Helper()
	bootstrap, err := repository.IssueServiceSession(context.Background(), projectRepositoryPluginID, LaunchServerStart)
	if err != nil {
		t.Fatal(err)
	}
	context, err := repository.ServiceContext(context.Background(), bootstrap.Issued.Handle)
	if err != nil {
		t.Fatal(err)
	}
	return context.IntentionalStopCount
}

// Each server stop is classified once, when its session is closed: a
// graceful stop by the choice captured at shutdown, a lost server's session
// by the setting at the next start. Only off counts the stop.
func TestServerStopClassificationBySetting(t *testing.T) {
	for _, test := range []struct {
		choice           AgentsAfterServerRestart
		graceful, abrupt string
		counted          int64
	}{
		{AgentsOff, "server_shutdown", "server_shutdown", 1},
		{AgentsLastState, "server_shutdown_retained", "server_restart", 0},
		{AgentsOn, "server_shutdown_retained", "server_restart", 0},
	} {
		t.Run(string(test.choice)+"/graceful", func(t *testing.T) {
			fixture := newProjectRepositoryFixture(t)
			ctx := context.Background()
			if _, err := fixture.repository.Enable(ctx, fixture.actor, projectRepositoryPluginID, EnableRequest{}); err != nil {
				t.Fatal(err)
			}
			bootstrap, err := fixture.repository.IssueServiceSession(ctx, projectRepositoryPluginID, LaunchServerStart)
			if err != nil {
				t.Fatal(err)
			}
			if err := fixture.repository.ShutdownServiceSessions(ctx, test.choice); err != nil {
				t.Fatal(err)
			}
			if code := sessionCloseCode(t, fixture, bootstrap.Issued.Session.ID); code != test.graceful {
				t.Fatalf("graceful close code = %q, want %q", code, test.graceful)
			}
			if count := intentionalStops(t, nextInstance(t, fixture, "next", fixedSetting(test.choice), nil)); count != test.counted {
				t.Fatalf("intentional stops after a graceful stop = %d, want %d", count, test.counted)
			}
		})
		t.Run(string(test.choice)+"/abrupt", func(t *testing.T) {
			fixture := newProjectRepositoryFixture(t)
			ctx := context.Background()
			if _, err := fixture.repository.Enable(ctx, fixture.actor, projectRepositoryPluginID, EnableRequest{}); err != nil {
				t.Fatal(err)
			}
			bootstrap, err := fixture.repository.IssueServiceSession(ctx, projectRepositoryPluginID, LaunchServerStart)
			if err != nil {
				t.Fatal(err)
			}
			// The server is killed: nothing closes the session until the next start.
			next := nextInstance(t, fixture, "next", fixedSetting(test.choice), nil)
			if code := sessionCloseCode(t, fixture, bootstrap.Issued.Session.ID); code != test.abrupt {
				t.Fatalf("abrupt close code = %q, want %q", code, test.abrupt)
			}
			if count := intentionalStops(t, next); count != test.counted {
				t.Fatalf("intentional stops after a hard kill = %d, want %d", count, test.counted)
			}
		})
	}
}

// A setting change between a stop and the next start never reclassifies a
// closed row; a lost server's row takes the setting at the start.
func TestSettingChangeBetweenStopAndStart(t *testing.T) {
	t.Run("graceful stop keeps its classification", func(t *testing.T) {
		fixture := newProjectRepositoryFixture(t)
		ctx := context.Background()
		if _, err := fixture.repository.Enable(ctx, fixture.actor, projectRepositoryPluginID, EnableRequest{}); err != nil {
			t.Fatal(err)
		}
		bootstrap, err := fixture.repository.IssueServiceSession(ctx, projectRepositoryPluginID, LaunchServerStart)
		if err != nil {
			t.Fatal(err)
		}
		if err := fixture.repository.ShutdownServiceSessions(ctx, AgentsLastState); err != nil {
			t.Fatal(err)
		}
		next := nextInstance(t, fixture, "next", fixedSetting(AgentsOff), nil)
		if code := sessionCloseCode(t, fixture, bootstrap.Issued.Session.ID); code != "server_shutdown_retained" {
			t.Fatalf("closed row was reclassified to %q", code)
		}
		if count := intentionalStops(t, next); count != 0 {
			t.Fatalf("intentional stops = %d", count)
		}
	})
	t.Run("lost server takes the setting at the start", func(t *testing.T) {
		fixture := newProjectRepositoryFixture(t)
		ctx := context.Background()
		if _, err := fixture.repository.Enable(ctx, fixture.actor, projectRepositoryPluginID, EnableRequest{}); err != nil {
			t.Fatal(err)
		}
		bootstrap, err := fixture.repository.IssueServiceSession(ctx, projectRepositoryPluginID, LaunchServerStart)
		if err != nil {
			t.Fatal(err)
		}
		// Running under last_state, then killed; the owner chooses off before
		// the next start.
		next := nextInstance(t, fixture, "next", fixedSetting(AgentsOff), nil)
		if code := sessionCloseCode(t, fixture, bootstrap.Issued.Session.ID); code != "server_shutdown" {
			t.Fatalf("abrupt close code = %q", code)
		}
		if count := intentionalStops(t, next); count != 1 {
			t.Fatalf("intentional stops = %d", count)
		}
	})
}

// A setting that cannot be read counts the stop and is reported; it never
// falls back silently to an uncounted code.
func TestSettingReadFailureCountsTheStop(t *testing.T) {
	broken := func() (AgentsAfterServerRestart, error) { return "", errors.New("config unreadable") }
	if choice, err := ShutdownChoice(broken); choice != AgentsOff || err == nil {
		t.Fatalf("shutdown choice on a read failure = %q, %v", choice, err)
	}
	invalid := func() (AgentsAfterServerRestart, error) { return "sometimes", nil }
	if choice, err := ShutdownChoice(invalid); choice != AgentsOff || err == nil {
		t.Fatalf("shutdown choice on an invalid value = %q, %v", choice, err)
	}
	fixture := newProjectRepositoryFixture(t)
	ctx := context.Background()
	if _, err := fixture.repository.Enable(ctx, fixture.actor, projectRepositoryPluginID, EnableRequest{}); err != nil {
		t.Fatal(err)
	}
	bootstrap, err := fixture.repository.IssueServiceSession(ctx, projectRepositoryPluginID, LaunchServerStart)
	if err != nil {
		t.Fatal(err)
	}
	var failures []error
	next := nextInstance(t, fixture, "next", broken, &failures)
	if code := sessionCloseCode(t, fixture, bootstrap.Issued.Session.ID); code != "server_shutdown" || len(failures) == 0 {
		t.Fatalf("reconciliation on a read failure: code=%q failures=%v", code, failures)
	}
	failures = nil
	if count := intentionalStops(t, next); count != 1 {
		t.Fatalf("intentional stops = %d", count)
	}
	if len(failures) == 0 {
		t.Fatal("a read failure at session issue was not reported")
	}
}

// The service context reports the session's launch purpose and the setting
// captured when it was issued; neither changes later.
func TestServiceContextReportsLaunchPurposeAndCapturedSetting(t *testing.T) {
	fixture := newProjectRepositoryFixture(t)
	ctx := context.Background()
	if _, err := fixture.repository.Enable(ctx, fixture.actor, projectRepositoryPluginID, EnableRequest{}); err != nil {
		t.Fatal(err)
	}
	setting := AgentsOn
	repository := nextInstance(t, fixture, "next", func() (AgentsAfterServerRestart, error) { return setting, nil }, nil)
	for _, purpose := range []LaunchPurpose{LaunchServerStart, LaunchRequested, LaunchRecovery} {
		setting = AgentsOn
		bootstrap, err := repository.IssueServiceSession(ctx, projectRepositoryPluginID, purpose)
		if err != nil {
			t.Fatal(err)
		}
		setting = AgentsOff
		current, err := repository.ServiceContext(ctx, bootstrap.Issued.Handle)
		if err != nil || current.LaunchPurpose != purpose || current.AgentsAfterServerRestart != AgentsOn {
			t.Fatalf("service context = %#v, %v", current, err)
		}
		if err := repository.RevokeServiceSessionIfCurrent(ctx, bootstrap.ServiceID, bootstrap.Issued.Session.ID, "operator_restart"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := repository.IssueServiceSession(ctx, projectRepositoryPluginID, "sometimes"); err == nil {
		t.Fatal("an unknown launch purpose was accepted")
	}
}

// Agents keep running intent across a restart that switched bundles, and
// lose it when the owner stops the service (R3, core side).
func TestRestartAcrossBundleSwitchKeepsIntentionalStopCount(t *testing.T) {
	fixture, host, paths := newHostFixture(t, false, false)
	ctx := context.Background()
	// currentCount reads the running generation's own service context.
	currentCount := func(generation uint64) int64 {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for {
			document := readHostBootstrap(t, paths.bootstrap)
			current, err := fixture.repository.ServiceContext(ctx, parseServiceCredential(t, document.SessionHandle))
			if err == nil {
				return current.IntentionalStopCount
			}
			if time.Now().After(deadline) {
				t.Fatalf("service context of generation %d: %v", generation, err)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	started, err := host.Start(ctx, fixture.actor, projectRepositoryPluginID)
	if err != nil {
		t.Fatal(err)
	}
	before := currentCount(started.Generation)
	selectTestBundle(t, fixture.registry, writeHostBundle(t, fixture, "2.0.0", nil))
	restarted, err := host.Restart(ctx, fixture.actor, projectRepositoryPluginID)
	if err != nil || restarted.Version != "2.0.0" {
		t.Fatalf("restart = %#v, %v", restarted, err)
	}
	if after := currentCount(restarted.Generation); after != before {
		t.Fatalf("a restart across a bundle switch counted a stop: %d -> %d", before, after)
	}
	if _, err := host.Stop(ctx, fixture.actor, projectRepositoryPluginID); err != nil {
		t.Fatal(err)
	}
	again, err := host.Start(ctx, fixture.actor, projectRepositoryPluginID)
	if err != nil {
		t.Fatal(err)
	}
	if after := currentCount(again.Generation); after != before+1 {
		t.Fatalf("an owner stop was not counted: %d -> %d", before, after)
	}
}
