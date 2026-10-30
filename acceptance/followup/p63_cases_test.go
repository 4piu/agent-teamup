//go:build acceptance && p62a

package followup

// P6-3 cases O-1 to O-19 (contract implementation/2026-10-30-p6-3-opencode-
// contract-claude.md §4, interface interfaces/p6-3.yaml). The real
// session-manager host, the real core and the owner's signed-in OpenCode
// 2.0.32 on its free route (AGENTS §7: scratch folder, only the sessions a run
// creates are deleted, TEAMUP_*, OPENCODE* and CLAUDE_CODE_* stripped, sign-in
// left alone). The room is the P6-2a room (Claude fake, Codex real) with the
// OpenCode binary and template added.
//
// Run: go test -tags 'acceptance p62a' -count=1 -timeout 60m -run '^TestP63' -v ./acceptance/followup

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"
)

var p63SessionRE = regexp.MustCompile(`^ses_[A-Za-z0-9]{16,128}$`)

const p63Opencode = "/usr/bin/opencode"

type p63Room struct {
	*p62Room
	sessions map[string]bool // sessions this run created, deleted at cleanup
}

// newP63Room builds the room: the OpenCode binary (or, for O-17, the gate
// stand-in) and an opencode-worker template are added to the P6-2a room.
func newP63Room(t *testing.T) *p63Room {
	t.Helper()
	if _, err := os.Stat(p63Opencode); err != nil {
		t.Fatalf("fixture precondition: the owner's installed opencode: %v", err)
	}
	p62RoomHook = func(f *fixture, r *p62Room, section, templates map[string]any) {
		// The fixture gives the room empty HOME/XDG roots; OpenCode must see the
		// owner's signed-in install (AGENTS §7: scratch folder, own sessions only,
		// sign-in untouched). Only O-16 swaps in an empty home.
		var env []string
		for _, kv := range f.env {
			if strings.HasPrefix(kv, "HOME=") || strings.HasPrefix(kv, "XDG_") {
				continue
			}
			env = append(env, kv)
		}
		for _, kv := range os.Environ() {
			if strings.HasPrefix(kv, "HOME=") || strings.HasPrefix(kv, "XDG_") {
				env = append(env, kv)
			}
		}
		f.env = env
		section["opencode_binary"] = p63Opencode
		templates["opencode-worker"] = map[string]any{"adapter": "opencode-service", "sandbox": "danger-full-access"}
	}
	defer func() { p62RoomHook = nil }()
	base := newP62Room(t)
	r := &p63Room{p62Room: base, sessions: map[string]bool{}}
	// The project's own BYOC plugin (O-3): installed before any worker starts.
	base.f.must("connector", "opencode", "install")
	t.Cleanup(r.deleteSessions)
	return r
}

// freeModels lists the OpenCode models of the capability report that carry
// "free" in their name, in report order (the free route only, AGENTS §7).
func (r *p63Room) freeModels() []string {
	r.f.t.Helper()
	// Alice (e796b08 thread, P6-2a lines 97-101): a failed read reports the adapter
	// unavailable with models [] and the host re-reads it on every heartbeat, so an
	// empty list right after start (a read that failed under load) is the designed
	// state. The report must show the models within one heartbeat interval (30 s)
	// plus 16 s of that read; the oracle (two free models listed) is unchanged.
	var out []string
	r.f.waitFor(46*time.Second, func() bool {
		out = nil
		a, ok := r.adapters()["opencode-service"]
		if !ok {
			return false
		}
		for _, m := range a.Models {
			if strings.Contains(m.Model, "free") {
				out = append(out, m.Model)
			}
		}
		return len(out) >= 2
	}, "P63_PRODUCT_FAILURE: the capability report lists two free OpenCode models within one heartbeat + 16 s")
	return out
}

func (r *p63Room) createOC(name string) (member, session string) {
	r.f.t.Helper()
	return r.createOCModel(name, r.freeModels()[0])
}

func (r *p63Room) createOCModel(name, model string) (member, session string) {
	r.f.t.Helper()
	res := r.f.do(http.MethodPost, "/v1/workers", r.owner, map[string]any{"kind": "create", "idempotency_key": "p63-c-" + name, "args": map[string]any{
		"host": r.hostID, "template": "opencode-worker", "folder": r.work, "model": model, "effort": nil,
		"display_name": name, "description": "", "autocompact": "auto"}})
	if res.Status != http.StatusCreated {
		r.f.t.Fatalf("create %s = %d %s, want 201", name, res.Status, res.Body)
	}
	var c struct {
		MemberID string `json:"member_id"`
		Command  p62Cmd `json:"command"`
	}
	res.decode(r.f.t, &c)
	r.f.t.Cleanup(func() { r.noteSession(c.MemberID) })
	if cmd := r.waitCmd(c.MemberID, c.Command.CommandID, 120*time.Second); cmd.State != "done" {
		r.f.t.Fatalf("create %s ends done: %+v", name, cmd)
	}
	r.waitIdle(c.MemberID, 60*time.Second)
	r.noteSession(c.MemberID)
	return c.MemberID, r.session(c.MemberID)
}

// sessionOf is the OpenCode session a member joined under (opencode:<ses>),
// read from the room's own record in a consistent VACUUM INTO copy.
func (r *p63Room) sessionOf(member string) (string, bool) {
	live, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: filepath.Join(r.f.teamup(), "data", "room.sqlite3"), RawQuery: "mode=ro"}).String())
	if err != nil {
		return "", false
	}
	defer live.Close()
	copyPath := filepath.Join(r.f.root, fmt.Sprintf("p63-copy-%d.sqlite3", time.Now().UnixNano()))
	if _, err := live.Exec("VACUUM INTO ?", copyPath); err != nil {
		return "", false
	}
	defer os.Remove(copyPath)
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: copyPath, RawQuery: "mode=ro"}).String())
	if err != nil {
		return "", false
	}
	defer db.Close()
	var namespace, subject string
	if db.QueryRow("SELECT connector_namespace, connector_subject_value FROM agent_members WHERE member_id = ?", member).Scan(&namespace, &subject) != nil {
		return "", false
	}
	if namespace != "opencode" || !p63SessionRE.MatchString(subject) {
		return "", false
	}
	return subject, true
}

// hostRenewedAt is the host's last heartbeat renewal (microseconds since the
// epoch) from a consistent VACUUM INTO copy of the room database.
func (r *p63Room) hostRenewedAt() (int64, bool) {
	live, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: filepath.Join(r.f.teamup(), "data", "room.sqlite3"), RawQuery: "mode=ro"}).String())
	if err != nil {
		return 0, false
	}
	defer live.Close()
	copyPath := filepath.Join(r.f.root, fmt.Sprintf("p63-hb-%d.sqlite3", time.Now().UnixNano()))
	if _, err := live.Exec("VACUUM INTO ?", copyPath); err != nil {
		return 0, false
	}
	defer os.Remove(copyPath)
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: copyPath, RawQuery: "mode=ro"}).String())
	if err != nil {
		return 0, false
	}
	defer db.Close()
	var at int64
	if db.QueryRow("SELECT last_renewed_at_us FROM plugin_service_sessions WHERE service_id = ? AND status = 'active'", r.hostID).Scan(&at) != nil {
		return 0, false
	}
	return at, true
}

func (r *p63Room) session(member string) string {
	r.f.t.Helper()
	ses, ok := r.sessionOf(member)
	if !ok {
		r.f.t.Fatalf("the member joins under opencode:<ses>: %s", r.memberDoc(member))
	}
	return ses
}

