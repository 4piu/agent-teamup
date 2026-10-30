//go:build acceptance && p62a

package followup

import (
	"bufio"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"
)

// K-1 (contract §5): create a Codex worker with real Codex.
func TestP62aK1CreateCodexWorker(t *testing.T) {
	r := newP62Room(t)
	m := r.createCodex("k1-worker", "auto")
	thread := r.thread(m)
	lines := r.rollout(thread)
	if n := userTurns(lines); n != 1 {
		t.Errorf("the thread holds exactly one user turn (the onboarding turn), got %d", n)
	}
	if countLines(lines, p62Onboarding) == 0 {
		t.Errorf("the one user turn is %q", p62Onboarding)
	}
	if got := r.autocompact(m); got != `"auto"` {
		t.Errorf("worker.autocompact = %s, want \"auto\"", got)
	}
	doc := r.memberDoc(m)
	if !strings.Contains(doc, `"presence":"online"`) {
		t.Errorf("the member is online under codex:%s: %s", thread, doc)
	}
}

// K-2: mail lands only when Codex is idle, and none is lost.
func TestP62aK2MailLandsOnlyWhenIdle(t *testing.T) {
	r := newP62Room(t)
	m := r.createCodex("k2-worker", "auto")
	r.turn(m, "(LANDED-IDLE) Do nothing and end your turn.", "LANDED-IDLE", 150*time.Second)
	thread := r.thread(m)
	r.say(m, "(LANDED-FIRST) Run the shell command `sleep 30`, then end your turn.")
	r.waitSub(m, "running", "busy", 60*time.Second)
	r.say(m, "(LANDED-SECOND) Do nothing and end your turn.")
	r.say(m, "(LANDED-THIRD) Do nothing and end your turn.")
	// Mail sent during a turn is held and lands after it, never lost: all three
	// messages reach the native thread, and the worker is back idle.
	for _, token := range []string{"LANDED-FIRST", "LANDED-SECOND", "LANDED-THIRD"} {
		tok := token
		r.f.waitFor(240*time.Second, func() bool { return userLinesWith(r.rolloutNow(thread), tok) > 0 }, "the message "+tok+" reaches the native thread: mail sent during a turn is held and lands after it, never lost")
	}
	r.waitIdle(m, 240*time.Second)
	lines := r.rollout(thread)
	for _, tok := range []string{"LANDED-SECOND", "LANDED-THIRD"} {
		if userTurns(lines) < 3 || countLines(lines, tok) == 0 {
			t.Errorf("the native thread holds the message that asked for %s", tok)
		}
	}
}

// K-3: Stop and Start resume the same thread under a new nonce; the old
// nonce's hello is refused.
func TestP62aK3StopStartResumes(t *testing.T) {
	r := newP62Room(t)
	m := r.createCodex("k3-worker", "auto")
	thread := r.thread(m)
	_, before := r.mcpChild(m)
	if before == nil || before["TEAMUP_MANAGED_NONCE"] == "" {
		t.Fatalf("the managed connector runs with its launch environment: %v", before)
	}
	if c := r.run(m, "stop", nil, 60*time.Second); c.State != "done" {
		t.Fatalf("stop: %+v", c)
	}
	r.f.waitFor(30*time.Second, func() bool { s, _, _ := r.worker(m); return s == "stopped" }, "worker stopped")
	if c := r.run(m, "start", nil, 90*time.Second); c.State != "done" {
		t.Fatalf("start: %+v", c)
	}
	r.waitIdle(m, 90*time.Second)
	if got := r.thread(m); got != thread {
		t.Errorf("Start resumes the same thread: %s then %s", thread, got)
	}
	_, after := r.mcpChild(m)
	if after == nil || after["TEAMUP_MANAGED_NONCE"] == before["TEAMUP_MANAGED_NONCE"] {
		t.Errorf("the MCP child is spawned with the new nonce: old %s new %v", before["TEAMUP_MANAGED_NONCE"], after)
	}
	conn, err := net.Dial("unix", filepath.Join(r.f.project, ".teamup", "runtime", "host-link.sock"))
	if err != nil {
		t.Fatalf("fixture precondition: the host's managed link: %v", err)
	}
	defer conn.Close()
	hello, _ := json.Marshal(map[string]any{"type": "hello", "protocol": 1, "member_id": m, "launch_nonce": before["TEAMUP_MANAGED_NONCE"]})
	_, _ = conn.Write(append(hello, '\n'))
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	line, _ := bufio.NewReader(conn).ReadString('\n')
	if !strings.Contains(line, `"refused"`) || !strings.Contains(line, "stale_launch") {
		t.Errorf("a stale-nonce hello is refused with stale_launch: %q", line)
	}
	if lines := r.rollout(thread); countLines(lines, p62Onboarding) == 0 {
		t.Errorf("the history is kept")
	}
}

