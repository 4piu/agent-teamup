//go:build acceptance && managedagents

package followup

// Failed turns drive a real core and
// session-manager host in a scratch room, a managed Codex worker whose app is
// the model-free fake of fake-codex-app (the conformance fixture behind a
// WebSocket-over-socket wrapper). The fake's scenario fixes each turn's outcome:
// `complete`, `fail_unauthorized` (the recorded unauthorized failure shape) or
// `fail_server_overloaded` (another failure). No model call, no live room, and
// no real Codex home: CODEX_HOME is a scratch directory.
//
// Run: FU_BINARY=<core> FU_EXPECTED_SHA256=<sha> FU_SCRATCH=/tmp/tf \
//   go test -tags 'acceptance managedagents' -count=1 -timeout 20m -run '^TestTurnfail' -v ./acceptance/followup

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	tfSignIn   = "Sign in to Codex on this machine, then press Start."
	tfLastFail = "Codex's last turn failed."
)

// newTFRoom starts a room whose Codex app is the fake. turns is the fixture's
// turn/start scenario, counted over the whole room: the first entry is the
// setup turn of the first worker Create.
func newTFRoom(t *testing.T, turns []string, usage401 bool) *codexRoom {
	t.Helper()
	f := newFixture(t)
	codexHome := filepath.Join(f.root, "codex-home")
	f.env = codexEnv(f.env, codexHome)
	r := &codexRoom{f: f, codexHome: codexHome, threads: map[string]bool{}}
	r.work = filepath.Join(f.root, "codex-work")
	r.wrapper = filepath.Join(f.root, "codexwrap")
	r.claudeDir = filepath.Join(f.root, "fakeclaude")
	for _, d := range []string{r.work, r.wrapper, codexHome} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	scenario, _ := json.Marshal(map[string]any{"version": 1, "methods": map[string]any{"turn/start": turns}})
	if err := os.WriteFile(filepath.Join(codexHome, "scenario.json"), scenario, 0o600); err != nil {
		t.Fatal(err)
	}
	f.installSessionManager()
	f.goBuildTagged(".", filepath.Join(r.claudeDir, "claude"), "./acceptance/followup/fake-claude", "acceptance")
	f.goBuildTagged(".", filepath.Join(r.wrapper, "codex"), "./acceptance/followup/fake-codex-app", "acceptance")
	f.goBuild("conformance/fixture-codex-app-server", filepath.Join(r.wrapper, "fixture-codex-app-server"), ".")
	if usage401 {
		touch(t, r.wrapper, "usage-401")
	}
	sectionDoc := map[string]any{"claude_binary": filepath.Join(r.claudeDir, "claude"), "codex_binary": filepath.Join(r.wrapper, "codex")}
	templateDoc := map[string]any{
		"claude-worker": map[string]any{"adapter": "claude-stream-json", "model": "sonnet", "reasoning_effort": "medium"},
		"codex-worker": map[string]any{"adapter": "codex-app-server", "sandbox": "read-only", "approval_policy": "never",
			"base_instructions": "You are a Teamup test worker."},
	}
	section, _ := json.Marshal(sectionDoc)
	f.writeCfg(sessionManagerSettings, string(section))
	tpl, _ := json.Marshal(templateDoc)
	f.writeCfg("templates.json", string(tpl))
	f.up()
	f.must("plugin", "enable", sessionManagerID, "--json")
	r.owner = f.operator()
	r.person = f.sender()
	var doc struct {
		Revision string `json:"revision"`
	}
	f.do(http.MethodGet, "/v1/config", r.owner, nil).decode(t, &doc)
	if put := f.do(http.MethodPut, "/v1/config/settings", r.owner, map[string]any{"expected_revision": doc.Revision, "values": map[string]any{"normal_delay_ms": 0}}); put.Status != http.StatusOK {
		t.Fatalf("TURNFAIL_SETUP_FAILURE: normal_delay_ms 0: %d %s", put.Status, put.Body)
	}
	r.channel = f.channelID(r.owner)
	f.waitFor(60*time.Second, func() bool {
		var hosts struct {
			Hosts []struct {
				HostID string          `json:"host_id"`
				Report json.RawMessage `json:"report"`
			} `json:"hosts"`
		}
		res := f.do(http.MethodGet, "/v1/hosts", r.owner, nil)
		if res.Status != http.StatusOK || json.Unmarshal(res.Body, &hosts) != nil || len(hosts.Hosts) != 1 || string(hosts.Hosts[0].Report) == "null" {
			return false
		}
		r.hostID = hosts.Hosts[0].HostID
		return true
	}, "TURNFAIL_SETUP_FAILURE: the session-manager host listed with its capability report")
	return r
}