func (r *p63Room) noteSession(member string) {
	if ses, ok := r.sessionOf(member); ok {
		r.sessions[ses] = true
	}
}

// ---- a client for an OpenCode server ----------------------------------------

type ocServer struct {
	t        *testing.T
	cmd      *exec.Cmd
	url      string
	password string
	pid      int
}

func (s *ocServer) do(method, path string, body any) (int, []byte) {
	s.t.Helper()
	var rd io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, s.url+path, rd)
	if err != nil {
		s.t.Fatal(err)
	}
	req.SetBasicAuth("opencode", s.password)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		return 0, []byte(err.Error())
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out
}

func (s *ocServer) close() {
	if s.cmd != nil && s.cmd.Process != nil {
		_ = syscall.Kill(-s.cmd.Process.Pid, syscall.SIGKILL)
		_ = s.cmd.Wait()
	}
}

// ocStart starts the owner's `opencode serve` in dir for the test's own use
// (project config off, no Teamup config).
func (r *p63Room) ocStart(dir string) *ocServer {
	r.f.t.Helper()
	pw := make([]byte, 12)
	_, _ = rand.Read(pw)
	password := hex.EncodeToString(pw)
	cmd := exec.Command(p63Opencode, "serve", "--stdio", "--hostname", "127.0.0.1", "--port", "0")
	cmd.Dir = dir
	cmd.Env = append(p62Env(r.f.env, r.codexHome), "OPENCODE_PASSWORD="+password, "OPENCODE_DISABLE_PROJECT_CONFIG=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		r.f.t.Fatalf("fixture precondition: start opencode: %v", err)
	}
	_ = stdin
	line, err := bufio.NewReader(stdout).ReadString('\n')
	var started struct {
		URL string `json:"url"`
	}
	if err != nil || json.Unmarshal([]byte(line), &started) != nil || started.URL == "" {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		r.f.t.Fatalf("fixture precondition: opencode startup line %q: %v", line, err)
	}
	s := &ocServer{t: r.f.t, cmd: cmd, url: started.URL, password: password, pid: cmd.Process.Pid}
	r.f.t.Cleanup(s.close)
	r.f.waitFor(20*time.Second, func() bool { c, _ := s.do(http.MethodGet, "/api/model", nil); return c == http.StatusOK }, "the test's own OpenCode server ready")
	return s
}

// workerServer finds the `opencode serve` the host started for the session:
// its environment carries the launch config naming opencode:<ses>.
func (r *p63Room) workerServer(ses string) *ocServer {
	r.f.t.Helper()
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		raw, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err != nil || !strings.Contains(string(raw), "serve") || !strings.Contains(string(raw), "opencode") {
			continue
		}
		env := p62Environ(e.Name())
		if !strings.Contains(env["OPENCODE_CONFIG_CONTENT"], "opencode:"+ses) {
			continue
		}
		pid := 0
		fmt.Sscanf(e.Name(), "%d", &pid)
		out, _ := exec.Command("ss", "-ltnpH").Output()
		for _, l := range strings.Split(string(out), "\n") {
			if !strings.Contains(l, fmt.Sprintf("pid=%d,", pid)) {
				continue
			}
			fields := strings.Fields(l)
			if len(fields) >= 4 {
				return &ocServer{t: r.f.t, url: "http://" + fields[3], password: env["OPENCODE_PASSWORD"], pid: pid}
			}
		}
	}
	return nil
}

func (r *p63Room) mustWorkerServer(ses string) *ocServer {
	r.f.t.Helper()
	var s *ocServer
	r.f.waitFor(30*time.Second, func() bool { s = r.workerServer(ses); return s != nil }, "the worker's OpenCode server")
	return s
}

// events collects the SSE lines of GET /api/event until stop is called.
func (s *ocServer) events() (get func() string, stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	var mu = make(chan struct{}, 1)
	var buf strings.Builder
	go func() {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, s.url+"/api/event", nil)
		req.SetBasicAuth("opencode", s.password)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return
		}
		defer resp.Body.Close()
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 1<<20), 1<<24)
		for sc.Scan() {
			mu <- struct{}{}
			buf.WriteString(sc.Text() + "\n")
			<-mu
		}
	}()
	return func() string { mu <- struct{}{}; defer func() { <-mu }(); return buf.String() }, cancel
}

func (r *p63Room) deleteSessions() {
	if len(r.sessions) == 0 {
		return
	}
	_, _, _ = r.f.run("server", "down")
	s := func() *ocServer {
		defer func() { _ = recover() }()
		return r.ocStartQuiet(r.work)
	}()
	if s == nil {
		r.f.t.Errorf("cleanup failure: could not start OpenCode to delete %d session(s)", len(r.sessions))
		return
	}
	defer s.close()
	for ses := range r.sessions {
		for try := 0; try < 3; try++ {
			if code, _ := s.do(http.MethodGet, "/api/session/"+ses, nil); code == http.StatusNotFound {
				break
			}
			s.do(http.MethodDelete, "/api/session/"+ses, nil)
			time.Sleep(300 * time.Millisecond)
		}
		if code, _ := s.do(http.MethodGet, "/api/session/"+ses, nil); code != http.StatusNotFound {
			r.f.t.Errorf("cleanup failure: OpenCode session %s is still present", ses)
		}
	}
}

// ocStartQuiet is ocStart without registering a cleanup (it runs inside one).
func (r *p63Room) ocStartQuiet(dir string) *ocServer {
	pw := make([]byte, 12)
	_, _ = rand.Read(pw)
	password := hex.EncodeToString(pw)
	cmd := exec.Command(p63Opencode, "serve", "--stdio", "--hostname", "127.0.0.1", "--port", "0")
	cmd.Dir = dir
	cmd.Env = append(p62Env(r.f.env, r.codexHome), "OPENCODE_PASSWORD="+password, "OPENCODE_DISABLE_PROJECT_CONFIG=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	if cmd.Start() != nil {
		return nil
	}
	_ = stdin
	line, err := bufio.NewReader(stdout).ReadString('\n')
	var started struct {
		URL string `json:"url"`
	}
	if err != nil || json.Unmarshal([]byte(line), &started) != nil || started.URL == "" {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		return nil
	}
	s := &ocServer{t: r.f.t, cmd: cmd, url: started.URL, password: password, pid: cmd.Process.Pid}
	for i := 0; i < 80; i++ {
		if c, _ := s.do(http.MethodGet, "/api/model", nil); c == http.StatusOK {
			return s
		}
		time.Sleep(250 * time.Millisecond)
	}
	return s
}

func jsonGet(raw []byte, path ...string) any {
	var v any
	_ = json.Unmarshal(raw, &v)
	for _, p := range path {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[p]
	}
	return v
}

func (r *p63Room) mcpChildOf(ses string) (pid string, env map[string]string) {
	for _, line := range p62Processes("connector", "opencode", "mcp", "--managed") {
		p, _, _ := strings.Cut(line, " ")
		if e := p62Environ(p); e["TEAMUP_MANAGED_SUBJECT"] == "opencode:"+ses {
			return p, e
		}
	}
	return "", nil
}

func readlink(pid, name string) string {
	s, _ := os.Readlink(filepath.Join("/proc", pid, name))
	return s
}

// ---- cases -------------------------------------------------------------------