// K-4: killing the host recovers the worker on the same thread.
func TestP62aK4HostRestartRecovers(t *testing.T) {
	r := newP62Room(t)
	m := r.createCodex("k4-worker", "auto")
	thread := r.thread(m)
	hosts := p62Processes(r.f.root, "teamup-session-manager")
	if len(hosts) == 0 {
		t.Fatalf("fixture precondition: find the session-manager process under %s", r.f.root)
	}
	for _, h := range hosts {
		pid, _, _ := strings.Cut(h, " ")
		n := 0
		for _, c := range pid {
			n = n*10 + int(c-'0')
		}
		_ = syscall.Kill(n, syscall.SIGKILL)
	}
	r.f.waitFor(180*time.Second, func() bool {
		s, b, _ := r.worker(m)
		return s == "running" && b == "idle" && len(p62Processes(r.f.root, "teamup-session-manager")) > 0
	}, "the worker back running · idle after the host restarted, with no action")
	if got := r.thread(m); got != thread {
		t.Errorf("recovered on the same thread: %s then %s", thread, got)
	}
}

// K-5: change_model is done once thread/read shows the pair; the next turn uses it.
func TestP62aK5ChangeModel(t *testing.T) {
	r := newP62Room(t)
	m := r.createCodex("k5-worker", "auto")
	model, effort := r.cheapModel()
	next := "medium"
	for _, a := range r.adapters()["codex-app-server"].Models {
		if a.Model == model {
			for _, e := range a.Efforts {
				if e != effort {
					next = e
				}
			}
		}
	}
	turnsBefore := countLines(r.rollout(r.thread(m)), `"type":"turn_context"`)
	if c := r.run(m, "change_model", map[string]any{"model": model, "effort": next}, 90*time.Second); c.State != "done" {
		t.Fatalf("change_model: %+v", c)
	}
	_, _, w := r.worker(m)
	if !strings.Contains(string(w["effort"]), next) {
		t.Errorf("the worker reports effort %s: %s", next, w["effort"])
	}
	r.turn(m, "(MODEL-CHANGED) Do nothing and end your turn.", "MODEL-CHANGED", 150*time.Second)
	var last string
	turnsAfter := 0
	for _, l := range r.rollout(r.thread(m)) {
		if strings.Contains(l, `"type":"turn_context"`) {
			last = l
			turnsAfter++
		}
	}
	// The context must come from a turn that began after change_model: the
	// worker answered, so there is a new native turn (a new turn_context).
	if turnsAfter <= turnsBefore {
		t.Fatalf("the worker's reply came from a new native turn after change_model: turn contexts before %d, after %d", turnsBefore, turnsAfter)
	}
	if !strings.Contains(last, model) || !strings.Contains(last, `"effort":"`+next+`"`) {
		t.Errorf("the next turn's turn_context uses %s/%s: %s", model, next, last)
	}
}

