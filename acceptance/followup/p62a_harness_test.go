//go:build acceptance && p62a

package followup

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"fmt"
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

	_ "modernc.org/sqlite"
)

// P6-2a cases K-1 to K-16 (contract implementation/2026-10-30-p6-2a-codex-
// contract-claude.md §5, interface interfaces/p6-2a.yaml). The real
// session-manager host, the real core and the owner's signed-in Codex (AGENTS
// §7: scratch folder, only the threads a run creates are deleted, TEAMUP_*,
// OPENCODE* and CLAUDE_CODE_* stripped, sign-in left alone). Claude Code
// stays fake-claude: its half of K-11 is argv only, no model.
//
// Run: go test -tags 'acceptance p62a' -count=1 -timeout 60m -run '^TestP62a' -v ./acceptance/followup

const (
	p62Onboarding = "Teamup created this conversation. Reply with OK."
	p62Applies    = "Applies when the worker next starts."
)

var p62UUID = `[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`

type p62Room struct {
	f         *fixture
	owner     string // operator session, not acting as a member: commands
	person    string // operator session attached as the person: sends
	channel   string
	hostID    string
	codexHome string
	work      string // scratch folder every Codex worker runs in
	wrapper   string // directory of the codex_binary stand-in
	claudeDir string
	threads   map[string]bool // native threads this run created
}

func p62Env(base []string, codexHome string) []string {
	var out []string
	for _, kv := range base {
		if strings.HasPrefix(kv, "TEAMUP_") || strings.HasPrefix(kv, "OPENCODE") || strings.HasPrefix(kv, "CLAUDE_CODE_") || strings.HasPrefix(kv, "CODEX_HOME=") {
			continue
		}
		out = append(out, kv)
	}
	return append(out, "CODEX_HOME="+codexHome)
}

// p62RoomHook lets another slice's cases add to the room's host section and
// templates before the room starts (P6-3 adds the OpenCode binary and template).
var p62RoomHook func(f *fixture, r *p62Room, section, templates map[string]any)

func newP62Room(t *testing.T) *p62Room {
	t.Helper()
	realCodex, err := exec.LookPath("codex")
	if err != nil {
		t.Fatalf("fixture precondition: the owner's installed codex: %v", err)
	}
	home, _ := os.UserHomeDir()
	codexHome := os.Getenv("CODEX_HOME")
	if codexHome == "" {
		codexHome = filepath.Join(home, ".codex")
	}
	if _, err := os.Stat(filepath.Join(codexHome, "auth.json")); err != nil {
		t.Fatalf("fixture precondition: Codex is signed in at %s: %v", codexHome, err)
	}
	f := newFixture(t)
	f.env = p62Env(f.env, codexHome)
	r := &p62Room{f: f, codexHome: codexHome, threads: map[string]bool{}}
	r.work = filepath.Join(f.root, "codex-work")
	r.wrapper = filepath.Join(f.root, "codexwrap")
	r.claudeDir = filepath.Join(f.root, "fakeclaude")
	for _, d := range []string{r.work, r.wrapper} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	f.installSessionManager()
	f.goBuildTagged(".", filepath.Join(r.claudeDir, "claude"), "./acceptance/followup/fake-claude", "acceptance")
	f.goBuildTagged(".", filepath.Join(r.wrapper, "codex"), "./acceptance/followup/fake-codex-gate", "acceptance")
	if err := os.WriteFile(filepath.Join(r.wrapper, "real-codex"), []byte(realCodex), 0o600); err != nil {
		t.Fatal(err)
	}
	sectionDoc := map[string]any{"claude_binary": filepath.Join(r.claudeDir, "claude"), "codex_binary": filepath.Join(r.wrapper, "codex")}
	templateDoc := map[string]any{
		"claude-worker": map[string]any{"adapter": "claude-stream-json", "model": "sonnet", "reasoning_effort": "medium"},
		"codex-worker": map[string]any{"adapter": "codex-app-server", "sandbox": "read-only", "approval_policy": "never",
			"base_instructions": "You are a Teamup test worker. Answer exactly what a message asks and nothing more."},
	}
	if p62RoomHook != nil {
		p62RoomHook(f, r, sectionDoc, templateDoc)
	}
	section, _ := json.Marshal(sectionDoc)
	f.writeCfg("plugins/"+sessionManagerID+".json", string(section))
	tpl, _ := json.Marshal(templateDoc)
	f.writeCfg("templates.json", string(tpl))
	f.up()
	f.must("plugin", "enable", sessionManagerID, "--json")
	r.owner = f.operator()
	r.person = f.sender()
	// A normal-priority message waits normal_delay_ms (default 60 s) before it
	// lands; the K cases watch a worker react to mail within seconds, so they
	// run with no wait. The delay is P4's, not P6-2a's, and has its own cases.
	{
		var doc struct {
			Revision string `json:"revision"`
		}
		f.do(http.MethodGet, "/v1/config", r.owner, nil).decode(t, &doc)
		if put := f.do(http.MethodPut, "/v1/config/settings", r.owner, map[string]any{"expected_revision": doc.Revision, "values": map[string]any{"normal_delay_ms": 0}}); put.Status != http.StatusOK {
			t.Fatalf("fixture precondition: normal_delay_ms 0: %d %s", put.Status, put.Body)
		}
	}
	r.channel = f.channelID(r.owner)
	t.Cleanup(r.deleteNativeThreads)
	f.waitFor(60*time.Second, func() bool {
		r.hostID = ""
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
	}, "the session-manager host listed with its capability report")
	return r
}