// reasonOf is the worker's reported reason text ("" for none).
func (r *codexRoom) reasonOf(member string) string {
	_, _, w := r.worker(member)
	var s *string
	_ = json.Unmarshal(w["reason"], &s)
	if s == nil {
		return ""
	}
	return *s
}

func (r *codexRoom) hostTrace() string {
	raw, _ := os.ReadFile(filepath.Join(r.f.teamup(), "logs", "plugins", "teamup.session-manager.trace"))
	return string(raw)
}

func (r *codexRoom) hostLog() string {
	raw, _ := os.ReadFile(filepath.Join(r.f.teamup(), "logs", "plugins", "teamup.session-manager.stderr.log"))
	return string(raw)
}

// seenBy is the read state of a message for one member, as `chat show` gives it.
func (r *codexRoom) seenBy(msg, member string) (state string, seen bool) {
	r.f.t.Helper()
	out, _, code := r.f.run("show", msg, "--json")
	if code != 0 {
		r.f.t.Fatalf("chat show %s exited %d", msg, code)
	}
	var doc struct {
		ReadState []struct {
			MemberID string  `json:"member_id"`
			State    string  `json:"state"`
			SeenAt   *string `json:"seen_at"`
		} `json:"read_state"`
		Message struct {
			ReadState []struct {
				MemberID string  `json:"member_id"`
				State    string  `json:"state"`
				SeenAt   *string `json:"seen_at"`
			} `json:"read_state"`
		} `json:"message"`
	}
	_ = json.Unmarshal([]byte(out), &doc)
	for _, s := range append(doc.ReadState, doc.Message.ReadState...) {
		if s.MemberID == member {
			return s.State, s.SeenAt != nil
		}
	}
	r.f.t.Fatalf("TURNFAIL_SETUP_FAILURE: no read state for %s on %s: %s", member, msg, out)
	return "", false
}

func tfTurns(first string, rest ...string) []string {
	// The first entry is the setup turn of the worker's Create; pad so no other
	// turn takes the default.
	turns := append([]string{first}, rest...)
	for i := 0; i < 20; i++ {
		turns = append(turns, rest[len(rest)-1])
	}
	return turns
}

// every turn after Create fails with the recorded
// Unauthorized shape.
func TestTurnfailUnauthorizedStopsTheWorker(t *testing.T) {
	r := newTFRoom(t, tfTurns("complete", "fail_unauthorized"), false)
	m := r.createCodex("unauthorized-worker", "auto")
	first := r.f.post(r.person, r.channel, m, "(UNAUTHORIZED) Reply with OK.", nil)
	r.f.waitFor(30*time.Second, func() bool { s, _, _ := r.worker(m); return s == "needs_you" },
		"the worker reads needs_you after the unauthorized turn")
	if got := r.reasonOf(m); got != tfSignIn {
		t.Errorf("needs_you text = %q, want %q", got, tfSignIn)
	}
	if tr := r.hostTrace(); !strings.Contains(tr, "turn ended for ") || !strings.Contains(tr, ": failed") {
		t.Errorf("the host trace has no `turn ended for <batch>: failed` row:\n%s", tr)
	}
	// The next mail is held for the stopped worker, never offered to the app.
	second := r.f.post(r.person, r.channel, m, "(MAIL-WAITING-FOR-SIGN-IN) Reply with OK.", nil)
	time.Sleep(5 * time.Second)
	if _, seen := r.seenBy(second.ID, m); seen {
		t.Errorf("the second mail was seen by the stopped worker")
	}
	_ = first
}