// K-6: stop_task interrupts a running turn.
func TestP62aK6StopTask(t *testing.T) {
	r := newP62Room(t)
	m := r.createCodex("k6-worker", "auto")
	// Create runs the worker's own onboarding turn, which completed: count it.
	completedBefore := countLines(r.rolloutNow(r.thread(m)), `"type":"task_complete"`)
	r.say(m, "(K6-NEVER) Run the shell command `sleep 90`, then end your turn.")
	r.waitSub(m, "running", "busy", 60*time.Second)
	if c := r.run(m, "stop_task", nil, 60*time.Second); c.State != "done" {
		t.Fatalf("stop_task: %+v", c)
	}
	r.waitIdle(m, 60*time.Second)
	if countLines(r.rollout(r.thread(m)), `"turn_aborted"`) == 0 {
		t.Errorf("the native turn ended interrupted (turn_aborted)")
	}
	// The interrupted turn did not finish its task: the native turn was aborted
	// and never completed, so no task_complete follows the onboarding turn's.
	if got := countLines(r.rollout(r.thread(m)), `"type":"task_complete"`); got != completedBefore {
		t.Errorf("the interrupted turn did not finish its task: task_complete count %d, was %d before it", got, completedBefore)
	}
}

// K-7: compact on an idle worker.
func TestP62aK7Compact(t *testing.T) {
	r := newP62Room(t)
	m := r.createCodex("k7-worker", "auto")
	r.turn(m, "(K7-READY) Do nothing and end your turn.", "K7-READY", 150*time.Second)
	// Compact needs the worker idle.
	r.waitIdle(m, 60*time.Second)
	if c := r.run(m, "compact", nil, 180*time.Second); c.State != "done" {
		t.Fatalf("compact: %+v", c)
	}
	r.f.waitFor(120*time.Second, func() bool { return countLines(r.rollout(r.thread(m)), `"compacted"`) > 0 }, "the native compaction record")
}

// K-8: clear starts a new thread through Create; the old one stays readable.
func TestP62aK8Clear(t *testing.T) {
	r := newP62Room(t)
	m := r.createCodex("k8-worker", "auto")
	old := r.thread(m)
	if c := r.run(m, "clear", nil, 240*time.Second); c.State != "done" {
		t.Fatalf("clear: %+v", c)
	}
	r.waitIdle(m, 120*time.Second)
	fresh := r.thread(m)
	r.threads[fresh] = true
	if fresh == old {
		t.Fatalf("clear gives a new thread, got %s again", old)
	}
	if n := userTurns(r.rollout(fresh)); n != 1 {
		t.Errorf("the new thread holds the onboarding turn only, got %d user turns", n)
	}
	n := r.native(r.work)
	if got := n.call("thread/read", map[string]any{"threadId": old, "includeTurns": false}); strings.HasPrefix(got, "error:") {
		t.Errorf("the old thread stays readable in Codex: %s", got)
	}
}

// K-9: remove with keep, archive and delete, each on its own worker.
func TestP62aK9Remove(t *testing.T) {
	r := newP62Room(t)
	threads := map[string]string{}
	for _, mode := range []string{"keep", "archive", "delete"} {
		m := r.createCodex("k9-"+mode, "auto")
		threads[mode] = r.thread(m)
		if c := r.run(m, "remove", map[string]any{"conversation": mode}, 90*time.Second); c.State != "done" {
			t.Fatalf("remove %s: %+v", mode, c)
		}
	}
	n := r.native(r.work)
	list := func(archived bool) string {
		return n.call("thread/list", map[string]any{"cwd": r.work, "archived": archived, "limit": 100})
	}
	if live := list(false); !strings.Contains(live, threads["keep"]) || strings.Contains(live, threads["archive"]) || strings.Contains(live, threads["delete"]) {
		t.Errorf("keep stays listed; archive and delete do not: %s", live)
	}
	if arch := list(true); !strings.Contains(arch, threads["archive"]) || strings.Contains(arch, threads["delete"]) {
		t.Errorf("archive is archived, delete is gone: %s", arch)
	}
	if got := n.call("thread/read", map[string]any{"threadId": threads["delete"], "includeTurns": false}); !strings.HasPrefix(got, "error:") {
		t.Errorf("delete removed the thread: %s", got)
	}
}

