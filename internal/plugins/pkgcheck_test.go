//go:build !windows

package plugins

import (
	"context"
	"errors"
	"testing"
)

func TestPKGCHECKLoadsBeforeHostLifecycleLock(t *testing.T) {
	f, host, _ := newHostFixture(t, false, false)
	stopped := errors.New("configuration load stopped")
	calls := 0
	host.beforeStart = func(string) error {
		calls++
		if !host.lifecycleMu.TryLock() {
			t.Error("configuration load holds host lifecycle lock; reload can deadlock")
		} else {
			host.lifecycleMu.Unlock()
		}
		return stopped
	}
	if _, err := host.Start(context.Background(), f.actor, projectRepositoryPluginID); !errors.Is(err, stopped) {
		t.Fatal(err)
	}
	if _, err := host.Restart(context.Background(), f.actor, projectRepositoryPluginID); !errors.Is(err, stopped) {
		t.Fatal(err)
	}
	if _, err := host.Enable(context.Background(), f.actor, projectRepositoryPluginID, EnableRequest{}); !errors.Is(err, stopped) {
		t.Fatal(err)
	}
	if _, err := host.startAutomatic(context.Background(), projectRepositoryPluginID); !errors.Is(err, stopped) {
		t.Fatal(err)
	}
	if calls != 4 {
		t.Fatalf("pre-start loads = %d", calls)
	}
}

func TestPKGCHECKReloadRetryUsesAlreadyLoadedConfig(t *testing.T) {
	f, host, _ := newHostFixture(t, false, false)
	const line = "fixture.service: broken schema"
	blocked := true
	host.schemaProblem = func(string) (string, bool) { return line, blocked }
	if _, err := host.Start(context.Background(), f.actor, projectRepositoryPluginID); err == nil {
		t.Fatal("broken schema started")
	}
	blocked = false
	host.beforeStart = func(string) error {
		t.Error("reload retry reentered configuration provider")
		return errors.New("reentered provider")
	}
	if failures := host.RetryBlocked(context.Background()); len(failures) > 0 {
		t.Fatal(failures)
	}
}