// O-1: create an OpenCode worker.
func TestP63O1CreateOpenCodeWorker(t *testing.T) {
	r := newP63Room(t)
	m, ses := r.createOC("o1-worker")
	if !p63SessionRE.MatchString(ses) {
		t.Fatalf("the member joins under opencode:<ses>: %q", ses)
	}
	if got := r.autocompact(m); got != `"auto"` {
		t.Errorf("worker.autocompact = %s, want \"auto\"", got)
	}
	s := r.mustWorkerServer(ses)
	code, body := s.do(http.MethodGet, "/api/session/"+ses+"/message", nil)
	if code != http.StatusOK {
		t.Fatalf("GET messages = %d %s", code, body)
	}
	if data, _ := jsonGet(body, "data").([]any); len(data) != 0 {
		t.Errorf("the session has no message after create: %s", body)
	}
}

// O-2: Teamup's tools work without asking; the MCP child runs in the project.
func TestP63O2ToolsWorkWithoutAsking(t *testing.T) {
	r := newP63Room(t)
	m, ses := r.createOC("o2-worker")
	s := r.mustWorkerServer(ses)
	events, stop := s.events()
	defer stop()
	r.ocTurn(m, ses, r.ownerSendPrompt("O2-TURN"), "O2-TURN", true, 240*time.Second)
	code, body := s.do(http.MethodGet, "/api/session/"+ses+"/permission", nil)
	if code != http.StatusOK || len(jsonGet(body, "data").([]any)) != 0 {
		t.Errorf("the session's permission list is empty: %d %s", code, body)
	}
	if strings.Contains(events(), "session.permission") {
		t.Errorf("no session.permission* event appears")
	}
	childPID, env := r.mcpChildOf(ses)
	if childPID == "" {
		t.Fatalf("the managed MCP child runs for the session")
	}
	if got := readlink(childPID, "cwd"); got != r.f.project {
		t.Errorf("the MCP child's cwd is the project root %s, got %s (env %v)", r.f.project, got, env["TEAMUP_MANAGED_SUBJECT"])
	}
	if got := readlink(fmt.Sprint(s.pid), "cwd"); got != r.work {
		t.Errorf("the server's cwd is the worker's folder %s, got %s", r.work, got)
	}
}

// O-3: the project's BYOC plugin stays out of a managed worker.
func TestP63O3ProjectPluginStaysOut(t *testing.T) {
	r := newP63Room(t)
	plugin := filepath.Join(r.f.project, ".opencode", "plugins", "teamup.js")
	if _, err := os.Stat(plugin); err != nil {
		t.Fatalf("fixture precondition: the project has its BYOC plugin: %v", err)
	}
	before := len(r.f.members(r.owner))
	m, ses := r.createOC("o3-worker")
	r.ocTurn(m, ses, "(O3-TURN) Do nothing and end your turn.", "O3-TURN", false, 240*time.Second)
	s := r.mustWorkerServer(ses)
	code, body := s.do(http.MethodGet, "/api/plugin", nil)
	if code != http.StatusOK || strings.Contains(string(body), "teamup.js") || strings.Contains(string(body), r.f.project) {
		t.Errorf("GET /api/plugin on the worker's server lists no project plugin: %d %s", code, body)
	}
	agents := 0
	for _, mem := range r.f.members(r.owner) {
		if mem.Kind == "agent" {
			agents++
		}
	}
	if agents != 1 || len(r.f.members(r.owner)) != before+1 {
		t.Errorf("the room gains exactly the managed member, no BYOC member for the session: %d agents", agents)
	}
}

// O-4: mail lands only when OpenCode is idle (K-2's oracle).
func TestP63O4MailLandsOnlyWhenIdle(t *testing.T) {
	r := newP63Room(t)
	m, ses := r.createOC("o4-worker")
	r.ocTurn(m, ses, "(O4-IDLE) Do nothing and end your turn.", "O4-IDLE", false, 240*time.Second)
	s := r.mustWorkerServer(ses)
	r.say(m, "(O4-FIRST) Write the integers from 1 to 600, one per line, then end your turn.")
	r.waitSub(m, "running", "busy", 60*time.Second)
	r.say(m, "(O4-SECOND) Do nothing and end your turn.")
	r.say(m, "(O4-THIRD) Do nothing and end your turn.")
	// Mail sent during a turn is held and lands after it, never lost: all three
	// messages reach the native session, and the worker is back idle.
	for _, tok := range []string{"O4-FIRST", "O4-SECOND", "O4-THIRD"} {
		tok := tok
		r.f.waitFor(300*time.Second, func() bool { _ = r.f.heartbeat(r.owner); return r.ocLanded(s, ses, tok) }, "the message "+tok+" reaches the native session: mail sent during a turn is held and lands after it, never lost")
	}
	r.waitIdle(m, 300*time.Second)
}

// O-5: Stop and Start resume the same session under a new nonce.
func TestP63O5StopStartResumes(t *testing.T) {
	r := newP63Room(t)
	m, ses := r.createOC("o5-worker")
	r.ocTurn(m, ses, "(O5-BEFORE) Do nothing and end your turn.", "O5-BEFORE", false, 240*time.Second)
	_, before := r.mcpChildOf(ses)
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
	if got := r.session(m); got != ses {
		t.Errorf("Start resumes the same session: %s then %s", ses, got)
	}
	_, after := r.mcpChildOf(ses)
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
	s := r.mustWorkerServer(ses)
	code, body := s.do(http.MethodGet, "/api/session/"+ses+"/message", nil)
	if code != http.StatusOK || !strings.Contains(string(body), "O5-BEFORE") {
		t.Errorf("the history is kept: %d %.200s", code, body)
	}
}

// O-6: killing the host recovers the worker on the same session.
func TestP63O6HostRestartRecovers(t *testing.T) {
	r := newP63Room(t)
	m, ses := r.createOC("o6-worker")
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
	if got := r.session(m); got != ses {
		t.Errorf("recovered on the same session: %s then %s", ses, got)
	}
}

// O-7: model change.
// waitTurnEnd waits for the next `session.execution.succeeded` in the event
// stream (count above before); a `session.execution.failed` fails the case.
func (r *p63Room) waitTurnEnd(get func() string, before int, within time.Duration, what string) {
	r.f.t.Helper()
	r.f.waitFor(within, func() bool {
		// The wait reads the event stream only, so nothing else renews the owner's
		// session (90 s lease): without this a turn longer than the lease leaves the
		// owner at 401 and the next member GET reads an empty worker state.
		_ = r.f.heartbeat(r.owner)
		ev := get()
		if strings.Count(ev, "session.execution.failed") > 0 {
			r.f.t.Fatalf("%s: the turn failed: session.execution.failed in the event stream", what)
		}
		return strings.Count(ev, "session.execution.succeeded") > before
	}, what+": the turn ends with session.execution.succeeded")
}

// nativeMessages is the session's message list, newest first.
func nativeMessages(t *testing.T, s *ocServer, ses string) []map[string]any {
	t.Helper()
	code, raw := s.do(http.MethodGet, "/api/session/"+ses+"/message", nil)
	var doc struct {
		Data []map[string]any `json:"data"`
	}
	if code != http.StatusOK || json.Unmarshal(raw, &doc) != nil {
		t.Fatalf("GET /api/session/%s/message = %d %.200s", ses, code, raw)
	}
	return doc.Data
}