// K-10: a Codex thread made in the folder is a candidate and runs as a
// worker with no onboarding turn.
func TestP62aK10AddExisting(t *testing.T) {
	r := newP62Room(t)
	model, effort := r.cheapModel()
	n := r.native(r.work)
	// The host lists adoptable threads under its project root (ListThreads(project)):
	// the thread is made in the room's project folder, a scratch directory.
	res := n.call("thread/start", map[string]any{"cwd": r.f.project, "model": model, "reasoningEffort": effort, "sandbox": "read-only", "approvalPolicy": "never", "ephemeral": false})
	var started struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	if err := json.Unmarshal([]byte(res), &started); err != nil || started.Thread.ID == "" {
		t.Fatalf("fixture precondition: native thread/start: %v %s", err, res)
	}
	thread := started.Thread.ID
	r.threads[thread] = true
	n.call("turn/start", map[string]any{"threadId": thread, "input": []map[string]any{{"type": "text", "text": "Reply with OK."}}})
	n.waitMethod("turn/completed", 150*time.Second)
	// The producing app-server holds the thread's writer while it runs; close it
	// before the host adopts the thread (a second app-server would refuse with
	// "already has an active writer").
	n.close()
	// Candidates are re-read on every heartbeat (dev-notes 7082b44, 9ddd613): a
	// thread made after the host started appears within one heartbeat interval
	// (the service default, 30 s) plus 1 s, with no restart.
	r.f.waitFor(31*time.Second, func() bool {
		for _, c := range r.adapters()["codex-app-server"].Candidates {
			if c.Conversation == thread {
				return true
			}
		}
		return false
	}, "the thread in the Codex adapter's candidates")
	res2 := r.f.do(http.MethodPost, "/v1/workers", r.owner, map[string]any{"kind": "add_existing", "idempotency_key": "p62-k10", "args": map[string]any{
		"host": r.hostID, "template": "codex-worker", "adapter": "codex-app-server", "conversation": thread, "display_name": "k10-worker", "description": "", "autocompact": "auto"}})
	if res2.Status != http.StatusCreated {
		t.Fatalf("add_existing = %d %s", res2.Status, res2.Body)
	}
	var c struct {
		MemberID string `json:"member_id"`
		Command  p62Cmd `json:"command"`
	}
	res2.decode(t, &c)
	if cmd := r.waitCmd(c.MemberID, c.Command.CommandID, 120*time.Second); cmd.State != "done" {
		t.Fatalf("add_existing ends done: %+v", cmd)
	}
	r.waitIdle(c.MemberID, 120*time.Second)
	if got := r.thread(c.MemberID); got != thread {
		t.Errorf("the worker runs the existing thread: %s vs %s", got, thread)
	}
	if got := userTurns(r.rollout(thread)); got != 1 || countLines(r.rollout(thread), p62Onboarding) != 0 {
		t.Errorf("no onboarding turn is added to an existing thread: %d user turns", got)
	}
}

