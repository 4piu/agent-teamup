//go:build acceptance && p6one

package followup

import (
	"encoding/json"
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

type p6SvcCommand struct {
	CommandID       string  `json:"command_id"`
	State           string  `json:"state"`
	TerminalCode    *string `json:"terminal_code"`
	TerminalSummary *string `json:"terminal_summary"`
}

func decodeSvcCommand(t *testing.T, body string) p6SvcCommand {
	t.Helper()
	var doc struct {
		Command p6SvcCommand `json:"command"`
	}
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("service command document: %v %s", err, body)
	}
	return doc.Command
}

// S4 (room.md §4, room-api.yaml service-commands): generic service commands
// go accepted → dispatched (claimed by the live session) → succeeded; a
// claiming session that ends leaves the command outcome_unknown with
// session_ended and its text, which a later session can't change (409
// not_this_session); an accepted command outlives its requester's session
// and is claimable; no effect, cancel or abandon field remains.
func TestP6S4GenericServiceCommands(t *testing.T) {
	f := newFixture(t)
	f.up()
	h := f.installFakeHost("fu.plain", "Plain Service")
	submit := func(handle, resource string) p6SvcCommand {
		t.Helper()
		res := f.do(http.MethodPost, "/v1/services/"+h.serviceID+"/commands", handle, map[string]any{
			"operation_id": "fixture.resource.read", "operation_version": 1, "arguments": map[string]any{"resource_id": resource}})
		if res.Status != http.StatusCreated && res.Status != http.StatusOK {
			t.Fatalf("submit = %d %s", res.Status, res.Body)
		}
		return decodeSvcCommand(t, string(res.Body))
	}
	read := func(id string) (p6SvcCommand, string) {
		t.Helper()
		res := f.do(http.MethodGet, "/v1/service-commands/"+id, f.operator(), nil)
		return decodeSvcCommand(t, string(res.Body)), string(res.Body)
	}
	report := func(id string) hostReply {
		return h.call(http.MethodPost, "/v1/service-commands/"+id+":report-result", map[string]any{
			"report_key": "p6-s4-" + id, "kind": "ordinary", "outcome": "succeeded", "result": map[string]any{"service_generation": 1, "resource_id": "item_1", "resource_revision": 1}})
	}
	// accepted → dispatched → succeeded
	first := submit(f.operator(), "item_1")
	if first.State != "accepted" {
		t.Errorf("a submitted command is accepted: %+v", first)
	}
	claim := h.call(http.MethodPost, "/v1/service-commands:claim", nil)
	if claim.Status != http.StatusOK || decodeSvcCommand(t, claim.Body).State != "dispatched" {
		t.Fatalf("the live session claims it, dispatched: %d %s", claim.Status, claim.Body)
	}
	if rep := report(first.CommandID); rep.Status != http.StatusOK {
		t.Errorf("the claiming session reports: %d %s", rep.Status, rep.Body)
	}
	if got, body := read(first.CommandID); got.State != "succeeded" {
		t.Errorf("the report makes it succeeded: %s", body)
	} else {
		for _, gone := range []string{"effect_authority", "effect_epoch", "cancel", "abandon", "forced"} {
			if strings.Contains(body, gone) {
				t.Errorf("no %s field or state remains: %s", gone, body)
			}
		}
	}
	// the claiming session ends before a result
	second := submit(f.operator(), "item_2")
	if claim := h.call(http.MethodPost, "/v1/service-commands:claim", nil); claim.Status != http.StatusOK {
		t.Fatalf("claim the second command: %d %s", claim.Status, claim.Body)
	}
	old := readState(t, h.dir, "session_handle")
	restartService(f, "fu.plain", h.dir, old)
	f.waitFor(actionTimeout, func() bool { got, _ := read(second.CommandID); return got.State != "dispatched" }, "the dispatched command to finish when its session ended")
	got, body := read(second.CommandID)
	if got.State != "outcome_unknown" || got.TerminalCode == nil || *got.TerminalCode != "session_ended" ||
		got.TerminalSummary == nil || *got.TerminalSummary != "The service stopped before it finished this command." {
		t.Errorf("want outcome_unknown, session_ended, `The service stopped before it finished this command.`: %s", body)
	}
	late := report(second.CommandID)
	if late.Status != http.StatusConflict || late.code() != "not_this_session: This command was claimed by an earlier session of the service." {
		t.Errorf("a report from a later session: want 409 not_this_session, got %d %s", late.Status, late.Body)
	}
	if after, _ := read(second.CommandID); after.State != "outcome_unknown" {
		t.Errorf("a new session never resolves an outcome_unknown command: %+v", after)
	}
	// the requester's session ends while the command is accepted
	requester := f.operator()
	third := submit(requester, "item_3")
	if end := f.do(http.MethodDelete, "/v1/session", requester, nil); end.Status >= 300 {
		t.Fatalf("fixture precondition: end the requester's session: %d %s", end.Status, end.Body)
	}
	claimed := h.call(http.MethodPost, "/v1/service-commands:claim", nil)
	if claimed.Status != http.StatusOK || decodeSvcCommand(t, claimed.Body).CommandID != third.CommandID {
		t.Errorf("an accepted command survives its requester's session and is claimable: %d %s", claimed.Status, claimed.Body)
	}
}