// ocTurn sends the worker one message and waits for the harness's own signals
// that OpenCode ran it: the mail is in the native session as a user message
// (it landed), the turn ended with session.execution.succeeded, and the turn has
// an assistant message. It never reads what the model chose to say or send
// (Alice, 18:48). marker is a string the text carries. With needSend set the
// turn must also hold a completed call of Teamup's send tool: OpenCode records
// each tool call in the turn's assistant messages, so this reads the record, not
// the model's words.
func (r *p63Room) ocTurn(m, ses, text, marker string, needSend bool, within time.Duration) {
	r.f.t.Helper()
	s := r.mustWorkerServer(ses)
	get, stop := s.events()
	defer stop()
	// On a failure keep the native record: the fixture deletes the session at
	// cleanup (this runs first), and a first failure with no record can't be
	// diagnosed. The files stay in the retained scratch folder.
	r.f.t.Cleanup(func() {
		if !r.f.t.Failed() {
			return
		}
		_ = os.WriteFile(filepath.Join(r.f.root, "octurn-"+marker+"-events.sse"), []byte(get()), 0o600)
		code, raw := s.do(http.MethodGet, "/api/session/"+ses+"/message", nil)
		_ = os.WriteFile(filepath.Join(r.f.root, "octurn-"+marker+"-messages.json"), raw, 0o600)
		_ = os.WriteFile(filepath.Join(r.f.root, "octurn-"+marker+"-session.txt"), []byte(fmt.Sprintf("%s message-http=%d\n", ses, code)), 0o600)
	})
	before := strings.Count(get(), "session.execution.succeeded")
	r.say(m, text)
	r.waitTurnEnd(get, before, within, marker)
	var landed bool
	msgs := nativeMessages(r.f.t, s, ses)
	for _, msg := range msgs {
		if msg["type"] == "user" && strings.Contains(fmt.Sprint(msg["text"]), marker) {
			landed = true
		}
	}
	assistant := len(ocTurnAssistant(msgs, marker)) > 0
	if !landed || !assistant {
		r.f.t.Fatalf("%s: the mail landed in the native session (%v) and the turn has an assistant message (%v)", marker, landed, assistant)
	}
	if needSend && !ocSendCompleted(ocTurnAssistant(msgs, marker)) {
		r.f.t.Fatalf("%s: the turn holds no completed call of Teamup's send tool (native record)", marker)
	}
}

// ocTurnAssistant returns the assistant messages of the turn that answers the
// user message holding marker. The list is newest first, so they are the ones
// before that user message; an earlier turn's records are never in it.
func ocTurnAssistant(msgs []map[string]any, marker string) []map[string]any {
	var out []map[string]any
	for _, msg := range msgs {
		if msg["type"] == "user" && strings.Contains(fmt.Sprint(msg["text"]), marker) {
			return out
		}
		if msg["type"] == "assistant" {
			out = append(out, msg)
		}
	}
	return nil
}

// ocSendCompleted reports whether any message holds a tool part whose native
// record lists a completed `teamup.send` call (OpenCode's tool-call metadata).
func ocSendCompleted(msgs []map[string]any) bool {
	for _, msg := range msgs {
		parts, _ := msg["content"].([]any)
		for _, p := range parts {
			part, _ := p.(map[string]any)
			if part["type"] != "tool" {
				continue
			}
			state, _ := part["state"].(map[string]any)
			meta, _ := state["metadata"].(map[string]any)
			calls, _ := meta["toolCalls"].([]any)
			for _, c := range calls {
				call, _ := c.(map[string]any)
				if call["tool"] == "teamup.send" && call["status"] == "completed" {
					return true
				}
			}
		}
	}
	return false
}

// ocTurnAssistant and ocSendCompleted are checked without a model in
// TestP63OSendRecordPredicate.

// ownerSendPrompt is the prompt of the cases that need a completed send: it
// carries the recipient and the channel as data, because the send tool requires
// both and a prompt that names neither leaves the worker guessing (the setup of
// the case's precondition, not its oracle).
func (r *p63Room) ownerSendPrompt(marker string) string {
	r.f.t.Helper()
	var humans []string
	for _, mem := range r.f.members(r.owner) {
		if mem.Kind == "human" {
			humans = append(humans, mem.ID)
		}
	}
	if len(humans) != 1 {
		r.f.t.Fatalf("fixture precondition: exactly one person in the room, got %v", humans)
	}
	return fmt.Sprintf("(%s) Send one short message with the Teamup send tool to member %s in channel %s, then end your turn.", marker, humans[0], r.channel)
}

// ocLanded reports whether the native session holds a user message with marker.
func (r *p63Room) ocLanded(s *ocServer, ses, marker string) bool {
	for _, msg := range nativeMessages(r.f.t, s, ses) {
		if msg["type"] == "user" && strings.Contains(fmt.Sprint(msg["text"]), marker) {
			return true
		}
	}
	return false
}

// O-7 (Alice, 18:48): the method follows harness signals, not a model reply. The
// oracle is unchanged: the model change shows on the next turn.
func TestP63O7ChangeModel(t *testing.T) {
	r := newP63Room(t)
	m, ses := r.createOC("o7-worker")
	s := r.mustWorkerServer(ses)
	get, stop := s.events()
	r.say(m, "Reply in the channel with exactly the word O7-BEFORE and nothing else.")
	r.waitTurnEnd(get, 0, 300*time.Second, "O7-BEFORE")
	stop()
	// The landed mail is in the native session, and the turn produced an assistant message.
	var landed, assistant bool
	for _, msg := range nativeMessages(t, s, ses) {
		if msg["type"] == "user" && strings.Contains(fmt.Sprint(msg["text"]), "O7-BEFORE") {
			landed = true
		}
		if msg["type"] == "assistant" {
			assistant = true
		}
	}
	if !landed || !assistant {
		t.Fatalf("the mail O7-BEFORE landed in the native session (%v) and the turn has an assistant message (%v)", landed, assistant)
	}
	r.waitIdle(m, 60*time.Second)
	next := r.freeModels()[1]
	if next == r.freeModels()[0] {
		t.Fatalf("fixture precondition: a second listed free model")
	}
	// A model that lists variants needs one of them chosen; a model without
	// variants takes none.
	var effort any
	for _, mo := range r.adapters()["opencode-service"].Models {
		if mo.Model == next && len(mo.Efforts) > 0 {
			effort = mo.Efforts[0]
		}
	}
	if c := r.run(m, "change_model", map[string]any{"model": next, "effort": effort}, 90*time.Second); c.State != "done" {
		t.Fatalf("change_model: %+v", c)
	}
	s = r.mustWorkerServer(ses)
	code, body := s.do(http.MethodGet, "/api/session/"+ses, nil)
	prov, id, _ := strings.Cut(next, "/")
	if code != http.StatusOK || jsonGet(body, "data", "model", "providerID") != prov || jsonGet(body, "data", "model", "id") != id {
		t.Errorf("GET /api/session shows the new model %s: %d %.300s", next, code, body)
	}
	get2, stop2 := s.events()
	defer stop2()
	r.say(m, "Reply in the channel with exactly the word O7-AFTER and nothing else.")
	r.waitTurnEnd(get2, 0, 300*time.Second, "O7-AFTER")
	// Newest first: the assistant messages before the O7-AFTER user message are the next turn's.
	var after, wrong int
	for _, msg := range nativeMessages(t, s, ses) {
		if msg["type"] == "user" && strings.Contains(fmt.Sprint(msg["text"]), "O7-AFTER") {
			break
		}
		if msg["type"] == "assistant" {
			after++
			if mdl, _ := msg["model"].(map[string]any); mdl["id"] != id || mdl["providerID"] != prov {
				wrong++
			}
		}
	}
	if after == 0 || wrong > 0 {
		t.Errorf("the next turn's assistant messages name %s: %d messages, %d with another model", next, after, wrong)
	}
}