// K-10b (extra arm, dev-notes b0fd127): a conversation still open in another
// Codex window is refused with its own text, and no worker is left.
func TestP62aK10bOpenInAnotherWindow(t *testing.T) {
	r := newP62Room(t)
	model, effort := r.cheapModel()
	n := r.native(r.work)
	res := n.call("thread/start", map[string]any{"cwd": r.f.project, "model": model, "reasoningEffort": effort, "sandbox": "read-only", "approvalPolicy": "never", "ephemeral": false})
	var started struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	if err := json.Unmarshal([]byte(res), &started); err != nil || started.Thread.ID == "" {
		t.Fatalf("fixture precondition: native thread/start: %v %s", err, res)
	}
	thread := started.Thread.ID
	r.threads[thread] = true
	n.call("turn/start", map[string]any{"threadId": thread, "input": []map[string]any{{"type": "text", "text": "Reply with OK."}}})
	n.waitMethod("turn/completed", 150*time.Second)
	// The producer stays open on purpose: it is "another Codex window".
	r.f.waitFor(31*time.Second, func() bool {
		for _, c := range r.adapters()["codex-app-server"].Candidates {
			if c.Conversation == thread {
				return true
			}
		}
		return false
	}, "the thread in the Codex adapter's candidates")
	res2 := r.f.do(http.MethodPost, "/v1/workers", r.owner, map[string]any{"kind": "add_existing", "idempotency_key": "p62-k10b", "args": map[string]any{
		"host": r.hostID, "template": "codex-worker", "adapter": "codex-app-server", "conversation": thread, "display_name": "k10b-worker", "description": "", "autocompact": "auto"}})
	if res2.Status != http.StatusCreated {
		t.Fatalf("add_existing = %d %s", res2.Status, res2.Body)
	}
	var c struct {
		MemberID string `json:"member_id"`
		Command  p62Cmd `json:"command"`
	}
	res2.decode(t, &c)
	cmd := r.waitCmd(c.MemberID, c.Command.CommandID, 120*time.Second)
	if cmd.State != "failed" || cmd.text() != "This conversation is open in another Codex window. Close it there, then add it again." {
		t.Errorf("add_existing of a conversation open elsewhere fails with its text: %+v", cmd)
	}
	for _, m := range r.f.members(r.owner) {
		if m.ID == c.MemberID && m.Membership == "active" {
			t.Errorf("a failed add_existing leaves no worker: member %s is still active", m.ID)
		}
	}
}