// One turn fails another way, the next succeeds.
func TestTurnfailOtherFailureWarnsThenClears(t *testing.T) {
	r := newTFRoom(t, []string{"complete", "fail_server_overloaded", "complete", "complete", "complete", "complete", "complete", "complete"}, false)
	m := r.createCodex("overloaded-worker", "auto")
	first := r.f.post(r.person, r.channel, m, "(OVERLOADED) Reply with OK.", nil)
	// The raw worker object from the read that shows the warning.
	var warned map[string]json.RawMessage
	r.f.waitFor(30*time.Second, func() bool {
		_, _, w := r.worker(m)
		var reason *string
		_ = json.Unmarshal(w["reason"], &reason)
		warned = w
		return reason != nil && *reason == tfLastFail
	}, "the warning after the failed turn")
	if s, sub, _ := r.worker(m); s != "running" || sub != "idle" {
		t.Errorf("the worker stays usable, got %s · %s", s, sub)
	}
	if _, seen := r.seenBy(first.ID, m); !seen {
		t.Errorf("the first mail was taken by the worker")
	}
	// The detail is the message on this worker's own host log line.
	logged := "worker " + m + ": Codex's turn failed: "
	log := r.hostLog()
	at := strings.Index(log, logged)
	if at < 0 {
		t.Errorf("the host log has no `%s<message>` line", logged)
	} else if want, _, _ := strings.Cut(log[at+len(logged):], "\n"); want == "" {
		t.Errorf("the host log line for %s has no message", m)
	} else if !jsonStringEquals(warned["reason_detail"], want) {
		t.Errorf("the worker's reason detail is %s, want the host log line's message %q", warned["reason_detail"], want)
	}
	second := r.f.post(r.person, r.channel, m, "(RECOVERY) Reply with OK.", nil)
	r.f.waitFor(30*time.Second, func() bool { _, seen := r.seenBy(second.ID, m); return seen }, "mail flows after the failed turn")
	// Recovery: the reason and the detail are both explicit JSON null in one read.
	var recovered map[string]json.RawMessage
	r.f.waitFor(30*time.Second, func() bool {
		_, _, w := r.worker(m)
		recovered = w
		return string(w["reason"]) == "null"
	}, "the warning clears once a later turn succeeds")
	if got := string(recovered["reason_detail"]); got != "null" {
		t.Errorf("the reason detail clears with the warning as JSON null, got %q (reason %s)", got, recovered["reason"])
	}
}

func jsonStringEquals(raw json.RawMessage, want string) bool {
	var got string
	return json.Unmarshal(raw, &got) == nil && got == want
}

// The setup turn of a Clear fails.
func TestTurnfailClearWithFailedSetupTurnFails(t *testing.T) {
	r := newTFRoom(t, tfTurns("complete", "fail_unauthorized"), false)
	m := r.createCodex("clear-setup-worker", "auto")
	old := r.thread(m)
	c := r.run(m, "clear", nil, 120*time.Second)
	if c.State != "failed" || c.text() != tfSignIn {
		t.Errorf("clear = state %q text %q, want failed with %q", c.State, c.text(), tfSignIn)
	}
	if now := r.thread(m); now != old {
		t.Errorf("the old conversation stays the worker's: %s, now %s", old, now)
	}
	raw, _ := os.ReadFile(filepath.Join(r.wrapper, "app-calls.jsonl"))
	if !strings.Contains(string(raw), `"thread/delete"`) {
		t.Errorf("the failed setup thread was not deleted (app-calls: %q)", raw)
	}
}
