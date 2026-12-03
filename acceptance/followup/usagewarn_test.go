//go:build acceptance && p62a

package followup

// USAGEWARN (AT-170, implementation/2026-11-10-usagewarn-fresh-limits-and-
// warning-contract-claude.md §Acceptance A-1, A-2, A-3; T-1 to T-5 are the
// developers' units). The real core, session-manager host and Web UI in a scratch
// room:
//   - A-1: fake-claude answers get_usage from records/get-usage.json (never a
//     model); two managed Claude agents; a headless browser (usagewarn-page.mjs)
//     with a fake page clock, on desktop and phone.
//   - A-2: the owner's path: managed Claude (fake-claude) and Codex (fake-codex-gate
//     answering account/rateLimits/read) agents, a room restart, and an owner-run
//     Claude member whose test connector reports a claude limit through
//     PUT /v1/session/agent-status. Shape of the owner's room: see the note on
//     TestUsagewarnA2.
//   - A-3: the owner's signed-in Claude Code and Codex, no model turn, idle 6 min.
//
// Run: UW_PLAYWRIGHT=<.../@playwright/test/index.mjs> FU_BINARY=<core> FU_EXPECTED_SHA256=<sha> FU_SCRATCH=<scratch> \
//        go test -tags 'acceptance p62a' -count=1 -timeout 40m -run '^TestUsagewarn' -v ./acceptance/followup

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// ---- the fake apps' answers --------------------------------------------------

func (r *p62Room) uwRecords() string { return filepath.Join(r.claudeDir, "records") }

// uwAnswer sets what the fake Claude answers to get_usage: the 5-hour and weekly
// utilization (percent) and their resets.
func (r *p62Room) uwAnswer(five, seven float64, reset5, reset7 time.Time) {
	r.f.t.Helper()
	body := map[string]any{"rate_limits": map[string]any{
		"five_hour": map[string]any{"utilization": five, "resets_at": reset5.UTC().Format("2006-01-02T15:04:05.000000+00:00")},
		"seven_day": map[string]any{"utilization": seven, "resets_at": reset7.UTC().Format("2006-01-02T15:04:05.000000+00:00")},
	}}
	raw, _ := json.Marshal(body)
	if err := os.MkdirAll(r.uwRecords(), 0o700); err != nil {
		r.f.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.uwRecords(), "get-usage.json"), raw, 0o600); err != nil {
		r.f.t.Fatal(err)
	}
}

// uwRequests counts the get_usage requests the fake Claude has received.
func (r *p62Room) uwRequests() int {
	files, _ := filepath.Glob(filepath.Join(r.uwRecords(), "get-usage-req-*.json"))
	return len(files)
}

// uwUserFrames counts the user frames (turns) any fake Claude took.
func (r *p62Room) uwUserFrames() int {
	files, _ := filepath.Glob(filepath.Join(r.uwRecords(), "user-*.json"))
	return len(files)
}

func (r *p62Room) uwCreateClaude(name string) string {
	r.f.t.Helper()
	out, errOut, code := r.f.run("agent", "create", "--template", "claude-worker", "--folder", r.f.project,
		"--model", "sonnet", "--effort", "medium", "--name", name, "--json")
	if code != 0 {
		r.f.t.Fatalf("fixture precondition: create %s exited %d\n%s%s", name, code, out, errOut)
	}
	var created struct {
		MemberID string `json:"member_id"`
	}
	if err := json.Unmarshal([]byte(out), &created); err != nil || created.MemberID == "" {
		r.f.t.Fatalf("agent create --json answer: %v\n%s", err, out)
	}
	member := created.MemberID
	r.waitIdle(member, 90*time.Second)
	return member
}

// uwTurn makes a managed Claude take one (fake) turn, which is a point where a reading is due.
func (r *p62Room) uwTurn(member, marker string) {
	r.f.t.Helper()
	r.a2Mail(member, marker)
	r.f.waitFor(60*time.Second, func() bool {
		return userLinesWithRecords(r.uwRecords(), marker) > 0
	}, "the fake Claude took the "+marker+" frame")
	r.waitIdle(member, 60*time.Second)
}

func userLinesWithRecords(dir, marker string) int {
	files, _ := filepath.Glob(filepath.Join(dir, "user-*.json"))
	n := 0
	for _, p := range files {
		if raw, err := os.ReadFile(p); err == nil && strings.Contains(string(raw), marker) {
			n++
		}
	}
	return n
}