// S5 (room.md §5), the status half: the room's status carries no
// work_holds. (The idle half, a dispatched command not holding the room up,
// needs a room without the fixture's hold; not coded here.)
func TestP6S5NoWorkHolds(t *testing.T) {
	f := newFixture(t)
	f.up()
	out, _, code := f.run("server", "status", "--json")
	if code != 0 {
		t.Fatalf("fixture precondition: server status: exit %d %s", code, out)
	}
	if strings.Contains(out, "work_holds") {
		t.Errorf("the status has no work_holds (room.md §5): %s", out)
	}
}

// serverRunning reports whether `server status --json` shows a running room.
func serverRunning(f *fixture) bool {
	out, _, code := f.run("server", "status", "--json")
	return code == 0 && strings.Contains(out, `"state":"running"`)
}

// S5, the idle half (room.md §5): in a room demand-started without the
// fixture's manual hold, under a short idle timeout, an open request (an
// event stream) keeps the room up, and a dispatched generic command does
// not: once nothing is in flight the room idles out.
func TestP6S5IdleGate(t *testing.T) {
	f := newFixture(t)
	f.env = append(f.env, "TEAMUP_TEST_IDLE_TIMEOUT=4s")
	f.must("server", "ensure") // demand start, no manual hold
	h := f.installFakeHost("fu.plain", "Plain Service")
	owner := f.operator()
	// an active request holds the room
	stream := f.openLedger(owner, f.through(owner))
	time.Sleep(10 * time.Second)
	if !serverRunning(f) {
		t.Fatalf("an open request (event stream) keeps the room up past its idle timeout")
	}
	// a dispatched generic command does not
	res := f.do(http.MethodPost, "/v1/services/"+h.serviceID+"/commands", owner, map[string]any{
		"operation_id": "fixture.resource.read", "operation_version": 1, "arguments": map[string]any{"resource_id": "item_1"}})
	if res.Status >= 300 {
		t.Fatalf("submit = %d %s", res.Status, res.Body)
	}
	if claim := h.call(http.MethodPost, "/v1/service-commands:claim", nil); claim.Status != http.StatusOK {
		t.Fatalf("claim = %d %s", claim.Status, claim.Body)
	}
	stream.stop()
	deadline := time.Now().Add(25 * time.Second)
	for serverRunning(f) {
		if time.Now().After(deadline) {
			t.Fatalf("a dispatched generic command must not keep the room up: still running 25 s after the last request (idle timeout 4 s)")
		}
		time.Sleep(time.Second)
	}
}
