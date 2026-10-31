//go:build acceptance && p62a

package followup

// P6-2b cases CP-1 to CP-16 (contract implementation/2026-10-30-p6-2b-copilot-
// contract-claude.md §6, interface interfaces/p6-2b.yaml). The real
// session-manager host, the real core and the owner's signed-in Copilot CLI
// (AGENTS §7: scratch folder, only the conversations a run creates are removed,
// TEAMUP_*, OPENCODE* and CLAUDE_CODE_* stripped, sign-in left alone). The room
// is the P6-2a room (Claude fake, Codex real) with a Copilot recording wrapper
// as copilot_binary and a copilot-worker template added.
//
// Waits use harness signals only: the room's worker state, read state, and the
// ACP stream between the host and Copilot (stopReason, prompt order), recorded
// by acceptance/followup/copilot-acp-tee. No case waits on, or reads, what the
// model chose to say. CP-14 hides the credential with bubblewrap over an empty
// home (AGENTS §7: a credential-state change; the owner's real store is
// read-only there).
//
// Run: go test -tags 'acceptance p62a' -count=1 -timeout 60m -run '^TestP62b' -v ./acceptance/followup

import (
	"bufio"
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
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

var p62bSubjectRE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// The launch arguments of interfaces/p6-2b.yaml (copilot_native.launch).
var p62bLaunch = []string{"--acp", "--allow-all", "--disable-builtin-mcps", "--no-custom-instructions", "--no-auto-update", "--no-color"}

const (
	p62bCompactText     = "Copilot can't compact a conversation from Teamup."
	p62bChangeModelText = "Copilot doesn't let Teamup change its model."
	p62bAutocompactText = "Copilot doesn't let Teamup set when it compacts."
	p62bArchiveText     = "Copilot can't archive a conversation from Teamup."
	p62bDeleteText      = "Copilot can't delete a conversation from Teamup."
	p62bGoneText        = "The conversation can't be opened. Clear it to start a new one, or remove the worker."
	p62bSignInText      = "Sign in to Copilot on this machine, then press Start."
)

type p62bRoom struct {
	*p62Room
	copilot string // the owner's installed copilot
	wrapDir string // the recording wrapper and its helper files
	teeLog  string
	owned   map[string]bool // conversations this run created, removed at cleanup
}

// newP62bRoom builds the room: the recording wrapper (the host's copilot_binary)
// and a copilot-worker template are added to the P6-2a room.
func newP62bRoom(t *testing.T) *p62bRoom {
	t.Helper()
	copilot, err := exec.LookPath("copilot")
	if err != nil {
		t.Fatalf("fixture precondition: the owner's installed copilot: %v", err)
	}
	var r *p62bRoom
	p62RoomHook = func(f *fixture, base *p62Room, section, templates map[string]any) {
		// The fixture gives the room empty HOME/XDG roots; Copilot must see the
		// owner's signed-in install (AGENTS §7). Only CP-14 hides the credential.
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
		wrap := filepath.Join(f.root, "copilotwrap")
		if err := os.MkdirAll(wrap, 0o700); err != nil {
			t.Fatal(err)
		}
		f.goBuildTagged(".", filepath.Join(wrap, "copilot"), "./acceptance/followup/copilot-acp-tee", "acceptance")
		realScript := filepath.Join(wrap, "real.sh")
		if err := os.WriteFile(realScript, []byte(p62bRealScript(copilot, wrap, f.root)), 0o700); err != nil {
			t.Fatal(err)
		}
		// The wrapper's settings are files beside it: the core starts the host with
		// an allowlisted environment, so ambient variables never reach it.
		if err := os.WriteFile(filepath.Join(wrap, "tee.real"), []byte(realScript), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(wrap, "tee.log"), []byte(filepath.Join(wrap, "acp.jsonl")), 0o600); err != nil {
			t.Fatal(err)
		}
		f.env = env
		section["copilot_binary"] = filepath.Join(wrap, "copilot")
		templates["copilot-worker"] = map[string]any{"adapter": "copilot-acp", "sandbox": "danger-full-access"}
		r = &p62bRoom{copilot: copilot, wrapDir: wrap, teeLog: filepath.Join(wrap, "acp.jsonl"), owned: map[string]bool{}}
	}
	defer func() { p62RoomHook = nil }()
	base := newP62Room(t)
	r.p62Room = base
	t.Cleanup(r.removeOwned)
	return r
}

// p62bRealScript runs the real copilot, or, while the noauth flag file exists,
// the same binary inside bubblewrap over an empty home (the recipe of Bob's
// native record item 9/11): the owner's home, keyring runtime directory and
// D-Bus are hidden, so Copilot has no sign-in. The fixture root stays writable.
func p62bRealScript(copilot, wrap, root string) string {
	home, _ := os.UserHomeDir()
	native := filepath.Join(home, ".bun", "install", "global", "node_modules", "@github", "copilot-linux-x64", "copilot")
	return fmt.Sprintf(`#!/bin/bash
if [ -e %[1]s/noauth ]; then
  exec bwrap --die-with-parent --unshare-pid --ro-bind / / --bind %[1]s/emptyhome %[2]s --bind %[3]s %[3]s \
    --tmpfs /run/user/%[4]d --tmpfs /opt --ro-bind %[5]s /opt/copilot --proc /proc --dev /dev --tmpfs /tmp \
    --unsetenv XDG_RUNTIME_DIR --unsetenv DBUS_SESSION_BUS_ADDRESS /opt/copilot "$@"
fi
exec %[6]s "$@"
`, wrap, home, root, os.Getuid(), native, copilot)
}

// hostRenewedAt is the host's last heartbeat renewal (microseconds since the
// epoch) from a consistent VACUUM INTO copy of the room database.
func (r *p62bRoom) hostRenewedAt() (int64, bool) {
	live, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: filepath.Join(r.f.teamup(), "data", "room.sqlite3"), RawQuery: "mode=ro"}).String())
	if err != nil {
		return 0, false
	}
	defer live.Close()
	copyPath := filepath.Join(r.f.root, fmt.Sprintf("p62b-hb-%d.sqlite3", time.Now().UnixNano()))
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

// ---- the owner's Copilot state ---------------------------------------------

func (r *p62bRoom) stateDir(id string) string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".copilot", "session-state", id)
}