// ---- the readings on the card (worker.limits) ----------------------------------

type uwWindow struct {
	a2Window
	ObservedAt string `json:"observed_at"`
	Historical bool   `json:"historical"`
}

func (r *p62Room) uwLimits(member string) []uwWindow {
	r.f.t.Helper()
	var doc struct {
		Worker *struct {
			Limits []uwWindow `json:"limits"`
		} `json:"worker"`
	}
	r.f.do(http.MethodGet, "/v1/members/"+member, r.owner, nil).decode(r.f.t, &doc)
	if doc.Worker == nil {
		return nil
	}
	return doc.Worker.Limits
}

// ---- the page ------------------------------------------------------------------

type uwLine struct {
	Text       string `json:"text"`
	Warn       bool   `json:"warn"`
	Historical bool   `json:"historical"`
}

type uwNotice struct {
	Text    string `json:"text"`
	Dismiss bool   `json:"dismiss"`
}

type uwSnap struct {
	Block   bool       `json:"block"`
	Visible bool       `json:"visible"`
	Lines   []uwLine   `json:"lines"`
	Notices []uwNotice `json:"notices"`
	Parent  string     `json:"parent"`
	Error   string     `json:"error"`
}

func (s uwSnap) line(prefix string) (uwLine, int) {
	var found uwLine
	n := 0
	for _, l := range s.Lines {
		if strings.HasPrefix(l.Text, prefix) {
			found = l
			n++
		}
	}
	return found, n
}

func (s uwSnap) String() string {
	raw, _ := json.Marshal(s)
	return string(raw)
}

type uwPage struct {
	t     *testing.T
	stdin io.WriteCloser
	out   *bufio.Reader
	shots string
}

// uwOpenPage starts the scratch Web UI and a paired headless browser on it.
func uwOpenPage(t *testing.T, r *p62Room) *uwPage {
	t.Helper()
	playwright := os.Getenv("UW_PLAYWRIGHT")
	if playwright == "" {
		t.Fatalf("USAGEWARN_SETUP_FAILURE: UW_PLAYWRIGHT names @playwright/test/index.mjs")
	}
	f := r.f
	bundle := filepath.Join(f.root, "uw-web-bundle")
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
	bin := filepath.Join(f.root, "uw-browser-bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	urlFile := filepath.Join(f.root, "uw-browser-url")
	if err := os.WriteFile(filepath.Join(bin, "xdg-open"), []byte("#!/bin/sh\nprintf '%s\\n' \"$1\" > '"+urlFile+"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	launcher := exec.Command(entry, "open")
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
	cache := os.Getenv("PLAYWRIGHT_BROWSERS_PATH")
	if cache == "" {
		home, _ := os.UserHomeDir()
		cache = filepath.Join(home, ".cache/ms-playwright")
	}
	shots := os.Getenv("UW_SHOTS")
	if shots == "" {
		shots = filepath.Join(f.root, "uw-shots")
	}
	if err := os.MkdirAll(shots, 0o700); err != nil {
		t.Fatal(err)
	}
	node := exec.Command("node", filepath.Join(f.repoRoot(), "acceptance/followup/usagewarn-page.mjs"))
	node.Dir = f.project
	node.Env = append(append([]string{}, f.env...), "UW_CODE="+pairingPattern.FindString(terminal.String()), "UW_PLAYWRIGHT="+playwright,
		"PLAYWRIGHT_BROWSERS_PATH="+cache, "UW_FAIL_SHOT="+filepath.Join(shots, "failed"))
	in, err := node.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := node.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	node.Stderr = os.Stderr
	if err = node.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.Close(); _ = node.Process.Kill(); _ = node.Wait() })
	p := &uwPage{t: t, stdin: in, out: bufio.NewReader(stdout), shots: shots}
	if res := p.do(map[string]any{"op": "open", "url": strings.TrimSpace(string(rawURL))}); res.Error != "" {
		t.Fatalf("USAGEWARN_SETUP_FAILURE: the page did not connect: %s", res.Error)
	}
	return p
}

func (p *uwPage) do(req map[string]any) uwSnap {
	p.t.Helper()
	raw, _ := json.Marshal(req)
	if _, err := p.stdin.Write(append(raw, '\n')); err != nil {
		p.t.Fatalf("the page script is gone: %v", err)
	}
	line, err := p.out.ReadString('\n')
	if err != nil {
		p.t.Fatalf("the page script is gone: %v", err)
	}
	var s uwSnap
	_ = json.Unmarshal([]byte(line), &s)
	if s.Error == "" && strings.Contains(line, `"error"`) {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal([]byte(line), &e)
		s.Error = e.Error
	}
	return s
}

func (p *uwPage) snap(shot string) uwSnap {
	req := map[string]any{"op": "snapshot"}
	if shot != "" {
		req["shot"] = filepath.Join(p.shots, shot+".png")
	}
	return p.do(req)
}

// waitLine polls the page until a line starting with prefix satisfies ok, or fails with the last snapshot.
func (p *uwPage) waitLine(within time.Duration, prefix string, ok func(uwLine, uwSnap) bool, what string) uwSnap {
	p.t.Helper()
	var s uwSnap
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		s = p.snap("")
		if l, n := s.line(prefix); n == 1 && ok(l, s) {
			return s
		}
		time.Sleep(2 * time.Second)
	}
	p.snap("failed-" + strings.ReplaceAll(what, " ", "-"))
	p.t.Fatalf("USAGEWARN_PRODUCT_FAILURE: %s: after %s the page shows %s", what, within, s)
	return s
}

