//go:build acceptance && p6one

package followup

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// S1-S3 (system/room.md §2-§3, dev-notes f81b688): services without
// generations. The tester's fixture service is the service.

func readState(t *testing.T, dir, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatalf("fixture precondition: read %s: %v", name, err)
	}
	return string(data)
}

// restartService disables and enables the plugin and waits for the new
// process's session.
func restartService(f *fixture, pluginID, dir, oldHandle string) string {
	f.t.Helper()
	_ = os.Remove(filepath.Join(dir, "ready"))
	f.must("plugin", "disable", pluginID, "--json")
	f.must("plugin", "enable", pluginID, "--json")
	var handle string
	f.waitFor(actionTimeout, func() bool {
		data, err := os.ReadFile(filepath.Join(dir, "session_handle"))
		handle = string(data)
		_, ready := os.Stat(filepath.Join(dir, "ready"))
		return err == nil && ready == nil && handle != "" && handle != oldHandle
	}, "the restarted service's new session")
	return handle
}

// S1 (room.md §2): a request from an ended service session is 401
// session_unknown; no service_generation is published.
func TestP6S1EndedSessionCantWrite(t *testing.T) {
	f := newFixture(t)
	f.up()
	h := f.installFakeHost("fu.plain", "Plain Service")
	old := readState(t, h.dir, "session_handle")
	fresh := restartService(f, "fu.plain", h.dir, old)
	for _, call := range []struct{ method, path string }{
		{http.MethodGet, "/v1/session/service-context"},
		{http.MethodPost, "/v1/services/" + h.serviceID + "/changes"},
	} {
		var body any
		if call.method == http.MethodPost {
			body = map[string]any{"changes": []any{}}
		}
		res := f.do(call.method, call.path, old, body)
		if code, _ := errorOf(res); res.Status != http.StatusUnauthorized || code != "session_unknown" {
			t.Errorf("%s %s with the ended session: want 401 session_unknown, got %d %s", call.method, call.path, res.Status, res.Body)
		}
	}
	ctx := f.do(http.MethodGet, "/v1/session/service-context", fresh, nil)
	if ctx.Status != http.StatusOK || strings.Contains(string(ctx.Body), "service_generation") {
		t.Errorf("the live session's service context carries no service_generation: %d %s", ctx.Status, ctx.Body)
	}
	if out, _, code := f.run("plugin", "status", "fu.plain", "--json"); code == 0 && strings.Contains(out, "runtime_generation") {
		t.Errorf("plugin status carries no runtime_generation: %s", out)
	}
}

// S2, S3 (room.md §3): a new session's first ready publication appends one
// service.resources.reset and later ready publications none; each process
// state change appends service.runtime.updated keyed by the service ID.
func TestP6S2ResourcesResetAndRuntimeEvents(t *testing.T) {
	f := newFixture(t)
	f.up()
	owner := f.operator()
	cs := f.installChangeService()
	if res := cs.send(3, 1); res.Status >= 300 {
		t.Fatalf("fixture precondition: publish resources: %d %s", res.Status, res.Body)
	}
	serviceID := readState(t, cs.dir, "service_id")
	live := f.openLedger(owner, f.through(owner))
	defer live.stop()
	old := readState(t, cs.dir, "session_handle")
	restartService(f, cs.id, cs.dir, old)
	f.waitFor(actionTimeout, func() bool { return live.count("service.resources.reset") >= 1 }, "service.resources.reset after the new session's first ready publication")
	time.Sleep(3 * time.Second) // later heartbeats publish ready again
	if n := live.count("service.resources.reset"); n != 1 {
		t.Errorf("one reset per session: %d service.resources.reset events", n)
	}
	if n := live.count("service.runtime.updated"); n < 2 {
		t.Errorf("service.runtime.updated on each process state change (exit, starting, ready): %d events", n)
	}
	text := live.text()
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, "service.runtime.updated") && !strings.Contains(line, serviceID) {
			t.Errorf("service.runtime.updated is keyed by the service ID: %s", line)
		}
		if strings.Contains(line, "service_generation") {
			t.Errorf("no event carries service_generation: %s", line)
		}
	}
}