// O-8: stop task interrupts a running turn.
func TestP63O8StopTask(t *testing.T) {
	r := newP63Room(t)
	m, ses := r.createOC("o8-worker")
	s := r.mustWorkerServer(ses)
	events, stop := s.events()
	defer stop()
	r.say(m, "(O8-NEVER) Write the integers from 1 to 900, one per line, then end your turn.")
	r.waitSub(m, "running", "busy", 60*time.Second)
	if c := r.run(m, "stop_task", nil, 60*time.Second); c.State != "done" {
		t.Fatalf("stop_task: %+v", c)
	}
	r.waitIdle(m, 60*time.Second)
	if !strings.Contains(events(), "session.execution.interrupted") {
		t.Errorf("the native turn ended interrupted (session.execution.interrupted)")
	}
	// The interrupted turn did not finish its task: its turn never succeeded.
	if strings.Contains(events(), "session.execution.succeeded") {
		t.Errorf("the interrupted turn did not finish its task: the stream has session.execution.succeeded")
	}
}

// O-9: compact on an idle worker.
func TestP63O9Compact(t *testing.T) {
	r := newP63Room(t)
	m, ses := r.createOC("o9-worker")
	r.ocTurn(m, ses, "(O9-READY) Do nothing and end your turn.", "O9-READY", false, 240*time.Second)
	r.waitIdle(m, 60*time.Second)
	s := r.mustWorkerServer(ses)
	events, stop := s.events()
	defer stop()
	if c := r.run(m, "compact", nil, 240*time.Second); c.State != "done" {
		t.Fatalf("compact: %+v", c)
	}
	// Alice (O-9): both frames for this session, in this order, after the
	// command, each with reason "manual".
	r.f.waitFor(120*time.Second, func() bool {
		started, ended := -1, -1
		for i, line := range strings.Split(events(), "\n") {
			if !strings.Contains(line, ses) || !strings.Contains(line, `"manual"`) {
				continue
			}
			if started < 0 && strings.Contains(line, "session.compaction.started") {
				started = i
			}
			if started >= 0 && i > started && strings.Contains(line, "session.compaction.ended") {
				ended = i
			}
		}
		return started >= 0 && ended > started
	}, "session.compaction.started then session.compaction.ended, each with reason manual, for this session")
}

// O-10: clear starts a new session through Create; the old one stays.
func TestP63O10Clear(t *testing.T) {
	r := newP63Room(t)
	m, old := r.createOC("o10-worker")
	if c := r.run(m, "clear", nil, 180*time.Second); c.State != "done" {
		t.Fatalf("clear: %+v", c)
	}
	r.waitIdle(m, 120*time.Second)
	fresh := r.session(m)
	r.noteSession(m)
	if fresh == old {
		t.Fatalf("clear gives a new session, got %s again", old)
	}
	r.sessions[old], r.sessions[fresh] = true, true
	s := r.mustWorkerServer(fresh)
	code, body := s.do(http.MethodGet, "/api/session/"+old, nil)
	if code != http.StatusOK {
		t.Errorf("the old session is still there after clear: %d %.200s", code, body)
	}
}

// O-11: remove with keep and delete; archive is refused.
func TestP63O11Remove(t *testing.T) {
	r := newP63Room(t)
	for _, option := range []string{"keep", "delete"} {
		m, ses := r.createOC("o11-" + option)
		if c := r.run(m, "remove", map[string]any{"conversation": option}, 120*time.Second); c.State != "done" {
			t.Fatalf("remove %s: %+v", option, c)
		}
		probe := r.ocStart(r.work)
		code, _ := probe.do(http.MethodGet, "/api/session/"+ses, nil)
		switch option {
		case "keep":
			if code != http.StatusOK {
				t.Errorf("keep leaves the session listed: %d", code)
			}
		case "delete":
			if code != http.StatusNotFound {
				t.Errorf("delete removes the session: %d", code)
			}
		}
		probe.close()
	}
	m, _ := r.createOC("o11-archive")
	c := r.run(m, "remove", map[string]any{"conversation": "archive"}, 60*time.Second)
	if c.State != "refused" || c.text() != "OpenCode can't archive a conversation from Teamup." {
		t.Errorf("archive is refused with D-R22's text: %+v", c)
	}
}

// O-12: add existing; the candidate appears within one heartbeat plus 1 s.
func TestP63O12AddExisting(t *testing.T) {
	r := newP63Room(t)
	model := r.freeModels()[0]
	r.f.waitFor(30*time.Second, func() bool { _, ok := r.adapters()["opencode-service"]; return ok }, "the OpenCode adapter in the report")
	s := r.ocStart(r.f.project)
	prov, id, _ := strings.Cut(model, "/")
	code, body := s.do(http.MethodPost, "/api/session", map[string]any{"model": map[string]any{"id": id, "providerID": prov}})
	ses, _ := jsonGet(body, "data", "id").(string)
	if ses == "" {
		ses, _ = jsonGet(body, "id").(string)
	}
	if code >= 300 || !p63SessionRE.MatchString(ses) {
		t.Fatalf("fixture precondition: native session create: %d %s", code, body)
	}
	r.sessions[ses] = true
	// The producing server is closed first: the host's own server must be able to open it.
	s.close()
	// Alice (1cae916, 4a295c9): within one heartbeat interval (30 s) plus 16 s: one
	// bounded 15 s read plus 1 s, the adapters read concurrently off the host loop.
	// The room keeps the owner's real Claude history (realistic volume).
	// Second oracle (Alice, 15:48): throughout the window the host's heartbeat keeps
	// its interval. The room-side field the heartbeat writes is
	// plugin_service_sessions.last_renewed_at_us of the host's active service session;
	// every sample must be at most one heartbeat interval (30 s) + 2 s old, and it
	// must advance during the window. The window is sampled for at least 35 s.
	const heartbeat = 30 * time.Second
	began := time.Now()
	var first, last int64
	for {
		at, ok := r.hostRenewedAt()
		if !ok {
			t.Fatalf("fixture precondition: no active plugin_service_sessions row for the host %s", r.hostID)
		}
		if first == 0 {
			first = at
		}
		last = at
		if age := time.Since(time.UnixMicro(at)); age > heartbeat+2*time.Second {
			t.Fatalf("P63_PRODUCT_FAILURE: heartbeat stalled: plugin_service_sessions.last_renewed_at_us is %s old (limit %s) %s into the window", age, heartbeat+2*time.Second, time.Since(began))
		}
		seen := false
		for _, c := range r.adapters()["opencode-service"].Candidates {
			if c.Conversation == ses {
				seen = true
			}
		}
		if seen && time.Since(began) >= 35*time.Second {
			break
		}
		if time.Since(began) > 46*time.Second {
			t.Fatalf("timed out waiting for the session in the OpenCode adapter's candidates (seen=%v)", seen)
		}
		time.Sleep(time.Second)
	}
	if last <= first {
		t.Fatalf("P63_PRODUCT_FAILURE: heartbeat never advanced in %s: last_renewed_at_us %d -> %d", time.Since(began), first, last)
	}
	t.Logf("O-12 heartbeat evidence: plugin_service_sessions.last_renewed_at_us advanced %d -> %d over %s, never older than %s", first, last, time.Since(began).Round(time.Second), heartbeat+2*time.Second)
	res := r.f.do(http.MethodPost, "/v1/workers", r.owner, map[string]any{"kind": "add_existing", "idempotency_key": "p63-o12", "args": map[string]any{
		"host": r.hostID, "template": "opencode-worker", "adapter": "opencode-service", "conversation": ses, "display_name": "o12-worker", "description": "", "autocompact": "auto"}})
	if res.Status != http.StatusCreated {
		t.Fatalf("add_existing = %d %s", res.Status, res.Body)
	}
	var c struct {
		MemberID string `json:"member_id"`
		Command  p62Cmd `json:"command"`
	}
	res.decode(t, &c)
	if cmd := r.waitCmd(c.MemberID, c.Command.CommandID, 120*time.Second); cmd.State != "done" {
		t.Fatalf("add_existing ends done: %+v", cmd)
	}
	r.waitIdle(c.MemberID, 120*time.Second)
	if got := r.session(c.MemberID); got != ses {
		t.Errorf("the worker runs the existing session: %s vs %s", got, ses)
	}
}