func (r *p62Room) uwSetWarn(t *testing.T, percent int) {
	t.Helper()
	var doc struct {
		Revision string `json:"revision"`
	}
	r.f.do(http.MethodGet, "/v1/config", r.owner, nil).decode(t, &doc)
	if put := r.f.do(http.MethodPut, "/v1/config/settings", r.owner, map[string]any{"expected_revision": doc.Revision, "values": map[string]any{"usage_warn_percent": percent}}); put.Status != http.StatusOK {
		t.Fatalf("USAGEWARN_PRODUCT_FAILURE: usage_warn_percent %d is not accepted as a Room setting: %d %s", percent, put.Status, put.Body)
	}
}

// ---- A-1 -----------------------------------------------------------------------

// A-1 (U-1, U-6 to U-11): the journey on desktop and phone. Fails on main: nothing
// asks Claude for its usage, so the page has no Usage block.
func TestUsagewarnA1Journey(t *testing.T) {
	r := newP62Room(t)
	now := time.Now().UTC()
	reset5, reset7 := now.Add(3*time.Hour), now.Add(5*24*time.Hour)
	r.uwAnswer(42, 18, reset5, reset7)
	t.Cleanup(func() { t.Logf("A-1: the fake Claude received %d get_usage requests", r.uwRequests()) })
	a := r.uwCreateClaude("uw-one")
	b := r.uwCreateClaude("uw-two")
	page := uwOpenPage(t, r)

	// 42 %: one line, not two, from two members.
	s := page.waitLine(90*time.Second, "Claude · 5-hour", func(l uwLine, _ uwSnap) bool { return strings.HasPrefix(l.Text, "Claude · 5-hour 42%, resets ") }, "A-1 the first reading")
	if l, n := s.line("Claude · 5-hour"); n != 1 || l.Warn || len(s.Notices) != 0 {
		t.Errorf("A-1: at 42%% want one unwarned line and no notice, got %s", s)
	}
	if _, n := s.line("Claude · weekly"); n != 1 {
		t.Errorf("A-1: want one Claude weekly line, got %s", s)
	}
	page.snap("a1-desktop-42")

	// 85 %: an agent's next turn takes the reading.
	r.uwAnswer(85, 18, reset5, reset7)
	r.uwTurn(a, "(UW85)")
	s = page.waitLine(60*time.Second, "Claude · 5-hour", func(l uwLine, s uwSnap) bool { return l.Warn && len(s.Notices) == 1 }, "A-1 the warning at 85 percent")
	if want := "Claude's 5-hour limit is 85% used."; !strings.Contains(s.Notices[0].Text, want) || !strings.Contains(s.Notices[0].Text, "It resets at") {
		t.Errorf("A-1: the notice reads %q, want %q and \"It resets at <time>\"", s.Notices[0].Text, want)
	}
	page.snap("a1-desktop-85")

	// Dismiss: it stays away while the reading holds.
	if after := page.do(map[string]any{"op": "dismiss"}); after.Error != "" {
		t.Fatalf("A-1: Dismiss usage warning: %s", after.Error)
	}
	r.uwTurn(b, "(UW85B)")
	time.Sleep(3 * time.Second)
	if s = page.snap(""); len(s.Notices) != 0 {
		t.Errorf("A-1: the dismissed notice came back with an unchanged reset: %s", s)
	}
	if l, _ := s.line("Claude · 5-hour"); !l.Warn {
		t.Errorf("A-1: dismissing the notice must keep the warning line: %s", s)
	}

	// Setting 90: the warning goes.
	r.uwSetWarn(t, 90)
	page.waitLine(30*time.Second, "Claude · 5-hour", func(l uwLine, s uwSnap) bool { return !l.Warn && len(s.Notices) == 0 }, "A-1 no warning at 85 percent with the setting at 90")

	// 60 %.
	r.uwAnswer(60, 18, reset5, reset7)
	r.uwTurn(a, "(UW60)")
	page.waitLine(60*time.Second, "Claude · 5-hour", func(l uwLine, _ uwSnap) bool {
		return strings.HasPrefix(l.Text, "Claude · 5-hour 60%, resets ") && !l.Warn
	}, "A-1 60 percent shown")

	// The member cards keep their bars (U-11): the roster rows still exist for both agents.
	// Phone: the block is in the Members drawer, the notice in the main notice stack.
	// A new 5-hour window (U-9: the 85% dismissal holds for the rest of the old one), so the phone shows a fresh notice.
	r.uwAnswer(95, 18, reset5.Add(time.Hour), reset7)
	r.uwTurn(b, "(UW95)")
	page.do(map[string]any{"op": "phone"})
	d := page.do(map[string]any{"op": "drawer"})
	_ = d
	phone := page.snap("a1-phone-95")
	if !phone.Block {
		t.Errorf("A-1: on a phone the Usage block is not in the page (the Members drawer): %s", phone)
	}
	if len(phone.Notices) != 1 {
		t.Errorf("A-1: on a phone want one usage notice in the main notice stack at 95%%, got %s", phone)
	}
	page.do(map[string]any{"op": "desktop"})

	// Stop both agents; 16 minutes on the page clock: the line is history.
	for _, m := range []string{a, b} {
		cmd := r.run(m, "stop", map[string]any{}, 60*time.Second)
		if cmd.State != "done" {
			t.Fatalf("fixture precondition: stop %s: %+v", m, cmd)
		}
	}
	page.do(map[string]any{"op": "clock", "minutes": 16})
	s = page.waitLine(30*time.Second, "Claude · 5-hour", func(l uwLine, _ uwSnap) bool { return l.Historical && strings.Contains(l.Text, " as of ") && !l.Warn }, "A-1 the stale line after 16 minutes")
	if len(s.Notices) != 0 {
		t.Errorf("A-1: a stale reading must not warn: %s", s)
	}
}

