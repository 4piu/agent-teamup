package plugins

import (
	"context"
	"testing"
)

func TestSchemaProblemSkipsHostAndSuccessfulReloadRetries(t *testing.T) {
	f, host, _ := newHostFixture(t, false, false)
	blocked := true
	const line = "fixture.service: config_schemas schemas/plugin.json: broken; the host is not loaded."
	host.schemaProblem = func(string) (string, bool) { return line, blocked }
	if _, err := host.Start(context.Background(), f.actor, projectRepositoryPluginID); err == nil || err.Error() != line {
		t.Fatalf("schema problem did not block host: %v", err)
	}
	host.mu.Lock()
	n := len(host.processes)
	host.mu.Unlock()
	if n != 0 {
		t.Fatal("blocked bundle launched")
	}
	blocked = false
	if failures := host.RetryBlocked(context.Background()); len(failures) != 0 {
		t.Fatalf("repair retry failed: %v", failures)
	}
	host.mu.Lock()
	n = len(host.processes)
	host.mu.Unlock()
	if n != 1 {
		t.Fatal("repaired enabled host did not start")
	}
}