// K-11: the auto-compact limit, Codex (real) and Claude Code (fake-claude argv).
func TestP62aK11Autocompact(t *testing.T) {
	r := newP62Room(t)
	m := r.createCodex("k11-worker", 151337)
	if len(p62Processes("app-server", "model_auto_compact_token_limit=151337")) == 0 {
		t.Errorf("the app-server argv holds -c model_auto_compact_token_limit=151337")
	}
	if got := r.autocompact(m); got != "151337" {
		t.Errorf("the report says 151337, got %s", got)
	}
	c := r.run(m, "change_autocompact", map[string]any{"autocompact": 203337}, 60*time.Second)
	if c.State != "done" || c.text() != p62Applies {
		t.Errorf("change_autocompact while running is done with %q: %+v", p62Applies, c)
	}
	if got := r.autocompact(m); got != "151337" {
		t.Errorf("the report still says 151337 until the next start, got %s", got)
	}
	for _, bad := range []any{99999, 1000001} {
		c := r.run(m, "change_autocompact", map[string]any{"autocompact": bad}, 60*time.Second)
		if c.State != "refused" || c.text() != "The auto-compact limit for Codex must be between 100000 and 1000000 tokens." {
			t.Errorf("autocompact %v out of range is refused with the range text: %+v", bad, c)
		}
	}
	r.run(m, "stop", nil, 60*time.Second)
	r.f.waitFor(30*time.Second, func() bool { s, _, _ := r.worker(m); return s == "stopped" }, "worker stopped")
	r.run(m, "start", nil, 90*time.Second)
	r.waitIdle(m, 90*time.Second)
	if got := r.autocompact(m); got != "203337" {
		t.Errorf("after Stop and Start the report says 203337, got %s", got)
	}
	if len(p62Processes("app-server", "model_auto_compact_token_limit=203337")) == 0 {
		t.Errorf("the new app-server argv holds model_auto_compact_token_limit=203337")
	}
	// Claude Code: the same, by argv (fake-claude, no model).
	res := r.f.do(http.MethodPost, "/v1/workers", r.owner, map[string]any{"kind": "create", "idempotency_key": "p62-k11-claude", "args": map[string]any{
		"host": r.hostID, "template": "claude-worker", "folder": r.f.project, "model": "sonnet", "effort": "medium", "display_name": "k11-claude", "description": "", "autocompact": 120000}})
	if res.Status != http.StatusCreated {
		t.Fatalf("Claude create with autocompact = %d %s", res.Status, res.Body)
	}
	var cc struct {
		MemberID string `json:"member_id"`
		Command  p62Cmd `json:"command"`
	}
	res.decode(t, &cc)
	r.waitCmd(cc.MemberID, cc.Command.CommandID, 60*time.Second)
	r.f.waitFor(60*time.Second, func() bool { s, _, _ := r.worker(cc.MemberID); return s == "running" }, "Claude worker running")
	files, _ := filepath.Glob(filepath.Join(r.claudeDir, "records", "launch-*.json"))
	found := false
	for _, f := range files {
		data, _ := os.ReadFile(f)
		var l struct {
			Args []string          `json:"args"`
			Env  map[string]string `json:"env"`
		}
		if json.Unmarshal(data, &l) != nil || l.Env["TEAMUP_MANAGED_MEMBER"] != cc.MemberID {
			continue
		}
		found = true
		if v, ok := p62ArgValue(l.Args, "--autocompact"); !ok || v != "120000" {
			t.Errorf("Claude's argv holds --autocompact 120000: %q", l.Args)
		}
		ai, mi := -1, -1
		for i, a := range l.Args {
			if a == "--autocompact" {
				ai = i
			}
			if a == "--mcp-config" {
				mi = i
			}
		}
		if ai < 0 || mi < 0 || ai > mi {
			t.Errorf("--autocompact comes before --mcp-config: %q", l.Args)
		}
	}
	if !found {
		t.Errorf("the fake Claude recorded no managed launch for %s", cc.MemberID)
	}
	if c := r.run(cc.MemberID, "change_autocompact", map[string]any{"autocompact": 5}, 60*time.Second); c.State != "refused" || c.text() != "The auto-compact limit for Claude Code must be between 100000 and 1000000 tokens." {
		t.Errorf("Claude out of range is refused with the range text: %+v", c)
	}
	// The room's own store (Alice, dev-notes a8653cc, K-11): the command kind is
	// admitted, never a 507 from the worker_commands kind CHECK, and the list
	// returns it with that kind.
	adm := r.f.do(http.MethodPost, "/v1/workers/"+cc.MemberID+"/commands", r.owner, map[string]any{"kind": "change_autocompact", "args": map[string]any{"autocompact": 200000}, "idempotency_key": "p62-k11-admit-" + randomHex32()[:10]})
	if adm.Status != http.StatusCreated {
		t.Errorf("K-11 change_autocompact {autocompact: 200000} is admitted (201), got %d %s", adm.Status, adm.Body)
	}
	var page struct {
		Items []struct {
			Kind string `json:"kind"`
		} `json:"items"`
	}
	r.f.do(http.MethodGet, "/v1/workers/"+cc.MemberID+"/commands?limit=1", r.owner, nil).decode(t, &page)
	if len(page.Items) != 1 || page.Items[0].Kind != "change_autocompact" {
		t.Errorf("K-11 GET …/commands?limit=1 returns the admitted command with kind change_autocompact: %+v", page.Items)
	}
}