// ---- A-2 -----------------------------------------------------------------------

// A-2 (U-1, U-3, U-7): the owner's path (Alice's ruling on the copy-shaped room: the
// scratch room is built and its members created at the BASE build, the candidate is then
// installed over it, and only then the room restarts; the owner-shaped data is the
// install rehearsal's). UW_BASE_REPO is a checkout of the base commit, UW_BASE_BINARY its
// teamup-core and UW_BASE_SHA256 that file's SHA-256; FU_BINARY is the candidate.
func TestUsagewarnA2OwnersPath(t *testing.T) {
	baseRepo, baseBinary, baseSHA := os.Getenv("UW_BASE_REPO"), os.Getenv("UW_BASE_BINARY"), os.Getenv("UW_BASE_SHA256")
	if baseRepo == "" || baseBinary == "" || baseSHA == "" {
		t.Fatalf("USAGEWARN_SETUP_FAILURE: UW_BASE_REPO, UW_BASE_BINARY and UW_BASE_SHA256 name the base build the room is created on")
	}
	candBinary, candSHA := binary, os.Getenv("FU_EXPECTED_SHA256")
	// The room, its members and the host come from the base build.
	binary, smSourceRepo = baseBinary, baseRepo
	t.Setenv("FU_EXPECTED_SHA256", baseSHA)
	r := newP62Room(t)
	binary, smSourceRepo = candBinary, ""
	t.Setenv("FU_EXPECTED_SHA256", candSHA)

	now := time.Now().UTC()
	reset5, reset7 := now.Add(3*time.Hour), now.Add(5*24*time.Hour)
	// The gate answers account/rateLimits/read from rate-limits-read.json only while gate-on exists;
	// no-withhold lets the Codex onboarding turn complete.
	touch(t, r.wrapper, "gate-on")
	touch(t, r.wrapper, "no-withhold")
	r.uwAnswer(42, 18, reset5, reset7)
	r.a2Write(r.wrapper, "rate-limits-read.json", a2CodexRead(55, reset5.Unix()))
	t.Cleanup(func() { t.Logf("A-2: the fake Claude received %d get_usage requests", r.uwRequests()) })
	claude := r.uwCreateClaude("uw-claude")
	codex := r.createCodex("uw-codex", "auto")
	turnsBefore := userTurns(r.rollout(r.thread(codex)))
	framesBefore := r.uwUserFrames()

	// Install the candidate over the base room: core, then the session manager, then restart.
	r.f.down()
	r.f.installSelectedCore()
	r.f.installSessionManager()
	r.f.sockOnce = sync.Once{}
	r.f.up()
	r.owner = r.f.operator()
	r.person = r.f.sender()
	r.waitIdle(claude, 120*time.Second)
	r.waitIdle(codex, 120*time.Second)
	back := time.Now()
	page := uwOpenPage(t, r)

	within := 6 * time.Minute
	page.waitLine(within, "Claude · 5-hour", func(l uwLine, _ uwSnap) bool { return strings.HasPrefix(l.Text, "Claude · 5-hour 42%") }, "A-2 Claude 5-hour line from the managed agent")
	page.waitLine(within, "Codex · 5-hour", func(l uwLine, _ uwSnap) bool { return strings.HasPrefix(l.Text, "Codex · 5-hour 55%") }, "A-2 Codex line from the managed agent")
	t.Logf("A-2: both lines showed %s after the agents were running", time.Since(back).Round(time.Second))

	// The owner-run member's claude reading joins the same line.
	f := r.f
	ownerRun := f.enroll("uw-own", "UW Owner Run")
	conn := f.connect("uw-own", "UW Owner Run", nil)
	if conn.Handle == "" {
		t.Fatalf("fixture precondition: owner-run connection refused: %d %s", conn.Result.Status, conn.Result.Body)
	}
	_ = ownerRun
	observed := time.Now().UTC()
	runtime := map[string]any{"limits": []map[string]any{{
		"bucket_id": "claude", "bucket_label": nil, "slot": "five_hour", "kind": "five_hour", "window_minutes": 300,
		"used_percent": 77, "resets_at": reset5.Format(time.RFC3339Nano), "observed_at": observed.Format(time.RFC3339Nano), "source": "claude.status_line"}}}
	code, raw, err := f.rawCall(f.socket(), conn.Handle, http.MethodPut, "/v1/session/agent-status", map[string]any{
		"status": "idle", "reason": nil, "observed_at": observed.Format(time.RFC3339Nano), "limit_hold": nil,
		"native_support": map[string]any{"start": false, "queue": false, "steer": false, "interrupt": false}, "runtime": runtime})
	if err != nil || code != http.StatusOK {
		t.Fatalf("fixture precondition: owner-run runtime report = %d %s %v", code, raw, err)
	}
	s := page.waitLine(90*time.Second, "Claude · 5-hour", func(l uwLine, _ uwSnap) bool { return strings.HasPrefix(l.Text, "Claude · 5-hour 77%") }, "A-2 the owner-run reading in the same Claude line")
	if _, n := s.line("Claude · 5-hour"); n != 1 {
		t.Errorf("A-2: one line per slot, got %d: %s", n, s)
	}
	if got := userTurns(r.rollout(r.thread(codex))); got != turnsBefore {
		t.Errorf("A-2: the Codex agent took a turn (%d, was %d); readings must not", got, turnsBefore)
	}
	if got := r.uwUserFrames(); got != framesBefore {
		t.Errorf("A-2: a Claude agent took a turn (%d frames, was %d); readings must not", got, framesBefore)
	}
}