// ---- host report -----------------------------------------------------------

type p62Adapter struct {
	Adapter      string `json:"adapter"`
	Capabilities *struct {
		Compact     bool `json:"compact"`
		StopTask    bool `json:"stop_task"`
		ChangeModel bool `json:"change_model"`
	} `json:"capabilities"`
	Autocompact *struct {
		Min int64 `json:"min"`
		Max int64 `json:"max"`
	} `json:"autocompact"`
	Models []struct {
		Model   string   `json:"model"`
		Efforts []string `json:"efforts"`
	} `json:"models"`
	Candidates []struct {
		Conversation string `json:"conversation"`
		Folder       string `json:"folder"`
	} `json:"candidates"`
	RemoveOptions []string `json:"remove_options"`
	DefaultModel  string   `json:"default_model"`
	DefaultEffort string   `json:"default_effort"`
}

func (r *p62Room) adapters() map[string]p62Adapter {
	r.f.t.Helper()
	var hosts struct {
		Hosts []struct {
			Report struct {
				Adapters []p62Adapter `json:"adapters"`
			} `json:"report"`
		} `json:"hosts"`
	}
	res := r.f.do(http.MethodGet, "/v1/hosts", r.owner, nil)
	res.decode(r.f.t, &hosts)
	out := map[string]p62Adapter{}
	if len(hosts.Hosts) == 1 {
		for _, a := range hosts.Hosts[0].Report.Adapters {
			out[a.Adapter] = a
		}
	}
	return out
}

// cheapModel picks the listed Codex model that looks cheapest (a "mini" or
// "luna" name, else the last listed) and an effort it offers.
func (r *p62Room) cheapModel() (model, effort string) {
	r.f.t.Helper()
	a := r.adapters()["codex-app-server"]
	if len(a.Models) == 0 {
		r.f.t.Fatalf("the Codex adapter lists no models: %+v", a)
	}
	pick := a.Models[len(a.Models)-1]
	for _, m := range a.Models {
		if strings.Contains(m.Model, "mini") || strings.Contains(m.Model, "luna") {
			pick = m
			break
		}
	}
	effort = pick.Efforts[0]
	for _, e := range pick.Efforts {
		if e == "low" {
			effort = e
		}
	}
	return pick.Model, effort
}

// ---- commands and workers --------------------------------------------------

type p62Cmd struct {
	CommandID  string  `json:"command_id"`
	State      string  `json:"state"`
	ResultText *string `json:"result_text"`
}

func (c p62Cmd) text() string {
	if c.ResultText == nil {
		return ""
	}
	return *c.ResultText
}

// String prints the result text, not its pointer, wherever a case prints a
// command with %v or %+v.
func (c p62Cmd) String() string {
	return fmt.Sprintf("{CommandID:%s State:%s ResultText:%q}", c.CommandID, c.State, c.text())
}