// removeOwned removes the conversations this run created (their state
// directories, the control the contract's CP-13 itself uses). A Copilot that is
// still running recreates its session directory when it shuts down, so the room
// is stopped and every Copilot process of this run has exited before anything is
// removed, and each removal is checked again after a moment.
func (r *p62bRoom) removeOwned() {
	_, _, _ = r.f.run("server", "down")
	r.f.t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for r.copilotUnderRoot() > 0 && time.Now().Before(deadline) {
		time.Sleep(500 * time.Millisecond)
	}
	if n := r.copilotUnderRoot(); n > 0 {
		r.f.t.Errorf("cleanup failure: %d Copilot process(es) of this run are still running; their conversations are not removed", n)
		return
	}
	for id := range r.owned {
		_ = os.RemoveAll(r.stateDir(id))
	}
	time.Sleep(2 * time.Second)
	for id := range r.owned {
		if _, err := os.Stat(r.stateDir(id)); err == nil {
			_ = os.RemoveAll(r.stateDir(id))
			if _, err := os.Stat(r.stateDir(id)); err == nil {
				r.f.t.Errorf("cleanup failure: conversation %s is still in %s", id, r.stateDir(id))
			}
		}
	}
}

// copilotUnderRoot counts running Copilot ACP processes whose working folder is
// inside this run's fixture root.
func (r *p62bRoom) copilotUnderRoot() int {
	n := 0
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		raw, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err != nil || !bytes.Contains(raw, []byte("--acp")) || !bytes.Contains(raw, []byte("--allow-all")) {
			continue
		}
		cwd, err := os.Readlink(filepath.Join("/proc", e.Name(), "cwd"))
		if err == nil && strings.HasPrefix(cwd, r.f.root) {
			n++
		}
	}
	return n
}

// subject is the Copilot conversation a member joined under (copilot:<id>), read
// from the room's own record in a consistent VACUUM INTO copy.
func (r *p62bRoom) subject(member string) (string, bool) {
	live, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: filepath.Join(r.f.teamup(), "data", "room.sqlite3"), RawQuery: "mode=ro"}).String())
	if err != nil {
		return "", false
	}
	defer live.Close()
	copyPath := filepath.Join(r.f.root, fmt.Sprintf("p62b-copy-%d.sqlite3", time.Now().UnixNano()))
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
	if namespace != "copilot" || !p62bSubjectRE.MatchString(subject) {
		return "", false
	}
	return subject, true
}

func (r *p62bRoom) conversation(member string) string {
	r.f.t.Helper()
	id, ok := r.subject(member)
	if !ok {
		r.f.t.Fatalf("the member joins under copilot:<id>: %s", r.memberDoc(member))
	}
	r.owned[id] = true
	return id
}

// createCP creates a Copilot worker in the project's work folder and waits for
// it to be running · idle (Create runs one setup turn, D-2).
func (r *p62bRoom) createCP(name string) (member, id string) {
	r.f.t.Helper()
	r.f.waitFor(46*time.Second, func() bool { _, ok := r.adapters()["copilot-acp"]; return ok }, "P62B_PRODUCT_FAILURE: the Copilot adapter in the report")
	res := r.f.do(http.MethodPost, "/v1/workers", r.owner, map[string]any{"kind": "create", "idempotency_key": "p62b-c-" + name, "args": map[string]any{
		"host": r.hostID, "template": "copilot-worker", "folder": r.work, "model": "auto", "effort": nil,
		"display_name": name, "description": "", "autocompact": "auto"}})
	if res.Status != http.StatusCreated {
		r.f.t.Fatalf("create %s = %d %s, want 201", name, res.Status, res.Body)
	}
	var c struct {
		MemberID string `json:"member_id"`
		Command  p62Cmd `json:"command"`
	}
	res.decode(r.f.t, &c)
	r.f.t.Cleanup(func() {
		if id, ok := r.subject(c.MemberID); ok {
			r.owned[id] = true
		}
	})
	if cmd := r.waitCmd(c.MemberID, c.Command.CommandID, 200*time.Second); cmd.State != "done" {
		r.f.t.Fatalf("create %s ends done (Create runs one setup turn): %+v", name, cmd)
	}
	r.waitIdle(c.MemberID, 60*time.Second)
	return c.MemberID, r.conversation(c.MemberID)
}

// ---- the ACP stream between the host and Copilot ---------------------------

type p62bLine struct {
	T     time.Time
	PID   int
	Ev    string
	Line  string
	Cwd   string
	Args  []string
	Child int
}

func (r *p62bRoom) records() []p62bLine {
	raw, err := os.ReadFile(r.teeLog)
	if err != nil {
		return nil
	}
	var out []p62bLine
	for _, l := range bytes.Split(raw, []byte("\n")) {
		if len(bytes.TrimSpace(l)) == 0 {
			continue
		}
		var x struct {
			T     string   `json:"t"`
			PID   int      `json:"pid"`
			Ev    string   `json:"ev"`
			Line  string   `json:"line"`
			Cwd   string   `json:"cwd"`
			Args  []string `json:"args"`
			Child int      `json:"child"`
		}
		if json.Unmarshal(l, &x) != nil {
			continue
		}
		at, _ := time.Parse(time.RFC3339Nano, x.T)
		out = append(out, p62bLine{T: at, PID: x.PID, Ev: x.Ev, Line: x.Line, Cwd: x.Cwd, Args: x.Args, Child: x.Child})
	}
	return out
}

// p62bPrompt is one session/prompt the host sent and how it ended.
type p62bPrompt struct {
	PID      int
	Session  string
	Text     string
	Sent     time.Time
	Done     time.Time // zero while it has no response
	Stop     string    // the response's stopReason
	Response bool
}

func (r *p62bRoom) prompts() []p62bPrompt {
	var out []p62bPrompt
	index := map[string]int{} // "pid/id" -> out index
	for _, l := range r.records() {
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				SessionID string `json:"sessionId"`
				Prompt    []struct {
					Text string `json:"text"`
				} `json:"prompt"`
			} `json:"params"`
			Result struct {
				StopReason string `json:"stopReason"`
			} `json:"result"`
		}
		if (l.Ev != "to" && l.Ev != "from") || json.Unmarshal([]byte(l.Line), &msg) != nil {
			continue
		}
		key := fmt.Sprintf("%d/%s", l.PID, msg.ID)
		if l.Ev == "to" && msg.Method == "session/prompt" {
			var text []string
			for _, p := range msg.Params.Prompt {
				text = append(text, p.Text)
			}
			index[key] = len(out)
			out = append(out, p62bPrompt{PID: l.PID, Session: msg.Params.SessionID, Text: strings.Join(text, "\n"), Sent: l.T})
		}
		if l.Ev == "from" && msg.Method == "" {
			if i, ok := index[key]; ok && !out[i].Response {
				out[i].Done, out[i].Stop, out[i].Response = l.T, msg.Result.StopReason, true
			}
		}
	}
	return out
}