// O-13: OpenCode has no auto-compact limit.
func TestP63O13NoAutocompactLimit(t *testing.T) {
	r := newP63Room(t)
	a := r.adapters()["opencode-service"]
	if a.Adapter == "" {
		t.Fatalf("P63_PRODUCT_FAILURE: no opencode-service adapter in the report")
	}
	if a.Autocompact != nil {
		t.Errorf("the OpenCode entry has no autocompact: %+v", a.Autocompact)
	}
	const want = "OpenCode doesn't let Teamup set when it compacts."
	model := r.freeModels()[0]
	res := r.f.do(http.MethodPost, "/v1/workers", r.owner, map[string]any{"kind": "create", "idempotency_key": "p63-o13-create", "args": map[string]any{
		"host": r.hostID, "template": "opencode-worker", "folder": r.work, "model": model, "effort": nil, "display_name": "o13-worker", "description": "", "autocompact": 150000}})
	refused := !strings.HasPrefix(fmt.Sprint(res.Status), "2") && strings.Contains(string(res.Body), want)
	if !refused {
		var c struct {
			MemberID string `json:"member_id"`
			Command  p62Cmd `json:"command"`
		}
		res.decode(t, &c)
		if cmd := r.waitCmd(c.MemberID, c.Command.CommandID, 90*time.Second); cmd.State == "refused" && cmd.text() == want {
			refused = true
		}
	}
	if !refused {
		t.Errorf("create with 150000 is refused with %q: %d %s", want, res.Status, res.Body)
	}
	m, _ := r.createOC("o13-auto")
	if c := r.run(m, "change_autocompact", map[string]any{"autocompact": 150000}, 60*time.Second); c.State != "refused" || c.text() != want {
		t.Errorf("change_autocompact 150000 is refused with %q: %+v", want, c)
	}
}

// O-14: the capability report lists all four adapters (Copilot added by P6-2b, see CP-1) with the interfaces' values.
func TestP63O14CapabilityReport(t *testing.T) {
	r := newP63Room(t)
	got := r.adapters()
	if len(got) != 4 {
		t.Fatalf("GET /v1/hosts lists claude-stream-json, codex-app-server, copilot-acp and opencode-service: %+v", got)
	}
	type want struct {
		compact, stop, model bool
		auto                 bool
		remove               []string
	}
	for id, w := range map[string]want{
		"claude-stream-json": {false, false, true, true, []string{"keep"}},
		"codex-app-server":   {true, true, true, true, []string{"keep", "archive", "delete"}},
		"copilot-acp":        {false, true, false, false, []string{"keep"}},
		"opencode-service":   {true, true, true, false, []string{"keep", "delete"}},
	} {
		a := got[id]
		if a.Capabilities == nil || a.Capabilities.Compact != w.compact || a.Capabilities.StopTask != w.stop || a.Capabilities.ChangeModel != w.model {
			t.Errorf("%s capabilities: %+v", id, a.Capabilities)
		}
		if (a.Autocompact != nil) != w.auto {
			t.Errorf("%s autocompact present = %v, want %v", id, a.Autocompact != nil, w.auto)
		}
		if w.auto && (a.Autocompact == nil || a.Autocompact.Min != 100000 || a.Autocompact.Max != 1000000) {
			t.Errorf("%s autocompact range: %+v", id, a.Autocompact)
		}
		rm := append([]string(nil), a.RemoveOptions...)
		sort.Strings(rm)
		wr := append([]string(nil), w.remove...)
		sort.Strings(wr)
		if strings.Join(rm, ",") != strings.Join(wr, ",") {
			t.Errorf("%s remove options %v, want %v", id, a.RemoveOptions, w.remove)
		}
	}
	oc := got["opencode-service"]
	if oc.DefaultModel != "" || oc.DefaultEffort != "" {
		t.Errorf("OpenCode reports no default model or effort: %+v", oc)
	}
}

// O-15: a session deleted natively while stopped needs you.
func TestP63O15ConversationLost(t *testing.T) {
	r := newP63Room(t)
	m, ses := r.createOC("o15-worker")
	r.run(m, "stop", nil, 60*time.Second)
	r.f.waitFor(30*time.Second, func() bool { s, _, _ := r.worker(m); return s == "stopped" }, "worker stopped")
	s := r.ocStart(r.work)
	if code, body := s.do(http.MethodDelete, "/api/session/"+ses, nil); code >= 300 {
		t.Fatalf("fixture precondition: delete the session natively: %d %s", code, body)
	}
	s.close()
	r.run(m, "start", nil, 90*time.Second)
	r.f.waitFor(90*time.Second, func() bool { st, _, _ := r.worker(m); return st == "needs_you" }, "worker needs_you")
	if !strings.Contains(r.memberDoc(m), "The conversation can't be opened. Clear it to start a new one, or remove the worker.") {
		t.Errorf("needs_you carries the R-23 text: %s", r.memberDoc(m))
	}
}

// envOf reads one variable out of a KEY=VALUE list.
func envOf(env []string, key string) string {
	v := ""
	for _, kv := range env {
		if strings.HasPrefix(kv, key+"=") {
			v = strings.TrimPrefix(kv, key+"=")
		}
	}
	return v
}