func (r *p62Room) waitCmd(member, id string, within time.Duration) p62Cmd {
	r.f.t.Helper()
	var cmd p62Cmd
	r.f.waitFor(within, func() bool {
		r.f.do(http.MethodGet, "/v1/workers/"+member+"/commands/"+id, r.owner, nil).decode(r.f.t, &cmd)
		return cmd.State != "pending"
	}, "command "+id+" to finish")
	return cmd
}

func (r *p62Room) run(member, kind string, args map[string]any, within time.Duration) p62Cmd {
	r.f.t.Helper()
	if args == nil {
		args = map[string]any{}
	}
	res := r.f.do(http.MethodPost, "/v1/workers/"+member+"/commands", r.owner, map[string]any{"kind": kind, "args": args, "idempotency_key": "p62-" + kind + "-" + randomHex32()[:10]})
	var cmd p62Cmd
	res.decode(r.f.t, &cmd)
	if res.Status != http.StatusCreated {
		r.f.t.Fatalf("%s = %d %s", kind, res.Status, res.Body)
	}
	if cmd.State == "pending" {
		cmd = r.waitCmd(member, cmd.CommandID, within)
	}
	return cmd
}

func (r *p62Room) createCodex(name string, autocompact any) string {
	r.f.t.Helper()
	model, effort := r.cheapModel()
	res := r.f.do(http.MethodPost, "/v1/workers", r.owner, map[string]any{"kind": "create", "idempotency_key": "p62-c-" + name, "args": map[string]any{
		"host": r.hostID, "template": "codex-worker", "folder": r.work, "model": model, "effort": effort,
		"display_name": name, "description": "", "autocompact": autocompact}})
	if res.Status != http.StatusCreated {
		r.f.t.Fatalf("create %s = %d %s, want 201", name, res.Status, res.Body)
	}
	var c struct {
		MemberID string `json:"member_id"`
		Command  p62Cmd `json:"command"`
	}
	res.decode(r.f.t, &c)
	r.f.t.Cleanup(func() { r.noteThread(c.MemberID) })
	if cmd := r.waitCmd(c.MemberID, c.Command.CommandID, 200*time.Second); cmd.State != "done" {
		r.f.t.Fatalf("create %s ends done (the onboarding turn is one short model turn): %+v", name, cmd)
	}
	r.waitIdle(c.MemberID, 120*time.Second)
	r.noteThread(c.MemberID)
	return c.MemberID
}

func (r *p62Room) memberDoc(member string) string {
	return string(r.f.do(http.MethodGet, "/v1/members/"+member, r.owner, nil).Body)
}

func (r *p62Room) worker(member string) (state, sub string, doc map[string]json.RawMessage) {
	r.f.t.Helper()
	var m struct {
		Worker map[string]json.RawMessage `json:"worker"`
	}
	r.f.do(http.MethodGet, "/v1/members/"+member, r.owner, nil).decode(r.f.t, &m)
	_ = json.Unmarshal(m.Worker["state"], &state)
	_ = json.Unmarshal(m.Worker["sub_state"], &sub)
	return state, sub, m.Worker
}

func (r *p62Room) waitIdle(member string, within time.Duration) {
	r.f.t.Helper()
	r.waitSub(member, "running", "idle", within)
}

func (r *p62Room) waitSub(member, state, sub string, within time.Duration) {
	r.f.t.Helper()
	r.f.waitFor(within, func() bool { s, b, _ := r.worker(member); return s == state && b == sub }, "worker "+state+" · "+sub)
}

func (r *p62Room) autocompact(member string) string {
	_, _, w := r.worker(member)
	return strings.TrimSpace(string(w["autocompact"]))
}

var p62ThreadRE = regexp.MustCompile(`codex[^0-9a-f]{1,24}(` + p62UUID + `)`)