// promptWith returns the prompts of session whose text holds marker.
func (r *p62bRoom) promptWith(session, marker string) []p62bPrompt {
	var out []p62bPrompt
	for _, p := range r.prompts() {
		if p.Session == session && strings.Contains(p.Text, marker) {
			out = append(out, p)
		}
	}
	return out
}

// waitPrompt waits for exactly the prompts holding marker to be sent and returns
// them; with ended it also waits until each has a response.
func (r *p62bRoom) waitPrompt(session, marker string, ended bool, within time.Duration) []p62bPrompt {
	r.f.t.Helper()
	var got []p62bPrompt
	r.f.waitFor(within, func() bool {
		got = r.promptWith(session, marker)
		if len(got) == 0 {
			return false
		}
		if ended {
			for _, p := range got {
				if !p.Response {
					return false
				}
			}
		}
		return true
	}, "the host sends the prompt "+marker+" to Copilot (ACP record)")
	return got
}

// workerStarts counts Copilot processes launched in the worker's folder.
func (r *p62bRoom) workerStarts() int {
	n := 0
	for _, l := range r.records() {
		if l.Ev == "start" && l.Cwd == r.work {
			n++
		}
	}
	return n
}

// childOfLastStart is the real Copilot process of the newest launch in the work folder.
func (r *p62bRoom) childOfLastStart() int {
	pid := 0
	for _, l := range r.records() {
		if l.Ev == "start" && l.Cwd == r.work {
			pid = l.Child
		}
	}
	return pid
}

// seenBy waits until the worker's read state for message is Seen.
func (r *p62bRoom) waitSeen(messageID, member string, within time.Duration) {
	r.f.t.Helper()
	r.f.waitFor(within, func() bool {
		res := r.f.do(http.MethodGet, "/v1/messages/"+messageID, r.owner, nil)
		var doc struct {
			Message struct {
				ReadState []struct {
					MemberID string  `json:"member_id"`
					SeenAt   *string `json:"seen_at"`
				} `json:"read_state"`
			} `json:"message"`
			ReadState []struct {
				MemberID string  `json:"member_id"`
				SeenAt   *string `json:"seen_at"`
			} `json:"read_state"`
		}
		if res.Status != http.StatusOK || json.Unmarshal(res.Body, &doc) != nil {
			return false
		}
		states := doc.ReadState
		if len(states) == 0 {
			states = doc.Message.ReadState
		}
		for _, s := range states {
			if s.MemberID == member && s.SeenAt != nil {
				return true
			}
		}
		return false
	}, "the worker's read state for "+messageID+" becomes Seen")
}

// ---- a minimal ACP client for the cases' own Copilot processes --------------

type p62bACP struct {
	t     *testing.T
	cmd   *exec.Cmd
	in    io.WriteCloser
	lines chan []byte
	id    int
}

// acpStart launches the owner's Copilot with the contract's arguments in cwd,
// outside the recording wrapper, and initializes it.
func (r *p62bRoom) acpStart(cwd string) *p62bACP { return r.acpStartBin(r.copilot, cwd) }

// acpStartBin is acpStart for a given binary (the recording wrapper, in the
// self-check).
func (r *p62bRoom) acpStartBin(bin, cwd string) *p62bACP {
	r.f.t.Helper()
	cmd := exec.Command(bin, p62bLaunch...)
	cmd.Dir = cwd
	var env []string
	for _, kv := range r.f.env {
		if strings.HasPrefix(kv, "TEAMUP_") || strings.HasPrefix(kv, "OPENCODE") || strings.HasPrefix(kv, "CLAUDE_CODE_") {
			continue
		}
		env = append(env, kv)
	}
	if bin != r.copilot {
		// The host launches the wrapper with the core's allowlisted service-plugin
		// environment (internal/plugins/host.go bootstrapEnvironment), nothing else.
		allowed := map[string]bool{"HOME": true, "PATH": true, "LANG": true, "LC_ALL": true, "LC_CTYPE": true, "TZ": true, "TMPDIR": true,
			"CODEX_HOME": true, "XDG_CONFIG_HOME": true, "XDG_DATA_HOME": true, "XDG_CACHE_HOME": true, "XDG_RUNTIME_DIR": true}
		var only []string
		for _, kv := range env {
			if name, _, ok := strings.Cut(kv, "="); ok && allowed[name] {
				only = append(only, kv)
			}
		}
		env = only
	}
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		r.f.t.Fatalf("fixture precondition: start copilot: %v", err)
	}
	c := &p62bACP{t: r.f.t, cmd: cmd, in: in, lines: make(chan []byte, 256)}
	go func() {
		reader := bufio.NewReaderSize(out, 1<<20)
		for {
			line, err := reader.ReadBytes('\n')
			if len(line) > 0 {
				c.lines <- line
			}
			if err != nil {
				close(c.lines)
				return
			}
		}
	}()
	r.f.t.Cleanup(c.close)
	if _, rpcErr := c.call("initialize", map[string]any{"protocolVersion": 1, "clientCapabilities": map[string]any{}}, 30*time.Second); rpcErr != "" {
		r.f.t.Fatalf("fixture precondition: copilot initialize: %s", rpcErr)
	}
	return c
}

func (c *p62bACP) close() {
	if c.cmd != nil && c.cmd.Process != nil {
		_ = c.in.Close()
		_ = syscall.Kill(-c.cmd.Process.Pid, syscall.SIGKILL)
		_ = c.cmd.Wait()
		c.cmd = nil
	}
}

