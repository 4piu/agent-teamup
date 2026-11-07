//go:build acceptance && p62a

package followup

// CONTEXTUSE (AT-301, implementation/2026-11-06-contextuse-managed-workers-
// report-context-contract-claude.md §Acceptance A-3; A-1, A-2 and A-4 are the
// developer's units). The real core and session-manager host in a scratch room,
// one test per app on that app's model-free route where one exists:
//   - Claude Code: fake-claude, which answers a message carrying (CTXUSE) with
//     F-CONTEXT's usage shapes (a root assistant frame's usage, the result's
//     modelUsage contextWindow).
//   - Codex: the real app-server behind fake-codex-gate. The worker's onboarding
//     turn is its one real model call (owner standing permission, AGENTS 7); the
//     gate records the app's own thread/tokenUsage/updated frames, which are the
//     oracle.
//   - OpenCode: the real server behind fake-opencode-gate and the loopback
//     provider of HOSTFIX, reporting input_tokens 1234 and a 200000 window.
//   - Copilot: the owner's installed copilot behind the recording wrapper, on
//     F-LIMIT3's offline provider route; the wrapper's recorded usage_update
//     frames are the oracle.
// Oracle for each: GET /v1/members/{id} worker.context equals the app's numbers,
// `teamup members` shows the worker's model, "idle" and the same percentage, and
// after a host restart Codex and OpenCode show the value again before any turn
// while Claude and Copilot show none. The page card's Context fact (one
// screenshot per app) is taken when CTX_SHOTS names a folder, with CTX_PLAYWRIGHT
// naming @playwright/test/index.mjs.
//
// Run: go test -tags 'acceptance p62a' -count=1 -timeout 60m -run '^TestContextuse' -v ./acceptance/followup