// threadOf is the native thread a member joined under (codex:<thread>). The
// member document no longer carries the connector subject (P6-1/P4), so the
// room's own record is read from a consistent VACUUM INTO copy: agent_members
// holds the namespace and the subject value.
func (r *p62Room) threadOf(member string) (string, bool) {
	if m := p62ThreadRE.FindStringSubmatch(r.memberDoc(member)); m != nil {
		return m[1], true
	}
	live, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: filepath.Join(r.f.teamup(), "data", "room.sqlite3"), RawQuery: "mode=ro"}).String())
	if err != nil {
		return "", false
	}
	defer live.Close()
	copyPath := filepath.Join(r.f.root, fmt.Sprintf("p62-copy-%d.sqlite3", time.Now().UnixNano()))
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
	if namespace != "codex" || !regexp.MustCompile("^"+p62UUID+"$").MatchString(subject) {
		return "", false
	}
	return subject, true
}

func (r *p62Room) thread(member string) string {
	r.f.t.Helper()
	thread, ok := r.threadOf(member)
	if !ok {
		r.f.t.Fatalf("the member joins under codex:<thread>: %s", r.memberDoc(member))
	}
	return thread
}

func (r *p62Room) noteThread(member string) {
	if thread, ok := r.threadOf(member); ok {
		r.threads[thread] = true
	}
}

// say sends one message to the worker as the owner.
func (r *p62Room) say(member, text string) {
	r.f.t.Helper()
	r.f.post(r.person, r.channel, member, text, nil)
}

// turn sends the worker one message and waits for the harness's own signals
// that Codex ran it: the message is in the native rollout as a user message
// (it landed) and a task_complete follows (the turn ended). It never reads what
// the model chose to say or send. marker is a string the text carries.
func (r *p62Room) turn(member, text, marker string, within time.Duration) {
	r.f.t.Helper()
	thread := r.thread(member)
	before := countLines(r.rolloutNow(thread), `"type":"task_complete"`)
	r.say(member, text)
	r.f.waitFor(within, func() bool {
		lines := r.rolloutNow(thread)
		return userLinesWith(lines, marker) > 0 && countLines(lines, `"type":"task_complete"`) > before
	}, "the native turn for "+marker+": the message is in the rollout and task_complete follows")
}

// userLinesWith counts rollout lines that are user messages holding marker.
func userLinesWith(lines []string, marker string) int {
	n := 0
	for _, l := range lines {
		if strings.Contains(l, `"role":"user"`) && strings.Contains(l, marker) {
			n++
		}
	}
	return n
}

// rolloutNow is the thread's native rollout, or nil while it does not exist.
func (r *p62Room) rolloutNow(thread string) []string {
	files, _ := filepath.Glob(filepath.Join(r.codexHome, "sessions", "*", "*", "*", "rollout-*-"+thread+".jsonl"))
	if len(files) != 1 {
		return nil
	}
	f, err := os.Open(files[0])
	if err != nil {
		return nil
	}
	defer f.Close()
	var lines []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<26)
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	return lines
}

// ---- native evidence -------------------------------------------------------

func (r *p62Room) rollout(thread string) []string {
	r.f.t.Helper()
	files, _ := filepath.Glob(filepath.Join(r.codexHome, "sessions", "*", "*", "*", "rollout-*-"+thread+".jsonl"))
	if len(files) != 1 {
		r.f.t.Fatalf("native rollout for %s: %v", thread, files)
	}
	f, err := os.Open(files[0])
	if err != nil {
		r.f.t.Fatal(err)
	}
	defer f.Close()
	var lines []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<26)
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	return lines
}