// ---- A-3 -----------------------------------------------------------------------

// A-3 (U-1, U-3, U-5): the owner's signed-in Claude Code and Codex, no model turn,
// idle 6 minutes. A reading is one distinct observed_at of a source. Creating the Codex
// agent is the harness's one onboarding turn (p62a, standing permission); the idle
// window itself takes none.
func TestUsagewarnA3RealApps(t *testing.T) {
	realClaude, err := exec.LookPath("claude")
	if err != nil {
		t.Fatalf("fixture precondition: the owner's installed claude: %v", err)
	}
	old := p62RoomHook
	p62RoomHook = func(f *fixture, r *p62Room, section, templates map[string]any) {
		section["claude_binary"] = realClaude
		// The room runs with a disposable HOME, so the owner's Claude sign-in is copied into it
		// (standing permission, AGENTS §7); the scratch root, and the copy, is removed with the case.
		userHome, herr := os.UserHomeDir()
		if herr != nil {
			t.Fatalf("USAGEWARN_SETUP_FAILURE: %v", herr)
		}
		claudeHome := filepath.Join(f.root, "home", ".claude")
		if err := os.MkdirAll(claudeHome, 0o700); err != nil {
			t.Fatalf("USAGEWARN_SETUP_FAILURE: %v", err)
		}
		cred, cerr := os.ReadFile(filepath.Join(userHome, ".claude", ".credentials.json"))
		if cerr != nil {
			t.Fatalf("USAGEWARN_SETUP_FAILURE: the owner's Claude credential: %v", cerr)
		}
		if err := os.WriteFile(filepath.Join(claudeHome, ".credentials.json"), cred, 0o600); err != nil {
			t.Fatalf("USAGEWARN_SETUP_FAILURE: %v", err)
		}
	}
	t.Cleanup(func() { p62RoomHook = old })
	r := newP62Room(t)
	claude := r.uwCreateClaude("uw-real-claude")
	codex := r.createCodex("uw-real-codex", "auto")
	turnsBefore := userTurns(r.rollout(r.thread(codex)))

	type key struct{ member, source, observed string }
	seen := map[key]bool{}
	deadline := time.Now().Add(6 * time.Minute)
	for time.Now().Before(deadline) {
		for _, m := range []string{claude, codex} {
			for _, w := range r.uwLimits(m) {
				seen[key{m, w.Source, w.ObservedAt}] = true
			}
			if s, sub, _ := r.worker(m); s == "running" && sub == "working" {
				t.Errorf("A-3: %s is working while idle", m)
			}
		}
		time.Sleep(10 * time.Second)
	}
	for k := range seen {
		t.Logf("A-3: saw member=%s source=%s observed_at=%s", k.member, k.source, k.observed)
	}
	count := func(member, source string) int {
		observed := map[string]bool{}
		for k := range seen {
			if k.member == member && k.source == source {
				observed[k.observed] = true
			}
		}
		return len(observed)
	}
	if n := count(claude, "claude.get_usage"); n < 2 {
		t.Errorf("USAGEWARN_PRODUCT_FAILURE A-3: %d claude.get_usage readings in 6 idle minutes, want at least 2", n)
	}
	if n := count(codex, "codex.app_server"); n < 2 {
		t.Errorf("USAGEWARN_PRODUCT_FAILURE A-3: %d codex.app_server readings in 6 idle minutes, want at least 2", n)
	}
	if got := userTurns(r.rollout(r.thread(codex))); got != turnsBefore {
		t.Errorf("A-3: the Codex agent took a turn while idle (%d, was %d)", got, turnsBefore)
	}
	if n := claudeAssistantLines(t, r.f.project); n != 0 {
		t.Errorf("A-3: the Claude agent's transcript has %d assistant frames; no model may be called", n)
	}
}

// claudeAssistantLines counts assistant records in the transcripts Claude Code kept for folder.
func claudeAssistantLines(t *testing.T, folder string) int {
	t.Helper()
	home, _ := os.UserHomeDir()
	mangled := regexp.MustCompile(`[^A-Za-z0-9]`).ReplaceAllString(folder, "-")
	files, _ := filepath.Glob(filepath.Join(home, ".claude", "projects", mangled, "*.jsonl"))
	n := 0
	for _, p := range files {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		n += strings.Count(string(raw), `"type":"assistant"`)
	}
	return n
}