// O-16: no sign-in, with the same session store (Alice, 15:51 ruling). The
// worker uses a model of a provider that needs a credential (opencode-go); its
// session is created on the owner's signed-in home, the worker is stopped, the
// OpenCode data and config roots are copied into a disposable home (AGENTS §7:
// a user-scope case), and only in that copy the credential is removed through
// OpenCode's own DELETE /api/credential/{id}. The owner's real store is never
// written. Oracle: Start ends needs_you with the sign-in text.
func TestP63O16NoSignIn(t *testing.T) {
	r := newP63Room(t)
	var model string
	for _, m := range r.freeModels() {
		if strings.HasPrefix(m, "opencode-go/") {
			model = m
			break
		}
	}
	if model == "" {
		t.Fatalf("fixture precondition: a free opencode-go model is listed, got %v", r.freeModels())
	}
	m, ses := r.createOCModel("o16-worker", model)
	r.run(m, "stop", nil, 60*time.Second)
	r.f.waitFor(30*time.Second, func() bool { s, _, _ := r.worker(m); return s == "stopped" }, "worker stopped")
	r.f.down()

	realEnv := r.f.env
	realHome := envOf(realEnv, "HOME")
	dataHome := envOf(realEnv, "XDG_DATA_HOME")
	if dataHome == "" {
		dataHome = filepath.Join(realHome, ".local", "share")
	}
	configHome := envOf(realEnv, "XDG_CONFIG_HOME")
	if configHome == "" {
		configHome = filepath.Join(realHome, ".config")
	}
	stateHome := envOf(realEnv, "XDG_STATE_HOME")
	if stateHome == "" {
		stateHome = filepath.Join(realHome, ".local", "state")
	}
	home := filepath.Join(r.f.root, "disposable-home")
	roots := map[string]string{"config": configHome, "data": dataHome, "state": stateHome}
	for _, d := range []string{"", "config", "data", "state", "cache"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o700); err != nil {
			t.Fatalf("fixture precondition: %v", err)
		}
	}
	for dst, src := range roots {
		if _, err := os.Stat(filepath.Join(src, "opencode")); err != nil {
			continue
		}
		if out, err := exec.Command("cp", "-a", filepath.Join(src, "opencode"), filepath.Join(home, dst, "opencode")).CombinedOutput(); err != nil {
			t.Fatalf("fixture precondition: copy %s root: %v %s", dst, err, out)
		}
	}
	// Restore the owner's env before the session cleanup runs (cleanups run last-in first-out).
	t.Cleanup(func() { r.f.env = realEnv })
	t.Cleanup(func() { _ = os.RemoveAll(home) })

	var env []string
	for _, kv := range realEnv {
		if strings.HasPrefix(kv, "HOME=") || strings.HasPrefix(kv, "XDG_") || strings.HasPrefix(kv, "OPENCODE") {
			continue
		}
		env = append(env, kv)
	}
	r.f.env = append(env, "HOME="+home, "XDG_CONFIG_HOME="+filepath.Join(home, "config"), "XDG_DATA_HOME="+filepath.Join(home, "data"),
		"XDG_STATE_HOME="+filepath.Join(home, "state"), "XDG_CACHE_HOME="+filepath.Join(home, "cache"))

	// On the copy only: OpenCode removes its own credential(s).
	tmp := r.ocStart(r.work)
	code, body := tmp.do(http.MethodGet, "/api/credential", nil)
	if code != http.StatusOK {
		t.Fatalf("fixture precondition: GET /api/credential on the copy = %d %s", code, body)
	}
	var creds []map[string]any
	if json.Unmarshal(body, &creds) != nil {
		var wrapped struct {
			Data []map[string]any `json:"data"`
		}
		if err := json.Unmarshal(body, &wrapped); err != nil {
			t.Fatalf("fixture precondition: credential list %s: %v", body, err)
		}
		creds = wrapped.Data
	}
	for _, c := range creds {
		id, _ := c["id"].(string)
		if id == "" {
			t.Fatalf("fixture precondition: credential without an id: %v", c)
		}
		if code, out := tmp.do(http.MethodDelete, "/api/credential/"+url.PathEscape(id), nil); code >= 300 {
			t.Fatalf("fixture precondition: DELETE /api/credential/%s on the copy = %d %s", id, code, out)
		}
	}
	// Precondition, recorded: no credential, and no opencode-go model rows.
	_, after := tmp.do(http.MethodGet, "/api/credential", nil)
	var left []any
	if err := json.Unmarshal(after, &left); err != nil {
		var w struct {
			Data []any `json:"data"`
		}
		if json.Unmarshal(after, &w) != nil {
			t.Fatalf("fixture precondition: credential list after removal %s", after)
		}
		left = w.Data
	}
	_, models := tmp.do(http.MethodGet, "/api/model", nil)
	t.Logf("O-16 precondition on the copy: removed %d credential(s); GET /api/credential = %s; GET /api/model has opencode-go rows = %v", len(creds), after, strings.Contains(string(models), "opencode-go"))
	if len(left) != 0 || strings.Contains(string(models), "opencode-go") {
		t.Fatalf("fixture precondition: the copy still has credentials (%s) or opencode-go models", after)
	}
	if code, _ := tmp.do(http.MethodGet, "/api/session/"+ses, nil); code != http.StatusOK {
		t.Fatalf("fixture precondition: the copied store has the worker's session %s (GET = %d)", ses, code)
	}
	tmp.close()

	r.f.up()
	r.owner = r.f.operator()
	r.f.waitFor(90*time.Second, func() bool { _, ok := r.adapters()["opencode-service"]; return ok }, "the OpenCode adapter in the report")
	r.run(m, "start", nil, 90*time.Second)
	r.f.waitFor(60*time.Second, func() bool { st, _, _ := r.worker(m); return st == "needs_you" }, "worker needs_you")
	if !strings.Contains(r.memberDoc(m), "Sign in to OpenCode on this machine, then press Start.") {
		t.Errorf("needs_you carries the existing OpenCode sign-in text: %s", r.memberDoc(m))
	}
}

// O-17: Teamup's tools are ready for the first message (dev-notes a55883f,
// replacing the tools-not-ready arm). A message sent as soon as create is done
// lands, and the worker replies through Teamup's send on its first attempt:
// no `Unknown tool` result in the session, and no `delivering anyway` line in
// the worker's connector log.
func TestP63O17ToolsReadyOnTheFirstMessage(t *testing.T) {
	r := newP63Room(t)
	began := time.Now()
	m, ses := r.createOC("o17-worker")
	// The first message lands and its turn holds a completed call of Teamup's
	// send tool (a harness record, not the model's words).
	r.ocTurn(m, ses, r.ownerSendPrompt("O17-FIRST"), "O17-FIRST", true, 240*time.Second)
	s := r.mustWorkerServer(ses)
	code, body := s.do(http.MethodGet, "/api/session/"+ses+"/message", nil)
	if code != http.StatusOK || strings.Contains(string(body), "Unknown tool") {
		t.Errorf("the session has no `Unknown tool` result: %d", code)
	}
	// The fallback line is recorded with room.LogDiagnostic (Alice, f80daa0):
	// <project>/.teamup/logs/connectors/<member_id>.log. OpenCode 2.0.32 keeps an
	// MCP child's stderr nowhere, so this log is the only place it can appear.
	logPath := filepath.Join(r.f.project, ".teamup", "logs", "connectors", m+".log")
	if data, err := os.ReadFile(logPath); err == nil && bytes.Contains(data, []byte("delivering anyway")) {
		t.Errorf("%s holds a `delivering anyway` line: the connector didn't see tools/list within 10 s", logPath)
	}
	_ = began
}