// userTurns counts the user turns in a native rollout. Older Codex wrote an
// event_msg user_message per turn; Codex 0.164 records each turn as a
// response_item message with role user, and also writes its own
// <environment_context> message under that role, which is not a turn.
func userTurns(lines []string) int {
	n := 0
	for _, l := range lines {
		var e struct {
			Type    string `json:"type"`
			Payload struct {
				Type    string `json:"type"`
				Role    string `json:"role"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"payload"`
		}
		if json.Unmarshal([]byte(l), &e) != nil {
			continue
		}
		switch {
		case e.Type == "event_msg" && e.Payload.Type == "user_message":
			n++
		case e.Type == "response_item" && e.Payload.Type == "message" && e.Payload.Role == "user":
			if len(e.Payload.Content) > 0 && !strings.HasPrefix(strings.TrimSpace(e.Payload.Content[0].Text), "<environment_context>") {
				n++
			}
		}
	}
	return n
}

func countLines(lines []string, sub string) int {
	n := 0
	for _, l := range lines {
		if strings.Contains(l, sub) {
			n++
		}
	}
	return n
}

// processes returns the command lines of processes whose command line holds all of parts.
func p62Processes(parts ...string) []string {
	entries, _ := os.ReadDir("/proc")
	var out []string
	for _, e := range entries {
		raw, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err != nil || len(raw) == 0 {
			continue
		}
		line := strings.ReplaceAll(strings.TrimRight(string(raw), "\x00"), "\x00", " ")
		ok := true
		for _, p := range parts {
			ok = ok && strings.Contains(line, p)
		}
		if ok {
			out = append(out, e.Name()+" "+line)
		}
	}
	sort.Strings(out)
	return out
}

func p62Environ(pid string) map[string]string {
	raw, _ := os.ReadFile(filepath.Join("/proc", pid, "environ"))
	env := map[string]string{}
	for _, kv := range strings.Split(string(raw), "\x00") {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	return env
}

// mcpChild returns the pid and managed environment of the member's managed
// Codex connector (the MCP child the app-server spawns).
func (r *p62Room) mcpChild(member string) (pid string, env map[string]string) {
	r.f.t.Helper()
	for _, line := range p62Processes("connector", "codex", "mcp", "--managed") {
		p, _, _ := strings.Cut(line, " ")
		if e := p62Environ(p); e["TEAMUP_MANAGED_MEMBER"] == member {
			return p, e
		}
	}
	return "", nil
}

// ---- a stdio client for the owner's Codex app-server ----------------------

type p62Native struct {
	t     *testing.T
	cmd   *exec.Cmd
	in    *json.Encoder
	lines chan map[string]json.RawMessage
	n     int
}

func (r *p62Room) native(cwd string) *p62Native {
	r.f.t.Helper()
	cmd := exec.Command("codex", "app-server", "--listen", "stdio://")
	cmd.Dir, cmd.Env = cwd, r.f.env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		r.f.t.Fatalf("fixture precondition: start codex app-server: %v", err)
	}
	n := &p62Native{t: r.f.t, cmd: cmd, in: json.NewEncoder(stdin), lines: make(chan map[string]json.RawMessage, 1024)}
	go func() {
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 1<<20), 1<<26)
		for sc.Scan() {
			var m map[string]json.RawMessage
			if json.Unmarshal(sc.Bytes(), &m) == nil {
				n.lines <- m
			}
		}
		close(n.lines)
	}()
	r.f.t.Cleanup(n.close)
	n.call("initialize", map[string]any{"clientInfo": map[string]any{"name": "p62a-acceptance", "version": "1"}, "capabilities": map[string]any{"experimentalApi": true}})
	_ = n.in.Encode(map[string]any{"method": "initialized"})
	return n
}

func (n *p62Native) close() {
	if n.cmd.Process != nil {
		_ = syscall.Kill(-n.cmd.Process.Pid, syscall.SIGKILL)
		_ = n.cmd.Wait()
	}
}

// call returns the result, or the error object as a string prefixed "error:".
func (n *p62Native) call(method string, params map[string]any) string {
	n.t.Helper()
	n.n++
	id := n.n
	_ = n.in.Encode(map[string]any{"id": id, "method": method, "params": params})
	deadline := time.After(60 * time.Second)
	for {
		select {
		case m, ok := <-n.lines:
			if !ok {
				n.t.Fatalf("native %s: app-server closed", method)
			}
			if string(m["id"]) == fmt.Sprint(id) {
				if e, bad := m["error"]; bad {
					return "error:" + string(e)
				}
				return string(m["result"])
			}
		case <-deadline:
			n.t.Fatalf("native %s: no answer in 60s", method)
		}
	}
}

func (n *p62Native) waitMethod(method string, within time.Duration) {
	n.t.Helper()
	deadline := time.After(within)
	for {
		select {
		case m, ok := <-n.lines:
			if !ok {
				n.t.Fatalf("native: closed waiting for %s", method)
			}
			if string(m["method"]) == `"`+method+`"` {
				return
			}
		case <-deadline:
			n.t.Fatalf("native: no %s in %v", method, within)
		}
	}
}