// K-12: the capability report lists the Claude and Codex adapters with exactly
// the values of interfaces/p6-2a.yaml (unchanged by P6-3, which adds the third
// adapter, opencode-service, covered by O-14, and P6-2b the fourth, copilot-acp,
// covered by CP-1).
func TestP62aK12CapabilityReport(t *testing.T) {
	r := newP62Room(t)
	got := r.adapters()
	if len(got) != 4 {
		t.Fatalf("GET /v1/hosts lists claude-stream-json, codex-app-server, copilot-acp and opencode-service: %+v", got)
	}
	want := map[string][3]bool{"claude-stream-json": {false, false, true}, "codex-app-server": {true, true, true}}
	for id, caps := range want {
		a, ok := got[id]
		if !ok || a.Capabilities == nil {
			t.Errorf("%s has capabilities: %+v", id, a)
			continue
		}
		if a.Capabilities.Compact != caps[0] || a.Capabilities.StopTask != caps[1] || a.Capabilities.ChangeModel != caps[2] {
			t.Errorf("%s capabilities = %+v, want compact=%v stop_task=%v change_model=%v", id, *a.Capabilities, caps[0], caps[1], caps[2])
		}
		if a.Autocompact == nil || a.Autocompact.Min != 100000 || a.Autocompact.Max != 1000000 {
			t.Errorf("%s autocompact = %+v, want 100000..1000000", id, a.Autocompact)
		}
	}
	var raw struct {
		Hosts []struct {
			Report struct {
				Adapters []struct {
					Adapter string `json:"adapter"`
				} `json:"adapters"`
			} `json:"report"`
		} `json:"hosts"`
	}
	r.f.do(http.MethodGet, "/v1/hosts", r.owner, nil).decode(t, &raw)
	if len(raw.Hosts) == 1 && len(raw.Hosts[0].Report.Adapters) == 4 && (raw.Hosts[0].Report.Adapters[0].Adapter != "claude-stream-json" || raw.Hosts[0].Report.Adapters[1].Adapter != "codex-app-server" || raw.Hosts[0].Report.Adapters[2].Adapter != "copilot-acp" || raw.Hosts[0].Report.Adapters[3].Adapter != "opencode-service") {
		t.Errorf("adapters are in adapter_id order: %+v", raw.Hosts[0].Report.Adapters)
	}
}

// K-13: a thread deleted natively while the worker is stopped needs you.
func TestP62aK13ConversationLost(t *testing.T) {
	r := newP62Room(t)
	m := r.createCodex("k13-worker", "auto")
	thread := r.thread(m)
	r.run(m, "stop", nil, 60*time.Second)
	r.f.waitFor(30*time.Second, func() bool { s, _, _ := r.worker(m); return s == "stopped" }, "worker stopped")
	n := r.native(r.work)
	if got := n.call("thread/delete", map[string]any{"threadId": thread}); strings.HasPrefix(got, "error:") {
		t.Fatalf("fixture precondition: delete the thread natively: %s", got)
	}
	r.run(m, "start", nil, 90*time.Second)
	r.f.waitFor(90*time.Second, func() bool { s, _, _ := r.worker(m); return s == "needs_you" }, "worker needs_you")
	if !strings.Contains(r.memberDoc(m), "The conversation can't be opened. Clear it to start a new one, or remove the worker.") {
		t.Errorf("needs_you carries the R-23 text: %s", r.memberDoc(m))
	}
}

// K-14: an onboarding turn that never completes fails the create and leaves
// no thread. The gate wrapper withholds turn/completed (fake-codex-gate).
func TestP62aK14CreateFailureRollsBack(t *testing.T) {
	r := newP62Room(t)
	if err := os.WriteFile(filepath.Join(r.wrapper, "gate-on"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(filepath.Join(r.wrapper, "gate-on")) })
	model, effort := r.cheapModel()
	res := r.f.do(http.MethodPost, "/v1/workers", r.owner, map[string]any{"kind": "create", "idempotency_key": "p62-k14", "args": map[string]any{
		"host": r.hostID, "template": "codex-worker", "folder": r.work, "model": model, "effort": effort, "display_name": "k14-worker", "description": "", "autocompact": "auto"}})
	if res.Status != http.StatusCreated {
		t.Fatalf("create = %d %s", res.Status, res.Body)
	}
	var c struct {
		MemberID string `json:"member_id"`
		Command  p62Cmd `json:"command"`
	}
	res.decode(t, &c)
	// Timing starts only when the fault is really in place (dev-notes 337b11b):
	// the host has an operation record for this command and the gate has seen
	// the onboarding turn's native turn ID.
	var turnAt time.Time
	r.f.waitFor(60*time.Second, func() bool {
		return r.hostOperation(c.Command.CommandID) && func() bool { id, at := r.gateTurn(); turnAt = at; return id != "" }()
	}, "an operation record and the onboarding turn's native turn ID")
	budget := 120*time.Second + 15*time.Second
	cmd := r.waitCmd(c.MemberID, c.Command.CommandID, budget+time.Until(turnAt))
	if took := time.Since(turnAt); took > budget {
		t.Errorf("the create gives up at its 120 s onboarding limit, after %s from the onboarding turn", took)
	}
	if cmd.State != "failed" || cmd.text() != "Codex didn't finish setting up the conversation." {
		t.Errorf("the create fails with the codex_create_timeout text: %+v", cmd)
	}
	_ = os.Remove(filepath.Join(r.wrapper, "gate-on"))
	n := r.native(r.work)
	for _, archived := range []bool{false, true} {
		if got := n.call("thread/list", map[string]any{"cwd": r.work, "archived": archived, "limit": 100}); regexp.MustCompile(p62UUID).MatchString(got) {
			t.Errorf("no thread is left in %s (archived=%v): %s", r.work, archived, got)
		}
	}
}