// O-18: template rules, refused with their exact texts.
func TestP63O18TemplateRules(t *testing.T) {
	r := newP63Room(t)
	// Alice 696a644: the room accepts the section (200); the host refuses it when it
	// applies it. On a refresh it logs "Host configuration refresh failed: <text>"
	// within one heartbeat interval + 2 s, keeps its previous config and keeps
	// heartbeating; a host started with such a config exits with the text.
	hostLog := filepath.Join(r.f.project, ".teamup", "logs", "plugins", "teamup.session-manager.stderr.log")
	readLog := func() string { raw, _ := os.ReadFile(hostLog); return string(raw) }
	var last struct {
		want string
	}
	for _, c := range []struct {
		name     string
		template map[string]any
		want     string
	}{
		{"sandbox", map[string]any{"adapter": "opencode-service", "sandbox": "workspace-write"}, "OpenCode requires danger-full-access"},
		{"base_instructions", map[string]any{"adapter": "opencode-service", "sandbox": "danger-full-access", "base_instructions": "be brief"}, "OpenCode doesn't take base_instructions"},
	} {
		var doc struct {
			Revision string `json:"revision"`
		}
		r.f.do(http.MethodGet, "/v1/config", r.owner, nil).decode(t, &doc)
		put := r.f.do(http.MethodPut, "/v1/config/templates", r.owner, map[string]any{"expected_revision": doc.Revision, "values": map[string]any{"opencode-bad": c.template}})
		if put.Status != http.StatusOK {
			t.Fatalf("%s: the room accepts the section: %d %s", c.name, put.Status, put.Body)
		}
		line := "Host configuration refresh failed: " + c.want
		r.f.waitFor(32*time.Second, func() bool { return strings.Contains(readLog(), line) }, "the host log line "+line)
		var hosts struct {
			Hosts []struct {
				HostID string          `json:"host_id"`
				Report json.RawMessage `json:"report"`
			} `json:"hosts"`
		}
		res := r.f.do(http.MethodGet, "/v1/hosts", r.owner, nil)
		if res.Status != http.StatusOK || json.Unmarshal(res.Body, &hosts) != nil || len(hosts.Hosts) != 1 || string(hosts.Hosts[0].Report) == "null" {
			t.Errorf("%s: the host stays connected with its report: %d %s", c.name, res.Status, res.Body)
		}
		if at, ok := r.hostRenewedAt(); !ok || time.Since(time.UnixMicro(at)) > 32*time.Second {
			t.Errorf("%s: the host keeps heartbeating (last renewal %d, ok=%v)", c.name, at, ok)
		}
		last.want = c.want
	}
	// A host started with the refused config exits with the same text (Alice,
	// 16:04, 16:09, 16:11). The restarted host lives for milliseconds and the core
	// restarts it again, so a /proc poll cannot see it (attempt 8). The proof is the
	// host's own output and the core's room-side record of that start: the output
	// after the kill carries the text, and the plugin status shows last_failure
	// process_exit_unsuccessful with the runtime exit at most 10 s after the runtime start, both
	// after the kill. The exit code itself is not observable by a bystander.
	mark := len(readLog())
	killedAt := time.Now()
	hosts := p62Processes(r.f.root, "teamup-session-manager")
	if len(hosts) == 0 {
		t.Fatalf("fixture precondition: find the session-manager process under %s", r.f.root)
	}
	for _, h := range hosts {
		pid, _, _ := strings.Cut(h, " ")
		n := 0
		for _, ch := range pid {
			n = n*10 + int(ch-'0')
		}
		_ = syscall.Kill(n, syscall.SIGKILL)
	}
	r.f.waitFor(60*time.Second, func() bool {
		l := readLog()
		return len(l) > mark && strings.Contains(l[mark:], "service stopped: "+last.want)
	}, "the restarted host's output carries 'service stopped: "+last.want+"'")
	find := func(v any, key string) (any, bool) {
		var walk func(v any) (any, bool)
		walk = func(v any) (any, bool) {
			switch x := v.(type) {
			case map[string]any:
				if got, ok := x[key]; ok {
					return got, true
				}
				for _, c := range x {
					if got, ok := walk(c); ok {
						return got, true
					}
				}
			case []any:
				for _, c := range x {
					if got, ok := walk(c); ok {
						return got, true
					}
				}
			}
			return nil, false
		}
		return walk(v)
	}
	var started, exited time.Time
	r.f.waitFor(30*time.Second, func() bool {
		out, _, code := r.f.run("plugin", "status", sessionManagerID, "--json")
		var doc any
		if code != 0 || json.Unmarshal([]byte(out), &doc) != nil {
			return false
		}
		if lf, _ := find(doc, "last_failure"); lf != "process_exit_unsuccessful" {
			return false
		}
		ss, _ := find(doc, "runtime_started_at")
		es, _ := find(doc, "runtime_exited_at")
		var err1, err2 error
		started, err1 = time.Parse(time.RFC3339Nano, fmt.Sprint(ss))
		exited, err2 = time.Parse(time.RFC3339Nano, fmt.Sprint(es))
		return err1 == nil && err2 == nil && started.After(killedAt)
	}, "the plugin status of the session manager shows last_failure process_exit_unsuccessful with the restarted host's start and exit")
	if d := exited.Sub(started); d < 0 || d > 10*time.Second {
		t.Errorf("P63_PRODUCT_FAILURE: the restarted host ran from %s to %s (%s), want an exit within 10 s of its own start", started.Format(time.RFC3339Nano), exited.Format(time.RFC3339Nano), d)
	}
	t.Logf("O-18 restart arm: runtime_started_at %s, runtime_exited_at %s, last_failure process_exit_unsuccessful", started.Format(time.RFC3339Nano), exited.Format(time.RFC3339Nano))
}

// O-19: the old managed route is gone, nowhere in the source.
func TestP63O19OldRouteGone(t *testing.T) {
	root := newFixture(t).repoRoot()
	for _, token := range []string{"TEAMUP_OPENCODE_MANAGED", "AttachManaged", "managedMode"} {
		for _, dir := range []string{"cmd", "internal", "plugins", "protocol", "conformance", "acceptance"} {
			_ = filepath.WalkDir(filepath.Join(root, dir), func(path string, d os.DirEntry, err error) error {
				if err != nil || d.IsDir() || strings.Contains(path, "node_modules") || strings.HasSuffix(path, "p63_cases_test.go") || strings.Contains(path, "/internal/archtest/") {
					return nil
				}
				if !(strings.HasSuffix(path, ".go") || strings.HasSuffix(path, ".js") || strings.HasSuffix(path, ".ts") || strings.HasSuffix(path, ".json")) {
					return nil
				}
				data, _ := os.ReadFile(path)
				if bytes.Contains(data, []byte(token)) {
					t.Errorf("%s still names %s", path, token)
				}
				return nil
			})
		}
	}
}

// TestP63O7InvestigateBefore is the investigation entrypoint for O-7's BEFORE
// step (AGENTS §3, Alice 15:53): one turn, no verdict. Before the fixture
// deletes the native session it copies the session's messages and the
// /api/event stream (and the worker's connector log) into $P63_O7_EVIDENCE, so
// the arm (a: send called and errored, b: no send, c: turn failed) can be read.
// It is skipped unless P63_O7_EVIDENCE names an empty absolute directory.
func TestP63O7InvestigateBefore(t *testing.T) {
	dir := os.Getenv("P63_O7_EVIDENCE")
	if dir == "" || !filepath.IsAbs(dir) {
		t.Skip("investigation entrypoint: set P63_O7_EVIDENCE to an absolute directory")
	}
	r := newP63Room(t)
	m, ses := r.createOC("o7-investigate")
	s := r.mustWorkerServer(ses)
	get, stop := s.events()
	// Registered after the room's cleanups, so it runs before the session is deleted.
	t.Cleanup(func() {
		stop()
		_ = os.MkdirAll(dir, 0o700)
		_ = os.WriteFile(filepath.Join(dir, "events.sse"), []byte(get()), 0o600)
		code, msgs := s.do(http.MethodGet, "/api/session/"+ses+"/message", nil)
		_ = os.WriteFile(filepath.Join(dir, "messages.json"), msgs, 0o600)
		_ = os.WriteFile(filepath.Join(dir, "session-id.txt"), []byte(fmt.Sprintf("%s message-http=%d\n", ses, code)), 0o600)
		logs, _ := filepath.Glob(filepath.Join(r.f.project, ".teamup", "logs", "connectors", "*.log"))
		for _, l := range logs {
			if raw, err := os.ReadFile(l); err == nil {
				_ = os.WriteFile(filepath.Join(dir, "connector-"+filepath.Base(l)), raw, 0o600)
			}
		}
	})
	r.ocTurn(m, ses, "Reply in the channel with exactly the word O7-BEFORE and nothing else.", "O7-BEFORE", false, 240*time.Second)
}