// deleteNativeThreads deletes the threads this run created and checks it: the
// room is taken down first (a worker's app-server holds its thread open), each
// thread/delete reply is read, and the rollout file must be gone. A thread that
// is still there after three tries is a cleanup failure and fails the case.
func (r *p62Room) deleteNativeThreads() {
	if len(r.threads) == 0 {
		return
	}
	_, _, _ = r.f.run("server", "down")
	rolloutGone := func(thread string) bool {
		files, _ := filepath.Glob(filepath.Join(r.codexHome, "sessions", "*", "*", "*", "rollout-*-"+thread+".jsonl"))
		return len(files) == 0
	}
	pending := map[string]bool{}
	for thread := range r.threads {
		if !rolloutGone(thread) {
			pending[thread] = true
		}
	}
	for try := 0; try < 3 && len(pending) > 0; try++ {
		func() {
			cmd := exec.Command("codex", "app-server", "--listen", "stdio://")
			cmd.Dir, cmd.Env = r.work, r.f.env
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
			stdin, _ := cmd.StdinPipe()
			stdout, _ := cmd.StdoutPipe()
			if cmd.Start() != nil {
				return
			}
			defer func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); _ = cmd.Wait() }()
			replies := make(chan string, 64)
			go func() {
				sc := bufio.NewScanner(stdout)
				sc.Buffer(make([]byte, 1<<20), 1<<24)
				for sc.Scan() {
					replies <- sc.Text()
				}
				close(replies)
			}()
			enc := json.NewEncoder(stdin)
			_ = enc.Encode(map[string]any{"id": 1, "method": "initialize", "params": map[string]any{"clientInfo": map[string]any{"name": "p62a-cleanup", "version": "1"}, "capabilities": map[string]any{"experimentalApi": true}}})
			_ = enc.Encode(map[string]any{"method": "initialized"})
			want := 0
			for thread := range pending {
				want++
				_ = enc.Encode(map[string]any{"id": 100 + want, "method": "thread/delete", "params": map[string]any{"threadId": thread}})
			}
			deadline := time.After(15 * time.Second)
			for got := 0; got < want; {
				select {
				case line, ok := <-replies:
					if !ok {
						return
					}
					var m struct {
						ID int `json:"id"`
					}
					if json.Unmarshal([]byte(line), &m) == nil && m.ID > 100 {
						got++
					}
				case <-deadline:
					return
				}
			}
		}()
		time.Sleep(500 * time.Millisecond)
		for thread := range pending {
			if rolloutGone(thread) {
				delete(pending, thread)
			}
		}
	}
	for thread := range pending {
		r.f.t.Errorf("cleanup failure: native thread %s is still present after three delete attempts", thread)
	}
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }

func p62ArgValue(args []string, name string) (string, bool) {
	for i, a := range args {
		if a == name && i+1 < len(args) {
			return args[i+1], true
		}
	}
	return "", false
}

// gateTurn reads the gate wrapper's record: the native turn ID of the
// onboarding turn it is withholding the completion of, and when it saw it.
func (r *p62Room) gateTurn() (string, time.Time) {
	raw, err := os.ReadFile(filepath.Join(r.wrapper, "gate-record.jsonl"))
	if err != nil {
		return "", time.Time{}
	}
	for _, line := range strings.Split(string(raw), "\n") {
		var e struct {
			Event  string `json:"event"`
			At     string `json:"at"`
			TurnID string `json:"turn_id"`
		}
		if json.Unmarshal([]byte(line), &e) == nil && e.Event == "onboarding_turn_id" && e.TurnID != "" {
			at, _ := time.Parse(time.RFC3339Nano, e.At)
			return e.TurnID, at
		}
	}
	return "", time.Time{}
}

// hostOperation reports whether the host store holds an operation record for
// the command (the host's durable record that it is running it).
func (r *p62Room) hostOperation(commandID string) bool {
	files, _ := filepath.Glob(filepath.Join(r.f.teamup(), "data", "host", "svc_*.sqlite3"))
	for _, file := range files {
		db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: file, RawQuery: "mode=ro"}).String())
		if err != nil {
			continue
		}
		var n int
		err = db.QueryRow("SELECT count(*) FROM operation WHERE command_id = ?", commandID).Scan(&n)
		db.Close()
		if err == nil && n > 0 {
			return true
		}
	}
	return false
}