import (
	"database/sql"
	"encoding/json"
	"fmt"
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

type ctxValue struct {
	Used   int64
	Window *int64
}

// contextOf is worker.context of the member's document; ok is false for null.
func (r *p62Room) contextOf(member string) (v ctxValue, ok bool) {
	r.f.t.Helper()
	_, _, w := r.worker(member)
	raw := strings.TrimSpace(string(w["context"]))
	if raw == "" || raw == "null" {
		return ctxValue{}, false
	}
	var c struct {
		Used   int64  `json:"used_tokens"`
		Window *int64 `json:"window_tokens"`
	}
	if err := json.Unmarshal(w["context"], &c); err != nil {
		r.f.t.Fatalf("worker.context is not {used_tokens, window_tokens}: %s", raw)
	}
	return ctxValue{Used: c.Used, Window: c.Window}, true
}

func (v ctxValue) String() string {
	if v.Window == nil {
		return fmt.Sprintf("used=%d window=null", v.Used)
	}
	return fmt.Sprintf("used=%d window=%d", v.Used, *v.Window)
}

// percent is how `teamup members` writes a value with a window.
func (v ctxValue) percent() string {
	return fmt.Sprintf("%.0f%%", float64(v.Used)/float64(*v.Window)*100)
}

// waitContext waits for the member's worker.context to equal want.
func (r *p62Room) waitContext(t *testing.T, member string, want ctxValue, within time.Duration, what string) {
	t.Helper()
	var got ctxValue
	var ok bool
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if got, ok = r.contextOf(member); ok && got.Used == want.Used && got.Window != nil && want.Window != nil && *got.Window == *want.Window {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	if !ok {
		t.Errorf("%s: worker.context is null after %s, want %s", what, within, want)
		return
	}
	t.Errorf("%s: worker.context is %s, want %s", what, got, want)
}

// membersRow is the `teamup members` row of name, split into its columns.
func (r *p62Room) membersRow(t *testing.T, name string) []string {
	t.Helper()
	out, errOut, code := r.f.run("chat", "members")
	if code != 0 {
		t.Fatalf("teamup chat members exited %d\n%s%s", code, out, errOut)
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, name+" ") {
			return regexp.MustCompile(`\s{2,}`).Split(strings.TrimSpace(line), -1)
		}
	}
	t.Fatalf("teamup chat members has no row for %s:\n%s", name, out)
	return nil
}

// checkRow: ACTIVITY idle, MODEL the worker's model (and /effort), CONTEXT the percentage.
func (r *p62Room) checkRow(t *testing.T, member, name string, want ctxValue, what string) {
	t.Helper()
	_, _, w := r.worker(member)
	var model, effort string
	_ = json.Unmarshal(w["model"], &model)
	_ = json.Unmarshal(w["effort"], &effort)
	wantModel := model
	if effort != "" {
		wantModel += "/" + effort
	}
	if model == "" {
		wantModel = "-"
	}
	// Columns: NAME KIND STATE PRESENCE ACTIVITY MODEL CONTEXT LIMITS BRANCH SUBAGENTS LAST ONLINE.
	row := r.membersRow(t, name)
	if len(row) < 7 {
		t.Errorf("%s: teamup members row has %d columns: %q", what, len(row), row)
		return
	}
	if row[4] != "idle" {
		t.Errorf("C-6 %s: ACTIVITY = %q, want %q", what, row[4], "idle")
	}
	if row[5] != wantModel {
		t.Errorf("C-6 %s: MODEL = %q, want %q", what, row[5], wantModel)
	}
	if row[6] != want.percent() {
		t.Errorf("C-6 %s: CONTEXT = %q, want %q", what, row[6], want.percent())
	}
}

// restartHost stops the host and starts it again, and waits for the worker idle.
func (r *p62Room) restartHost(t *testing.T, member string) {
	t.Helper()
	r.f.must("plugin", "disable", sessionManagerID, "--yes", "--json")
	r.f.must("plugin", "enable", sessionManagerID, "--json")
	r.waitIdle(member, 180*time.Second)
}

// createFake makes a worker of a template whose app is a fixture (Claude Code).
func (r *p62Room) createFake(name, template, model, effort string) string {
	r.f.t.Helper()
	res := r.f.do(http.MethodPost, "/v1/workers", r.owner, map[string]any{"kind": "create", "idempotency_key": "ctx-c-" + name, "args": map[string]any{
		"host": r.hostID, "template": template, "folder": r.work, "model": model, "effort": effort,
		"display_name": name, "description": "", "autocompact": "auto"}})
	if res.Status != http.StatusCreated {
		r.f.t.Fatalf("create %s = %d %s, want 201", name, res.Status, res.Body)
	}
	var c struct {
		MemberID string `json:"member_id"`
		Command  p62Cmd `json:"command"`
	}
	res.decode(r.f.t, &c)
	if cmd := r.waitCmd(c.MemberID, c.Command.CommandID, 120*time.Second); cmd.State != "done" {
		r.f.t.Fatalf("create %s ends done: %+v", name, cmd)
	}
	r.waitIdle(c.MemberID, 60*time.Second)
	return c.MemberID
}

func ptr(n int64) *int64 { return &n }

// ---- Claude Code ------------------------------------------------------------

// A-3, Claude Code (C-1, C-5, C-6): used 2 + 9034 + 10836 = 19872 of 1000000 after
// the turn; no value after a restart until the next turn.
func TestContextuseA3ClaudeCode(t *testing.T) {
	r := newP62Room(t)
	m := r.createFake("ctx-claude", "claude-worker", "sonnet", "medium")
	if v, ok := r.contextOf(m); ok {
		t.Fatalf("fixture precondition: no context before the first turn, got %s", v)
	}
	results := func() int {
		files, _ := filepath.Glob(filepath.Join(r.claudeDir, "records", "result-"+m+"-*.json"))
		return len(files)
	}
	before := results()
	r.say(m, "(CTXUSE) one turn with F-CONTEXT's usage shapes")
	r.f.waitFor(60*time.Second, func() bool { return results() > before }, "the fake app finishes the turn")
	want := ctxValue{Used: 2 + 9034 + 10836, Window: ptr(1000000)}
	r.waitContext(t, m, want, 15*time.Second, "C-1 after the turn")
	r.waitIdle(m, 30*time.Second)
	r.checkRow(t, m, "ctx-claude", want, "after the turn")
	ctxCard(t, r, "ctx-claude", want)

	r.restartHost(t, m)
	time.Sleep(5 * time.Second)
	if v, ok := r.contextOf(m); ok {
		t.Errorf("C-5 after a restart, before any turn: worker.context = %s, want null", v)
	}
}

// ---- Codex ------------------------------------------------------------------

// gateUsage is the newest thread/tokenUsage/updated frame the gate saw: used = last.totalTokens.
func gateUsage(dir string) (v ctxValue, ok bool) {
	for _, rec := range gateRecords(dir) {
		if rec.str("event") != "server_notification" || rec.str("method") != "thread/tokenUsage/updated" {
			continue
		}
		var f struct {
			Params struct {
				TokenUsage struct {
					Last struct {
						TotalTokens int64 `json:"totalTokens"`
					} `json:"last"`
					Window *int64 `json:"modelContextWindow"`
				} `json:"tokenUsage"`
			} `json:"params"`
		}
		if json.Unmarshal([]byte(rec.str("frame")), &f) == nil && f.Params.TokenUsage.Window != nil {
			v, ok = ctxValue{Used: f.Params.TokenUsage.Last.TotalTokens, Window: f.Params.TokenUsage.Window}, true
		}
	}
	return v, ok
}

// A-3, Codex (C-2, C-5, C-6): the value is the app's own last.totalTokens of
// modelContextWindow after the onboarding turn, and is there again after a restart
// before any turn (Codex re-sends the frame on thread/resume).
func TestContextuseA3Codex(t *testing.T) {
	p62RoomHook = func(f *fixture, room *p62Room, section, templates map[string]any) {
		for _, name := range []string{"gate-on", "no-withhold"} {
			touch(t, room.wrapper, name)
		}
	}
	defer func() { p62RoomHook = nil }()
	r := newP62Room(t)
	m := r.createCodex("ctx-codex", "auto")
	want, ok := gateUsage(r.wrapper)
	if !ok {
		t.Fatalf("CONTEXTUSE_SETUP_FAILURE: the gate recorded no thread/tokenUsage/updated frame for the onboarding turn")
	}
	t.Logf("the app's frame: %s", want)
	r.waitContext(t, m, want, 15*time.Second, "C-2 after the onboarding turn")
	r.checkRow(t, m, "ctx-codex", want, "after the turn")
	ctxCard(t, r, "ctx-codex", want)

	r.restartHost(t, m)
	r.waitContext(t, m, want, 30*time.Second, "C-2 after a restart, before any turn")
	r.checkRow(t, m, "ctx-codex", want, "after the restart")
}

// ---- OpenCode ---------------------------------------------------------------

// ocSessionTokens is the OpenCode app's own record of the worker's newest
// assistant message (one model call): its input tokens, read from the app's
// database in the fixture's data folder. The session's own tokens column is a
// cumulative figure and is not the call's.
func ocSessionTokens(t *testing.T, r *hostfixOC) int64 {
	t.Helper()
	data := ""
	for _, kv := range r.f.env {
		if v, ok := strings.CutPrefix(kv, "XDG_DATA_HOME="); ok {
			data = v
		}
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(data, "opencode", "opencode.db")+"?mode=ro&_pragma=busy_timeout(3000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var data0 string
	if err := db.QueryRow("SELECT data FROM session_message WHERE type = 'assistant' ORDER BY seq DESC LIMIT 1").Scan(&data0); err != nil {
		return 0
	}
	var message struct {
		Tokens struct {
			Input int64 `json:"input"`
		} `json:"tokens"`
	}
	_ = json.Unmarshal([]byte(data0), &message)
	return message.Tokens.Input
}

// A-3, OpenCode (C-3, C-5, C-6): the create makes no model call, so the worker
// takes one message. After that turn the value is the provider's 1234 input
// tokens (the app's own assistant message says the same) of the model's 200000
// limit.context, and it is there again after a restart, before any turn.
func TestContextuseA3OpenCode(t *testing.T) {
	hostfixOCInput = "1234"
	defer func() { hostfixOCInput = "1" }()
	r := hostfixOpenCodeRoom(t)
	m := r.create("ctx-opencode")
	if v, ok := r.contextOf(m); ok {
		t.Fatalf("fixture precondition: no context before the first turn, got %s", v)
	}
	r.say(m, "(CTXUSE-OC) one turn")
	r.f.waitFor(90*time.Second, func() bool { return ocSessionTokens(t, r) > 0 }, "the app records the turn's assistant message")
	if got := ocSessionTokens(t, r); got != 1234 {
		t.Fatalf("CONTEXTUSE_SETUP_FAILURE: the app's own assistant message says %d input tokens, the loopback provider reported 1234", got)
	}
	want := ctxValue{Used: 1234, Window: ptr(200000)}
	r.waitContext(t, m, want, 30*time.Second, "C-3 after the turn")
	r.waitIdle(m, 30*time.Second)
	r.checkRow(t, m, "ctx-opencode", want, "after the turn")
	ctxCard(t, r.p62Room, "ctx-opencode", want)

	r.restartHost(t, m)
	r.waitContext(t, m, want, 30*time.Second, "C-3 after a restart, before any turn")
}

// ---- Copilot ----------------------------------------------------------------

// teeUsage is the newest usage_update frame Copilot sent the host: used of size.
func (r *p62bRoom) teeUsage() (v ctxValue, ok bool) {
	for _, l := range r.records() {
		if l.Ev != "from" || !strings.Contains(l.Line, `"usage_update"`) {
			continue
		}
		var f struct {
			Params struct {
				Update struct {
					Kind string `json:"sessionUpdate"`
					Used int64  `json:"used"`
					Size int64  `json:"size"`
				} `json:"update"`
			} `json:"params"`
		}
		if json.Unmarshal([]byte(l.Line), &f) == nil && f.Params.Update.Kind == "usage_update" && f.Params.Update.Size > 0 {
			v, ok = ctxValue{Used: f.Params.Update.Used, Window: ptr(f.Params.Update.Size)}, true
		}
	}
	return v, ok
}

// A-3, Copilot (C-4, C-5, C-6): the worker's value is the newest usage_update
// {used, size} Copilot sent; after a restart none until the next turn.
func TestContextuseA3Copilot(t *testing.T) {
	r, _ := clRetryRoom(t)
	m, id := r.createCP("ctx-copilot")
	r.post(m, "(CTXUSE-CP) one turn")
	r.clEnded(id, "(CTXUSE-CP)")
	want, ok := r.teeUsage()
	if !ok {
		t.Fatalf("CONTEXTUSE_SETUP_FAILURE: Copilot sent no usage_update on the offline route; the wrapper recorded none")
	}
	t.Logf("the app's frame: %s", want)
	r.waitContext(t, m, want, 15*time.Second, "C-4 after the turn")
	r.waitIdle(m, 30*time.Second)
	r.checkRow(t, m, "ctx-copilot", want, "after the turn")
	ctxCard(t, r.p62Room, "ctx-copilot", want)

	r.restartHost(t, m)
	time.Sleep(5 * time.Second)
	if v, ok := r.contextOf(m); ok {
		t.Errorf("C-5 after a restart, before any turn: worker.context = %s, want null", v)
	}
}

// ---- The page's card -------------------------------------------------------

// ctxCard opens the worker's card in the scratch Web UI and records its Context
// fact and a screenshot, when CTX_SHOTS names a folder. The fact must read
// "<used> of <window> tokens (<percent>%)" with the same percentage as the row.
func ctxCard(t *testing.T, r *p62Room, name string, want ctxValue) {
	t.Helper()
	dir := os.Getenv("CTX_SHOTS")
	if dir == "" {
		return
	}
	f := r.f
	bundle := filepath.Join(f.root, "ctx-web-bundle")
	if err := os.MkdirAll(bundle, 0o700); err != nil {
		t.Fatal(err)
	}
	f.goBuild("plugins/webui", filepath.Join(bundle, "teamup-webui"), "./cmd/teamup-webui")
	for _, file := range []string{"manifest.json", "THIRD_PARTY_NOTICES.txt"} {
		raw, err := os.ReadFile(filepath.Join(f.repoRoot(), "plugins/webui", file))
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(bundle, file), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	entry := filepath.Join(f.root, "teamup-entry")
	if err := execIn(f, entry, "install", bundle); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(f.root, "ctx-browser-bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	urlFile := filepath.Join(f.root, "ctx-browser-url")
	if err := os.WriteFile(filepath.Join(bin, "xdg-open"), []byte("#!/bin/sh\nprintf '%s\\n' \"$1\" > '"+urlFile+"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	launcher := exec.Command(entry, "webui")
	launcher.Dir = f.project
	launcher.Env = append(append([]string{}, f.env...), "PATH="+bin+":"+os.Getenv("PATH"))
	launcher.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var terminal lockedLauncherLog
	launcher.Stdout, launcher.Stderr = &terminal, &terminal
	if err := launcher.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-launcher.Process.Pid, syscall.SIGTERM); _ = launcher.Wait() })
	f.waitFor(20*time.Second, func() bool {
		raw, e := os.ReadFile(urlFile)
		return e == nil && len(raw) > 0 && pairingPattern.MatchString(terminal.String())
	}, "scratch Web UI launch")
	rawURL, _ := os.ReadFile(urlFile)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	shot := filepath.Join(dir, name+"-card.png")
	out := filepath.Join(f.root, name+"-card.json")
	request, _ := json.Marshal(map[string]any{"url": strings.TrimSpace(string(rawURL)), "name": name, "shot": shot, "out": out})
	requestPath := filepath.Join(f.root, name+"-card-request.json")
	if err := os.WriteFile(requestPath, request, 0o600); err != nil {
		t.Fatal(err)
	}
	playwright := os.Getenv("CTX_PLAYWRIGHT")
	if playwright == "" {
		t.Fatalf("CONTEXTUSE_SETUP_FAILURE: CTX_PLAYWRIGHT names @playwright/test/index.mjs")
	}
	node := exec.Command("node", filepath.Join(f.repoRoot(), "acceptance/followup/contextuse-card.mjs"), requestPath)
	node.Dir = f.project
	cache := os.Getenv("PLAYWRIGHT_BROWSERS_PATH")
	if cache == "" {
		home, _ := os.UserHomeDir()
		cache = filepath.Join(home, ".cache/ms-playwright")
	}
	node.Env = append(append([]string{}, f.env...), "CTX_CODE="+pairingPattern.FindString(terminal.String()), "CTX_PLAYWRIGHT="+playwright, "PLAYWRIGHT_BROWSERS_PATH="+cache)
	if combined, err := node.CombinedOutput(); err != nil {
		t.Errorf("the card script failed: %v\n%s", err, combined)
	}
	raw, _ := os.ReadFile(out)
	var got struct {
		Context string `json:"context"`
		Error   string `json:"error"`
	}
	_ = json.Unmarshal(raw, &got)
	t.Logf("the %s card: Context = %q (screenshot %s)", name, got.Context, shot)
	if got.Error != "" {
		t.Errorf("the card of %s: %s", name, got.Error)
		return
	}
	pct := strings.TrimSuffix(want.percent(), "%")
	if !regexp.MustCompile(`^.+ of .+ tokens \(` + pct + `%\)$`).MatchString(got.Context) {
		t.Errorf("the card of %s shows Context %q, want \"<used> of <window> tokens (%s%%)\"", name, got.Context, pct)
	}
}