// call sends one request and returns its result, or the error text.
func (c *p62bACP) call(method string, params any, within time.Duration) (json.RawMessage, string) {
	c.t.Helper()
	c.id++
	id := c.id
	raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if _, err := c.in.Write(append(raw, '\n')); err != nil {
		c.t.Fatalf("copilot stdin: %v", err)
	}
	deadline := time.After(within)
	for {
		select {
		case line, ok := <-c.lines:
			if !ok {
				c.t.Fatalf("copilot closed its output during %s", method)
			}
			var msg struct {
				ID     *int            `json:"id"`
				Method string          `json:"method"`
				Result json.RawMessage `json:"result"`
				Error  *struct {
					Code    int    `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			if json.Unmarshal(line, &msg) != nil || msg.ID == nil || *msg.ID != id || msg.Method != "" {
				continue
			}
			if msg.Error != nil {
				return nil, fmt.Sprintf("%d %s", msg.Error.Code, msg.Error.Message)
			}
			return msg.Result, ""
		case <-deadline:
			c.t.Fatalf("copilot did not answer %s within %s", method, within)
		}
	}
}

type p62bSession struct {
	SessionID string `json:"sessionId"`
	Cwd       string `json:"cwd"`
}

// list pages session/list for cwd until the end.
func (c *p62bACP) list(cwd string) []p62bSession {
	c.t.Helper()
	var all []p62bSession
	cursor := ""
	for page := 0; page < 20; page++ {
		params := map[string]any{"cwd": cwd}
		if cursor != "" {
			params["cursor"] = cursor
		}
		res, errText := c.call("session/list", params, 30*time.Second)
		if errText != "" {
			c.t.Fatalf("session/list: %s", errText)
		}
		var doc struct {
			Sessions   []p62bSession `json:"sessions"`
			NextCursor string        `json:"nextCursor"`
		}
		if json.Unmarshal(res, &doc) != nil {
			c.t.Fatalf("session/list result %s", res)
		}
		all = append(all, doc.Sessions...)
		if doc.NextCursor == "" {
			break
		}
		cursor = doc.NextCursor
	}
	return all
}

func (c *p62bACP) has(cwd, id string) bool {
	for _, s := range c.list(cwd) {
		if s.SessionID == id {
			return true
		}
	}
	return false
}

// nativeConversation makes a conversation in cwd the way the owner's Copilot
// does: session/new, then one short prompt so the session is durable (item 4).
// The wait is the prompt's response (stopReason), not any model wording.
func (r *p62bRoom) nativeConversation(cwd string) string {
	r.f.t.Helper()
	c := r.acpStart(cwd)
	res, errText := c.call("session/new", map[string]any{"cwd": cwd, "mcpServers": []any{}}, 60*time.Second)
	var doc struct {
		SessionID string `json:"sessionId"`
	}
	if errText != "" || json.Unmarshal(res, &doc) != nil || !p62bSubjectRE.MatchString(doc.SessionID) {
		r.f.t.Fatalf("fixture precondition: native session/new: %s %s", errText, res)
	}
	r.owned[doc.SessionID] = true
	res, errText = c.call("session/prompt", map[string]any{"sessionId": doc.SessionID, "prompt": []map[string]any{{"type": "text", "text": "(CP-NATIVE) Do nothing and end your turn."}}}, 180*time.Second)
	if errText != "" || !strings.Contains(string(res), `"stopReason"`) {
		r.f.t.Fatalf("fixture precondition: native prompt: %s %s", errText, res)
	}
	c.close()
	return doc.SessionID
}

// say posts a message to the worker and returns its ID.
func (r *p62bRoom) post(member, text string) string {
	r.f.t.Helper()
	return r.f.post(r.person, r.channel, member, text, nil).ID
}

func killPIDs(pids ...int) {
	for _, pid := range pids {
		if pid > 0 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}

// procDescendants lists the processes below pid, deepest first.
func procDescendants(pid int) []int {
	children := map[int][]int{}
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		raw, err := os.ReadFile(filepath.Join("/proc", e.Name(), "stat"))
		if err != nil {
			continue
		}
		var self, ppid int
		text := string(raw)
		i := strings.LastIndex(text, ")")
		if i < 0 {
			continue
		}
		fmt.Sscanf(e.Name(), "%d", &self)
		if f := strings.Fields(text[i+1:]); len(f) > 1 {
			fmt.Sscanf(f[1], "%d", &ppid)
		}
		children[ppid] = append(children[ppid], self)
	}
	var out []int
	var walk func(p int)
	walk = func(p int) {
		for _, c := range children[p] {
			walk(c)
			out = append(out, c)
		}
	}
	walk(pid)
	return out
}

func parsePIDs(lines []string) []int {
	var pids []int
	for _, l := range lines {
		pid, _, _ := strings.Cut(l, " ")
		n := 0
		for _, c := range pid {
			n = n*10 + int(c-'0')
		}
		pids = append(pids, n)
	}
	return pids
}

// ---- CP-1: the capability report -------------------------------------------

func TestP62bCP1CapabilityReport(t *testing.T) {
	r := newP62bRoom(t)
	r.f.waitFor(46*time.Second, func() bool { _, ok := r.adapters()["copilot-acp"]; return ok }, "P62B_PRODUCT_FAILURE: the copilot-acp adapter in the report")
	a := r.adapters()["copilot-acp"]
	if a.Capabilities == nil || a.Capabilities.Compact || !a.Capabilities.StopTask || a.Capabilities.ChangeModel {
		t.Errorf("capabilities = %+v, want compact=false stop_task=true change_model=false", a.Capabilities)
	}
	if a.Autocompact != nil {
		t.Errorf("autocompact is omitted, got %+v", a.Autocompact)
	}
	if strings.Join(a.RemoveOptions, ",") != "keep" {
		t.Errorf("remove options = %v, want [keep]", a.RemoveOptions)
	}
	if len(a.Models) != 1 || a.Models[0].Model != "auto" || len(a.Models[0].Efforts) != 0 {
		t.Errorf("models = %+v, want [{auto, no efforts}]", a.Models)
	}
	if a.DefaultModel != "auto" || a.DefaultEffort != "" {
		t.Errorf("default model/effort = %q/%q, want auto and none", a.DefaultModel, a.DefaultEffort)
	}
	var raw struct {
		Hosts []struct {
			Report struct {
				Adapters []map[string]json.RawMessage `json:"adapters"`
			} `json:"report"`
		} `json:"hosts"`
	}
	r.f.do(http.MethodGet, "/v1/hosts", r.owner, nil).decode(t, &raw)
	for _, ad := range raw.Hosts[0].Report.Adapters {
		if strings.Contains(string(ad["adapter"]), "copilot-acp") {
			if string(ad["default_effort"]) != "null" && ad["default_effort"] != nil {
				t.Errorf("default_effort = %s, want null", ad["default_effort"])
			}
			if _, present := ad["autocompact"]; present && string(ad["autocompact"]) != "null" {
				t.Errorf("autocompact present: %s", ad["autocompact"])
			}
		}
	}
}

// ---- CP-2: create, listed natively, survives a host restart -----------------

func TestP62bCP2CreateAndRestart(t *testing.T) {
	r := newP62bRoom(t)
	m, id := r.createCP("cp2-worker")
	probe := r.acpStart(r.work)
	if !probe.has(r.work, id) {
		t.Errorf("a fresh copilot --acp's session/list for %s contains %s", r.work, id)
	}
	probe.close()
	before := r.workerStarts()
	killPIDs(parsePIDs(p62Processes(r.f.root, "teamup-session-manager"))...)
	r.f.waitFor(120*time.Second, func() bool { return r.workerStarts() > before }, "the host's restart relaunches Copilot for the worker (ACP record)")
	r.waitIdle(m, 180*time.Second)
	if got := r.conversation(m); got != id {
		t.Errorf("after the host restart the worker is on %s, was %s", got, id)
	}
}

// ---- CP-3: add existing ----------------------------------------------------

func TestP62bCP3AddExisting(t *testing.T) {
	r := newP62bRoom(t)
	r.f.waitFor(46*time.Second, func() bool { _, ok := r.adapters()["copilot-acp"]; return ok }, "P62B_PRODUCT_FAILURE: the copilot-acp adapter in the report")
	id := r.nativeConversation(r.f.project)
	r.f.waitFor(46*time.Second, func() bool {
		for _, c := range r.adapters()["copilot-acp"].Candidates {
			if c.Conversation == id {
				return true
			}
		}
		return false
	}, "the conversation made in the owner's Copilot in the project folder is in the candidates")
	res := r.f.do(http.MethodPost, "/v1/workers", r.owner, map[string]any{"kind": "add_existing", "idempotency_key": "p62b-cp3", "args": map[string]any{
		"host": r.hostID, "template": "copilot-worker", "adapter": "copilot-acp", "conversation": id, "display_name": "cp3-worker", "description": "", "autocompact": "auto"}})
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
	if got := r.conversation(c.MemberID); got != id {
		t.Errorf("the worker runs the existing conversation: %s vs %s", got, id)
	}
}

// ---- CP-4: one landing, Seen, a turn that is not cancelled -----------------

func TestP62bCP4MailLands(t *testing.T) {
	r := newP62bRoom(t)
	m, id := r.createCP("cp4-worker")
	msg := r.post(m, "(CP4-MAIL) Do nothing and end your turn.")
	r.waitSeen(msg, m, 120*time.Second)
	got := r.waitPrompt(id, "CP4-MAIL", true, 240*time.Second)
	if len(got) != 1 {
		t.Errorf("one landing: the host sent %d prompts holding CP4-MAIL", len(got))
	}
	for _, p := range got {
		if p.Stop == "cancelled" || p.Stop == "" {
			t.Errorf("the turn ends with a stopReason other than cancelled, got %q", p.Stop)
		}
	}
	r.waitIdle(m, 60*time.Second)
}

// ---- CP-5: mail during a turn lands only after it --------------------------

func TestP62bCP5MailWaitsForTheTurn(t *testing.T) {
	r := newP62bRoom(t)
	m, id := r.createCP("cp5-worker")
	r.post(m, "(CP5-FIRST) Run the shell command `sleep 25`, then end your turn.")
	r.waitSub(m, "running", "busy", 90*time.Second)
	second := r.post(m, "(CP5-SECOND) Do nothing and end your turn.")
	r.waitSeen(second, m, 240*time.Second)
	first := r.waitPrompt(id, "CP5-FIRST", true, 240*time.Second)
	next := r.waitPrompt(id, "CP5-SECOND", true, 240*time.Second)
	if len(first) != 1 || len(next) != 1 {
		t.Fatalf("each mail lands once: %d prompts for CP5-FIRST, %d for CP5-SECOND", len(first), len(next))
	}
	if first[0].Stop != "end_turn" {
		t.Errorf("the first turn ends with end_turn (not cancelled), got %q", first[0].Stop)
	}
	if !next[0].Sent.After(first[0].Done) {
		t.Errorf("the second mail lands only after the first turn ends: sent %s, first ended %s", next[0].Sent.Format(time.RFC3339Nano), first[0].Done.Format(time.RFC3339Nano))
	}
}

// ---- CP-6: stop current task -----------------------------------------------

func TestP62bCP6StopTask(t *testing.T) {
	r := newP62bRoom(t)
	m, id := r.createCP("cp6-worker")
	r.post(m, "(CP6-LONG) Run the shell command `sleep 90`, then end your turn.")
	r.waitSub(m, "running", "busy", 90*time.Second)
	if c := r.run(m, "stop_task", nil, 60*time.Second); c.State != "done" {
		t.Fatalf("stop_task: %+v", c)
	}
	long := r.waitPrompt(id, "CP6-LONG", true, 60*time.Second)
	if len(long) != 1 || long[0].Stop != "cancelled" {
		t.Errorf("the stopped turn's stopReason is cancelled, got %+v", long)
	}
	r.waitIdle(m, 60*time.Second)
	next := r.post(m, "(CP6-NEXT) Do nothing and end your turn.")
	r.waitSeen(next, m, 180*time.Second)
	got := r.waitPrompt(id, "CP6-NEXT", true, 180*time.Second)
	if len(got) != 1 || got[0].Stop == "cancelled" || got[0].Stop == "" {
		t.Errorf("the next mail lands and its turn ends without being cancelled: %+v", got)
	}
}

// ---- CP-7: compact, change model and an auto-compact number are refused ----

func TestP62bCP7Refusals(t *testing.T) {
	r := newP62bRoom(t)
	r.f.waitFor(46*time.Second, func() bool { _, ok := r.adapters()["copilot-acp"]; return ok }, "P62B_PRODUCT_FAILURE: the copilot-acp adapter in the report")
	res := r.f.do(http.MethodPost, "/v1/workers", r.owner, map[string]any{"kind": "create", "idempotency_key": "p62b-cp7-create", "args": map[string]any{
		"host": r.hostID, "template": "copilot-worker", "folder": r.work, "model": "auto", "effort": nil, "display_name": "cp7-worker", "description": "", "autocompact": 150000}})
	refused := !strings.HasPrefix(fmt.Sprint(res.Status), "2") && strings.Contains(string(res.Body), p62bAutocompactText)
	if !refused {
		var c struct {
			MemberID string `json:"member_id"`
			Command  p62Cmd `json:"command"`
		}
		res.decode(t, &c)
		if cmd := r.waitCmd(c.MemberID, c.Command.CommandID, 90*time.Second); cmd.State == "refused" && cmd.text() == p62bAutocompactText {
			refused = true
		}
	}
	if !refused {
		t.Errorf("create with an auto-compact number is refused with %q: %d %s", p62bAutocompactText, res.Status, res.Body)
	}
	m, _ := r.createCP("cp7-auto")
	if c := r.run(m, "compact", nil, 60*time.Second); c.State != "refused" || c.text() != p62bCompactText {
		t.Errorf("compact is refused with %q: %+v", p62bCompactText, c)
	}
	// A request for the model the worker already has is a no-op the host answers
	// done for every adapter; a refusal needs an actual change.
	if c := r.run(m, "change_model", map[string]any{"model": "p62b-other-model", "effort": nil}, 60*time.Second); c.State != "refused" || c.text() != p62bChangeModelText {
		t.Errorf("change_model is refused with %q: %+v", p62bChangeModelText, c)
	}
	if c := r.run(m, "change_autocompact", map[string]any{"autocompact": 150000}, 60*time.Second); c.State != "refused" || c.text() != p62bAutocompactText {
		t.Errorf("change_autocompact 150000 is refused with %q: %+v", p62bAutocompactText, c)
	}
}

// ---- CP-8: remove keeps only -----------------------------------------------

func TestP62bCP8Remove(t *testing.T) {
	r := newP62bRoom(t)
	m, id := r.createCP("cp8-keep")
	if c := r.run(m, "remove", map[string]any{"conversation": "keep"}, 120*time.Second); c.State != "done" {
		t.Fatalf("remove keep: %+v", c)
	}
	var member any
	_ = json.Unmarshal([]byte(r.memberDoc(m)), &member)
	if got, _ := p62bFind(member, "membership"); got != "dismissed" {
		t.Errorf("the member is dismissed after remove keep: membership = %v", got)
	}
	probe := r.acpStart(r.work)
	if !probe.has(r.work, id) {
		t.Errorf("the kept conversation %s is still in session/list for %s", id, r.work)
	}
	probe.close()
	for option, want := range map[string]string{"archive": p62bArchiveText, "delete": p62bDeleteText} {
		other, _ := r.createCP("cp8-" + option)
		if c := r.run(other, "remove", map[string]any{"conversation": option}, 60*time.Second); c.State != "refused" || c.text() != want {
			t.Errorf("remove %s is refused with %q: %+v", option, want, c)
		}
	}
}

// ---- CP-9: the tool server answers only with the bearer token ---------------

func TestP62bCP9ToolServerNeedsToken(t *testing.T) {
	r := newP62bRoom(t)
	m, _ := r.createCP("cp9-worker")
	var pid string
	r.f.waitFor(30*time.Second, func() bool {
		for _, l := range p62Processes(r.f.root, "connector", "copilot", "mcp", "--managed") {
			pid, _, _ = strings.Cut(l, " ")
			return true
		}
		return false
	}, "the worker's tool-server child")
	env := p62Environ(pid)
	token := env["TEAMUP_MANAGED_HTTP_TOKEN"]
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(token) {
		t.Fatalf("the child's token is 64 lowercase hex characters, got %q", token)
	}
	out, _ := exec.Command("ss", "-ltnpH").Output()
	addr := ""
	for _, l := range strings.Split(string(out), "\n") {
		if strings.Contains(l, fmt.Sprintf("pid=%s,", pid)) {
			if f := strings.Fields(l); len(f) >= 4 {
				addr = f[3]
			}
		}
	}
	if !strings.HasPrefix(addr, "127.0.0.1:") {
		t.Fatalf("the child listens on 127.0.0.1, got %q", addr)
	}
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"cp9","version":"1"}}}`
	post := func(auth string) int {
		req, _ := http.NewRequest(http.MethodPost, "http://"+addr+"/mcp", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", addr, err)
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.StatusCode
	}
	if got := post(""); got != http.StatusNotFound {
		t.Errorf("a request without the token gets 404, got %d", got)
	}
	if got := post("Bearer " + strings.Repeat("0", 64)); got != http.StatusNotFound {
		t.Errorf("a request with a wrong token gets 404, got %d", got)
	}
	if got := post("Bearer " + token); got == http.StatusNotFound {
		t.Errorf("a request with the token is served, got %d", got)
	}
	// The worker's own tools work: a landing is Seen (CP-4's oracle).
	msg := r.post(m, "(CP9-MAIL) Do nothing and end your turn.")
	r.waitSeen(msg, m, 180*time.Second)
}

// ---- CP-10/11/12: recovery after a kill ------------------------------------

func p62bRecover(t *testing.T, target string) {
	r := newP62bRoom(t)
	m, id := r.createCP("cp-" + target)
	before := r.workerStarts()
	switch target {
	case "host":
		killPIDs(parsePIDs(p62Processes(r.f.root, "teamup-session-manager"))...)
	case "copilot":
		pid := r.childOfLastStart()
		if pid == 0 {
			t.Fatalf("fixture precondition: the worker's Copilot process in the ACP record")
		}
		// The process the wrapper started is Copilot's launcher; the engine that
		// holds the ACP stream is below it. Kill the whole subtree, engine first.
		victims := append(procDescendants(pid), pid)
		for _, v := range victims {
			raw, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", v))
			t.Logf("CP-11 kills pid %d: %.80s", v, strings.ReplaceAll(string(raw), "\x00", " "))
		}
		killPIDs(victims...)
	case "child":
		pids := parsePIDs(p62Processes(r.f.root, "connector", "copilot", "mcp", "--managed"))
		if len(pids) == 0 {
			t.Fatalf("fixture precondition: the worker's tool-server child")
		}
		killPIDs(pids...)
	}
	// Within P6's recovery bound the worker is running · idle on the same
	// conversation: Copilot is relaunched for the worker (ACP record).
	r.f.waitFor(180*time.Second, func() bool { return r.workerStarts() > before }, "the worker's Copilot is relaunched after the "+target+" kill (ACP record)")
	r.waitIdle(m, 180*time.Second)
	if got := r.conversation(m); got != id {
		t.Errorf("after the %s kill the worker is on %s, was %s", target, got, id)
	}
	next := r.post(m, "(CPK-NEXT) Do nothing and end your turn.")
	r.waitSeen(next, m, 180*time.Second)
	got := r.waitPrompt(id, "CPK-NEXT", true, 180*time.Second)
	if len(got) != 1 || got[0].Stop == "cancelled" || got[0].Stop == "" {
		t.Errorf("the next mail lands after recovery: %+v", got)
	}
}

func TestP62bCP10HostKillRecovers(t *testing.T)    { p62bRecover(t, "host") }
func TestP62bCP11CopilotKillRecovers(t *testing.T) { p62bRecover(t, "copilot") }
func TestP62bCP12ChildKillRecovers(t *testing.T)   { p62bRecover(t, "child") }

// ---- CP-13: a deleted conversation needs you --------------------------------

func TestP62bCP13ConversationLost(t *testing.T) {
	r := newP62bRoom(t)
	m, id := r.createCP("cp13-worker")
	r.run(m, "stop", nil, 60*time.Second)
	r.f.waitFor(30*time.Second, func() bool { s, _, _ := r.worker(m); return s == "stopped" }, "worker stopped")
	if err := os.RemoveAll(r.stateDir(id)); err != nil {
		t.Fatalf("fixture precondition: remove the owned conversation's state: %v", err)
	}
	r.run(m, "start", nil, 90*time.Second)
	r.f.waitFor(90*time.Second, func() bool { st, _, _ := r.worker(m); return st == "needs_you" }, "worker needs_you")
	if !strings.Contains(r.memberDoc(m), p62bGoneText) {
		t.Errorf("needs_you carries the can't-be-opened text: %s", r.memberDoc(m))
	}
}

// ---- CP-14: no sign-in ------------------------------------------------------

func TestP62bCP14NoSignIn(t *testing.T) {
	r := newP62bRoom(t)
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Fatalf("fixture precondition: bubblewrap for the credential-free home: %v", err)
	}
	m, _ := r.createCP("cp14-worker")
	r.run(m, "stop", nil, 60*time.Second)
	r.f.waitFor(30*time.Second, func() bool { s, _, _ := r.worker(m); return s == "stopped" }, "worker stopped")
	if err := os.MkdirAll(filepath.Join(r.wrapDir, "emptyhome"), 0o700); err != nil {
		t.Fatal(err)
	}
	flag := filepath.Join(r.wrapDir, "noauth")
	if err := os.WriteFile(flag, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(flag) })
	// Precondition, recorded: a credential-free Copilot refuses session/new.
	probe := exec.Command(filepath.Join(r.wrapDir, "real.sh"), p62bLaunch...)
	probe.Dir = r.work
	probe.Env = r.f.env
	in, _ := probe.StdinPipe()
	out, _ := probe.StdoutPipe()
	if err := probe.Start(); err != nil {
		t.Fatalf("fixture precondition: start the credential-free copilot: %v", err)
	}
	reader := bufio.NewReaderSize(out, 1<<20)
	ask := func(id int, method string, params any) string {
		raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
		_, _ = in.Write(append(raw, '\n'))
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return "closed"
			}
			if strings.Contains(line, fmt.Sprintf(`"id":%d,`, id)) || strings.Contains(line, fmt.Sprintf(`"id":%d}`, id)) {
				return line
			}
		}
	}
	ask(1, "initialize", map[string]any{"protocolVersion": 1, "clientCapabilities": map[string]any{}})
	got := ask(2, "session/new", map[string]any{"cwd": r.work, "mcpServers": []any{}})
	_ = in.Close()
	_ = probe.Wait()
	t.Logf("CP-14 precondition: credential-free session/new = %s", strings.TrimSpace(got))
	if !strings.Contains(got, "Authentication required") {
		t.Fatalf("fixture precondition: the credential-free Copilot answers Authentication required, got %s", got)
	}
	r.run(m, "start", nil, 90*time.Second)
	r.f.waitFor(90*time.Second, func() bool { st, _, _ := r.worker(m); return st == "needs_you" }, "worker needs_you")
	if !strings.Contains(r.memberDoc(m), p62bSignInText) {
		t.Errorf("needs_you carries the sign-in text: %s", r.memberDoc(m))
	}
}

// ---- CP-15: template rules --------------------------------------------------

func TestP62bCP15TemplateRules(t *testing.T) {
	r := newP62bRoom(t)
	hostLog := filepath.Join(r.f.project, ".teamup", "logs", "plugins", "teamup.session-manager.stderr.log")
	readLog := func() string { raw, _ := os.ReadFile(hostLog); return string(raw) }
	config := func() (revision string, templates []byte) {
		var doc map[string]any
		r.f.do(http.MethodGet, "/v1/config", r.owner, nil).decode(t, &doc)
		rev, _ := doc["revision"].(string)
		tpl, _ := p62bFind(doc, "templates")
		raw, _ := json.Marshal(tpl)
		return rev, raw
	}
	// Sandbox arm (Alice, dev-notes fa0da5b, reading 1): the room refuses at
	// once, 422 config_invalid with the schema's exact text, and writes nothing.
	revBefore, templatesBefore := config()
	put := r.f.do(http.MethodPut, "/v1/config/templates", r.owner, map[string]any{"expected_revision": revBefore, "values": map[string]any{
		"copilot-bad": map[string]any{"adapter": "copilot-acp", "sandbox": "workspace-write"}}})
	wantProblem := "templates.json: /copilot-bad/sandbox: value must be 'danger-full-access'"
	if put.Status != http.StatusUnprocessableEntity || !strings.Contains(string(put.Body), `"config_invalid"`) || !strings.Contains(string(put.Body), wantProblem) {
		t.Errorf("sandbox: the room answers 422 config_invalid with %q, got %d %s", wantProblem, put.Status, put.Body)
	}
	if revAfter, templatesAfter := config(); revAfter != revBefore || string(templatesAfter) != string(templatesBefore) {
		t.Errorf("sandbox: nothing is written: revision %s -> %s, templates changed = %v", revBefore, revAfter, string(templatesAfter) != string(templatesBefore))
	}
	// base_instructions arm (O-18's shape): the room accepts the section, the host
	// refuses it when it applies it, keeps its previous config and keeps heartbeating.
	const want = "Copilot doesn't take base_instructions"
	{
		rev, _ := config()
		put := r.f.do(http.MethodPut, "/v1/config/templates", r.owner, map[string]any{"expected_revision": rev, "values": map[string]any{
			"copilot-bad": map[string]any{"adapter": "copilot-acp", "sandbox": "danger-full-access", "base_instructions": "be brief"}}})
		if put.Status != http.StatusOK {
			t.Fatalf("base_instructions: the room accepts the section: %d %s", put.Status, put.Body)
		}
		line := "Host configuration refresh failed: " + want
		r.f.waitFor(32*time.Second, func() bool { return strings.Contains(readLog(), line) }, "the host log line "+line)
		var hosts struct {
			Hosts []struct {
				HostID string          `json:"host_id"`
				Report json.RawMessage `json:"report"`
			} `json:"hosts"`
		}
		res := r.f.do(http.MethodGet, "/v1/hosts", r.owner, nil)
		if res.Status != http.StatusOK || json.Unmarshal(res.Body, &hosts) != nil || len(hosts.Hosts) != 1 || string(hosts.Hosts[0].Report) == "null" {
			t.Errorf("base_instructions: the host stays connected with its report: %d %s", res.Status, res.Body)
		}
		if at, ok := r.hostRenewedAt(); !ok || time.Since(time.UnixMicro(at)) > 32*time.Second {
			t.Errorf("base_instructions: the host keeps heartbeating (last renewal %d, ok=%v)", at, ok)
		}
	}
	lastWant := want
	// A host started with the refused config exits with the same text.
	mark := len(readLog())
	killedAt := time.Now()
	pids := parsePIDs(p62Processes(r.f.root, "teamup-session-manager"))
	if len(pids) == 0 {
		t.Fatalf("fixture precondition: find the session-manager process under %s", r.f.root)
	}
	killPIDs(pids...)
	r.f.waitFor(60*time.Second, func() bool {
		l := readLog()
		return len(l) > mark && strings.Contains(l[mark:], "service stopped: "+lastWant)
	}, "the restarted host's output carries 'service stopped: "+lastWant+"'")
	var started, exited time.Time
	r.f.waitFor(30*time.Second, func() bool {
		out, _, code := r.f.run("plugin", "status", sessionManagerID, "--json")
		var doc any
		if code != 0 || json.Unmarshal([]byte(out), &doc) != nil {
			return false
		}
		if lf, _ := p62bFind(doc, "last_failure"); lf != "process_exit_unsuccessful" {
			return false
		}
		ss, _ := p62bFind(doc, "runtime_started_at")
		es, _ := p62bFind(doc, "runtime_exited_at")
		var err1, err2 error
		started, err1 = time.Parse(time.RFC3339Nano, fmt.Sprint(ss))
		exited, err2 = time.Parse(time.RFC3339Nano, fmt.Sprint(es))
		return err1 == nil && err2 == nil && started.After(killedAt)
	}, "the plugin status shows last_failure process_exit_unsuccessful with the restarted host's start and exit")
	if d := exited.Sub(started); d < 0 || d > 10*time.Second {
		t.Errorf("P62B_PRODUCT_FAILURE: the restarted host ran from %s to %s (%s), want an exit within 10 s of its own start", started.Format(time.RFC3339Nano), exited.Format(time.RFC3339Nano), d)
	}
}

func p62bFind(v any, key string) (any, bool) {
	switch x := v.(type) {
	case map[string]any:
		if got, ok := x[key]; ok {
			return got, true
		}
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if got, ok := p62bFind(x[k], key); ok {
				return got, true
			}
		}
	case []any:
		for _, c := range x {
			if got, ok := p62bFind(c, key); ok {
				return got, true
			}
		}
	}
	return nil, false
}