// K-15: the old route is gone.
func TestP62aK15OldRouteGone(t *testing.T) {
	f := newFixture(t)
	core := f.selectedCore() // the exact core under test, installed in the fixture project
	run := func(args ...string) (string, int) {
		cmd := exec.Command(core, args...)
		cmd.Dir = f.project
		var env []string
		for _, kv := range f.env {
			if !strings.HasPrefix(kv, "TEAMUP_") {
				env = append(env, kv)
			}
		}
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		}
		return string(out), code
	}
	out, code := run("connector", "codex", "mcp", "--codex-bin", "/bin/true", "--binding-id", "bnd_x", "--driver-socket", "/nonexistent.sock")
	if code == 0 || !strings.Contains(out, "usage") {
		t.Errorf("the seven-argument form is refused as an unknown form (usage, non-zero): %d %s", code, out)
	}
	out, code = run("connector", "codex", "mcp", "--managed")
	if code == 0 || !strings.Contains(out, "Managed Codex needs the host's launch environment.") {
		t.Errorf("--managed without the launch environment exits with the contract text: %d %s", code, out)
	}
	root := f.repoRoot()
	for _, dir := range []string{"cmd", "internal", "plugins", "protocol", "conformance", "acceptance"} {
		_ = filepath.WalkDir(filepath.Join(root, dir), func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "p62a_cases_test.go") || strings.HasSuffix(path, "/internal/archtest/p62a_test.go") {
				return nil
			}
			data, _ := os.ReadFile(path)
			if strings.Contains(string(data), "internal/codexdriver") || strings.Contains(string(data), "managed_driver") && strings.Contains(path, "connectors/codex") {
				t.Errorf("%s still names the retired Codex driver route", path)
			}
			return nil
		})
	}
	if _, err := os.Stat(filepath.Join(root, "plugins", "session-manager", "internal", "codexdriver")); err == nil {
		t.Errorf("plugins/session-manager/internal/codexdriver is deleted")
	}
	if _, err := os.Stat(filepath.Join(root, "plugins", "session-manager", "internal", "claudedriver")); err == nil {
		t.Errorf("claudedriver is renamed managedlink")
	}
	// The shared connector package names no app (archtest rule).
	shared := filepath.Join(root, "internal", "connectors", "connectorchat", "managedlink")
	files, _ := filepath.Glob(filepath.Join(shared, "*.go"))
	if len(files) == 0 {
		t.Errorf("internal/connectors/connectorchat/managedlink exists")
	}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		data, _ := os.ReadFile(file)
		for _, app := range []string{"claude", "codex", "copilot", "opencode"} {
			if strings.Contains(strings.ToLower(string(data)), app) {
				t.Errorf("%s names an app (%s)", file, app)
			}
		}
	}
}