// ---- CP-16: a conversation made after the host started is a candidate -------

func TestP62bCP16CandidateAppears(t *testing.T) {
	r := newP62bRoom(t)
	r.f.waitFor(46*time.Second, func() bool { _, ok := r.adapters()["copilot-acp"]; return ok }, "P62B_PRODUCT_FAILURE: the copilot-acp adapter in the report")
	id := r.nativeConversation(r.f.project)
	// Within one heartbeat interval (30 s) plus 16 s; throughout the window the
	// host's heartbeat keeps its interval (P6-3 O-12's method).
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
			t.Fatalf("P62B_PRODUCT_FAILURE: heartbeat stalled: last_renewed_at_us is %s old (limit %s) %s into the window", age, heartbeat+2*time.Second, time.Since(began))
		}
		seen := false
		for _, c := range r.adapters()["copilot-acp"].Candidates {
			if c.Conversation == id {
				seen = true
			}
		}
		if seen && time.Since(began) >= 35*time.Second {
			break
		}
		if time.Since(began) > 46*time.Second {
			t.Fatalf("timed out waiting for the conversation in the Copilot adapter's candidates (seen=%v)", seen)
		}
		time.Sleep(time.Second)
	}
	if last <= first {
		t.Fatalf("P62B_PRODUCT_FAILURE: heartbeat never advanced in %s: last_renewed_at_us %d -> %d", time.Since(began), first, last)
	}
	t.Logf("CP-16 heartbeat evidence: last_renewed_at_us advanced %d -> %d over %s", first, last, time.Since(began).Round(time.Second))
}

// ---- harness self-check -----------------------------------------------------

// The pieces the cases stand on, proved against the owner's real Copilot with
// no Teamup product code: the ACP probe, the recording wrapper and its prompt
// parser (stopReason from the record, not from a reply), the state-directory
// cleanup, and the credential-free sandbox of CP-14. It passes at the base and
// stays as a guard. One short model turn, deleted at the end.
func TestP62bHarnessSelfCheck(t *testing.T) {
	r := newP62bRoom(t)
	id := r.nativeConversation(r.work)
	probe := r.acpStart(r.work)
	if !probe.has(r.work, id) {
		t.Errorf("a fresh copilot --acp's session/list for %s contains the native conversation %s", r.work, id)
	}
	probe.close()
	// A turn through the recording wrapper: the record carries the prompt and its stopReason.
	wrapped := r.acpStartBin(filepath.Join(r.wrapDir, "copilot"), r.work)
	if _, errText := wrapped.call("session/load", map[string]any{"cwd": r.work, "sessionId": id, "mcpServers": []any{}}, 60*time.Second); errText != "" {
		t.Fatalf("session/load through the wrapper: %s", errText)
	}
	if _, errText := wrapped.call("session/prompt", map[string]any{"sessionId": id, "prompt": []map[string]any{{"type": "text", "text": "(CP-SELF) Do nothing and end your turn."}}}, 180*time.Second); errText != "" {
		t.Fatalf("session/prompt through the wrapper: %s", errText)
	}
	wrapped.close()
	got := r.promptWith(id, "CP-SELF")
	if len(got) != 1 || !got[0].Response || got[0].Stop != "end_turn" {
		t.Errorf("the record holds one CP-SELF prompt with stopReason end_turn, got %+v", got)
	}
	if r.workerStarts() < 1 {
		t.Errorf("the record has the wrapper's start in %s", r.work)
	}
	// Credential-free: the sandboxed Copilot refuses session/new.
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Fatalf("fixture precondition: bubblewrap: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(r.wrapDir, "emptyhome"), 0o700); err != nil {
		t.Fatal(err)
	}
	flag := filepath.Join(r.wrapDir, "noauth")
	if err := os.WriteFile(flag, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(flag) })
	noauth := r.acpStartBin(filepath.Join(r.wrapDir, "real.sh"), r.work)
	if _, errText := noauth.call("session/new", map[string]any{"cwd": r.work, "mcpServers": []any{}}, 60*time.Second); !strings.Contains(errText, "Authentication required") {
		t.Errorf("the credential-free sandbox refuses session/new with Authentication required, got %q", errText)
	}
	noauth.close()
}
