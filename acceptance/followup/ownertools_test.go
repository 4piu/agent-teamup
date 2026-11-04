//go:build acceptance && p62a

package followup

// OWNERTOOLS A-1 to A-3 (spec implementation/2026-11-04-ownertools-managed-
// workers-use-person-tools-contract-claude.md; B-1 to B-3). The real
// session-manager host in a scratch room starts a worker; the launch line the
// host produced (recorded by the fake Claude, or by the observing Codex
// wrapper) is then replayed on the owner's own signed-in app in a scratch folder
// to read which MCP servers load. No model turn for Claude; Codex creates one
// thread (its onboarding turn is the host's own). Server commands are replaced
// by recording scripts, so nothing joins a room.

import (
	"bufio"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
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

func uuidV4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// otRecorders writes two recording stand-ins for a Teamup connector and returns
// their paths and the spawn log. A spawn appends "<label> <args>".
func otRecorders(t *testing.T, dir string) (managed, person, spawnLog string) {
	t.Helper()
	spawnLog = filepath.Join(dir, "spawns.log")
	for label, p := range map[string]*string{"managed": &managed, "person": &person} {
		*p = filepath.Join(dir, "fake-"+label)
		body := fmt.Sprintf("#!/bin/sh\necho \"%s $*\" >> %s\nexec sleep 25\n", label, spawnLog)
		if err := os.WriteFile(*p, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return
}

func otSpawns(spawnLog string) (managed, person int) {
	data, _ := os.ReadFile(spawnLog)
	for _, line := range strings.Split(string(data), "\n") {
		switch {
		case strings.HasPrefix(line, "managed "):
			managed++
		case strings.HasPrefix(line, "person "):
			person++
		}
	}
	return
}

// otFolder is a scratch folder holding Teamup's person-side connector config for
// Claude (.mcp.json, approved in .claude/settings.local.json) and Codex
// (.codex/config.toml's marked block), each pointing at the person recorder.
func otFolder(t *testing.T, folder, person string) string {
	t.Helper()
	for _, d := range []string{filepath.Join(folder, ".claude"), filepath.Join(folder, ".codex")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		".mcp.json":                   fmt.Sprintf(`{"mcpServers":{"teamup":{"type":"stdio","command":%q,"args":["connector","claude","mcp"],"env":{"TEAMUP_CLAUDE_CONNECTOR":"byoc-v1","TEAMUP_EXPECTED_ROOM_ID":"prj_00000000000000000000000000"}}}}`, person),
		".claude/settings.local.json": `{"enabledMcpjsonServers":["teamup"]}`,
		".codex/config.toml":          fmt.Sprintf("# BEGIN TEAMUP CODEX CONNECTOR v1\n[mcp_servers.teamup]\ncommand = %q\nargs = [\"connector\", \"codex\", \"mcp\"]\ncwd = %q\n# END TEAMUP CODEX CONNECTOR v1\n", person, folder),
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(folder, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return folder
}

type otServer struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Scope  string `json:"scope"`
	Config struct {
		Command string `json:"command"`
	} `json:"config"`
}

// otClaudeStatus starts the owner's Claude with the recorded managed line in
// folder, asks for its MCP status (a control request, no model turn) and stops it.
func otClaudeStatus(t *testing.T, args []string, folder string) []otServer {
	t.Helper()
	line := append([]string(nil), args...)
	for i, a := range line {
		if (a == "--session-id" || a == "--resume") && i+1 < len(line) {
			line[i+1] = uuidV4()
			line[i] = "--session-id"
		}
	}
	cmd := exec.Command("claude", line...)
	cmd.Dir = folder
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "TEAMUP_") || strings.HasPrefix(kv, "CLAUDE_CODE_") || strings.HasPrefix(kv, "OPENCODE") {
			continue
		}
		cmd.Env = append(cmd.Env, kv)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatalf("fixture precondition: start the owner's claude: %v", err)
	}
	defer func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); _ = cmd.Wait() }()
	time.Sleep(8 * time.Second)
	_, _ = fmt.Fprintln(in, `{"type":"control_request","request_id":"ot1","request":{"subtype":"mcp_status"}}`)
	found := make(chan []otServer, 1)
	go func() {
		sc := bufio.NewScanner(out)
		sc.Buffer(make([]byte, 1<<20), 16<<20)
		for sc.Scan() {
			var d struct {
				Type     string `json:"type"`
				Response struct {
					Response struct {
						Servers []otServer `json:"mcpServers"`
					} `json:"response"`
				} `json:"response"`
			}
			if json.Unmarshal(sc.Bytes(), &d) == nil && d.Type == "control_response" {
				found <- d.Response.Response.Servers
				return
			}
		}
		found <- nil
	}()
	select {
	case s := <-found:
		if s == nil {
			t.Fatalf("fixture precondition: claude answered no mcp_status")
		}
		time.Sleep(6 * time.Second) // let the servers it was told to start run
		return s
	case <-time.After(40 * time.Second):
		t.Fatalf("fixture precondition: no mcp_status within 40 s")
	}
	return nil
}

func otNames(servers []otServer) []string {
	var names []string
	for _, s := range servers {
		names = append(names, s.Name)
	}
	sort.Strings(names)
	return names
}

// otClaudeList is the names `claude mcp list` shows the person in folder.
func otClaudeList(t *testing.T, folder string) []string {
	t.Helper()
	cmd := exec.Command("claude", "mcp", "list")
	cmd.Dir = folder
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "TEAMUP_") || strings.HasPrefix(kv, "CLAUDE_CODE_") {
			continue
		}
		cmd.Env = append(cmd.Env, kv)
	}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("fixture precondition: claude mcp list: %v", err)
	}
	var names []string
	for _, line := range strings.Split(string(out), "\n") {
		if i := strings.Index(line, ": "); i > 0 && strings.Contains(line, " - ") {
			names = append(names, line[:i])
		}
	}
	return names
}

func (r *p62Room) createClaudeIn(name, folder string) string {
	r.f.t.Helper()
	res := r.f.do(http.MethodPost, "/v1/workers", r.owner, map[string]any{"kind": "create", "idempotency_key": "ot-c-" + name, "args": map[string]any{
		"host": r.hostID, "template": "claude-worker", "folder": folder, "model": "sonnet", "effort": "medium",
		"display_name": name, "description": "", "autocompact": "auto"}})
	if res.Status != http.StatusCreated {
		r.f.t.Fatalf("create %s = %d %s, want 201", name, res.Status, res.Body)
	}
	var c struct {
		MemberID string `json:"member_id"`
		Command  p62Cmd `json:"command"`
	}
	res.decode(r.f.t, &c)
	if cmd := r.waitCmd(c.MemberID, c.Command.CommandID, 60*time.Second); cmd.State != "done" {
		r.f.t.Fatalf("create %s ends done: %+v", name, cmd)
	}
	return c.MemberID
}

// claudeLaunchFor is the managed launch the fake Claude recorded for member.
func (r *p62Room) claudeLaunchFor(member string) []string {
	r.f.t.Helper()
	files, _ := filepath.Glob(filepath.Join(r.claudeDir, "records", "launch-*.json"))
	sort.Strings(files)
	for _, file := range files {
		data, _ := os.ReadFile(file)
		var l struct {
			Args []string          `json:"args"`
			Env  map[string]string `json:"env"`
		}
		if json.Unmarshal(data, &l) == nil && l.Env["TEAMUP_MANAGED_MEMBER"] == member {
			return l.Args
		}
	}
	r.f.t.Fatalf("fixture precondition: no managed launch recorded for %s", member)
	return nil
}

func otMCPConfig(t *testing.T, args []string) (servers map[string]map[string]any, index int) {
	t.Helper()
	for i, a := range args {
		if a == "--mcp-config" && i+1 < len(args) {
			var doc struct {
				Servers map[string]map[string]any `json:"mcpServers"`
			}
			if err := json.Unmarshal([]byte(args[i+1]), &doc); err != nil {
				t.Fatalf("--mcp-config is not JSON: %v", err)
			}
			return doc.Servers, i + 1
		}
	}
	t.Fatalf("the managed line has no --mcp-config: %q", args)
	return nil, 0
}

// otWithServer rewrites the managed line so the connector server is named name
// and runs command (a recorder), keeping everything else.
func otWithServer(t *testing.T, args []string, name, command string) []string {
	t.Helper()
	servers, idx := otMCPConfig(t, args)
	managed, ok := servers["teamup"]
	if !ok {
		t.Fatalf("the managed --mcp-config has no server named exactly teamup: %v", servers)
	}
	managed["command"] = command
	raw, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{name: managed}})
	out := append([]string(nil), args...)
	out[idx] = string(raw)
	return out
}

// A-1 (B-1, B-2): the managed Claude line carries no --strict-mcp-config, names
// its one connector exactly teamup, and the person's own servers load beside it.
func TestOwnertoolsA1ClaudeLoadsPersonTools(t *testing.T) {
	r := newP62Room(t)
	folder := r.f.project // the person's project folder: where a managed worker runs
	member := r.createClaudeIn("ot-a1", folder)
	args := r.claudeLaunchFor(member)
	for _, a := range args {
		if a == "--strict-mcp-config" {
			t.Errorf("the managed Claude line still carries --strict-mcp-config: %q", args)
		}
	}
	servers, _ := otMCPConfig(t, args)
	if _, ok := servers["teamup"]; !ok || len(servers) != 1 {
		t.Errorf("--mcp-config holds exactly one server, named teamup: %v", servers)
	}
	status := otClaudeStatus(t, args, folder)
	names := otNames(status)
	teamup := 0
	for _, n := range names {
		if n == "teamup" {
			teamup++
		}
	}
	if teamup != 1 {
		t.Errorf("exactly one teamup server in the managed worker's list, got %d: %v", teamup, names)
	}
	want := otClaudeList(t, folder)
	if len(want) == 0 {
		t.Fatalf("fixture precondition: the person has no MCP server of their own on this machine (claude mcp list is empty)")
	}
	have := map[string]bool{}
	for _, n := range names {
		have[n] = true
	}
	for _, n := range want {
		if n != "teamup" && !have[n] {
			t.Errorf("the person's own server %q (claude mcp list) is missing from the managed worker's servers: %v", n, names)
		}
	}
	t.Logf("managed worker servers: %v; person's own (claude mcp list): %v", names, want)
}

// A-2, Claude arm (B-2): in a folder holding the project's person-side
// .mcp.json (approved), only the managed teamup command runs. The control names
// the managed server otherwise: then the person-side one runs, which shows the
// folder is live.
func TestOwnertoolsA2ClaudeShadowsProjectConnector(t *testing.T) {
	r := newP62Room(t)
	dir := filepath.Join(r.f.root, "a2")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	managed, person, spawnLog := otRecorders(t, dir)
	folder := otFolder(t, r.f.project, person)
	member := r.createClaudeIn("ot-a2", folder)
	args := r.claudeLaunchFor(member)

	otClaudeStatus(t, otWithServer(t, args, "teamup", managed), folder)
	m, p := otSpawns(spawnLog)
	if m < 1 || p != 0 {
		t.Errorf("managed Claude line: %d managed spawns (want at least 1) and %d person-side spawns (want 0)", m, p)
	}
	_ = os.Remove(spawnLog)
	// the control drops --strict-mcp-config itself, so it shows the folder's project server is live
	var loose []string
	for _, a := range otWithServer(t, args, "teamup-managed", managed) {
		if a != "--strict-mcp-config" {
			loose = append(loose, a)
		}
	}
	otClaudeStatus(t, loose, folder)
	if _, p = otSpawns(spawnLog); p < 1 {
		t.Errorf("control (the managed server named otherwise): the person-side connector should run, it ran %d times; the folder does not exercise the shadowing", p)
	}
}

// A-2, Codex arm (B-2): the managed Codex launch's config override replaces the
// project's person-side [mcp_servers.teamup] block in a trusted folder; only the
// managed command runs. The control omits the override: the project block runs.
func TestOwnertoolsA2CodexShadowsProjectConnector(t *testing.T) {
	var r *p62Room
	p62RoomHook = func(f *fixture, room *p62Room, section, templates map[string]any) {
		for _, name := range []string{"gate-on", "observe-only"} { // relay and record every frame, withhold none
			if err := os.WriteFile(filepath.Join(room.wrapper, name), []byte("1"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	defer func() { p62RoomHook = nil }()
	r = newP62Room(t)
	r.createCodex("ot-a2-codex", "auto")
	data, _ := os.ReadFile(filepath.Join(r.wrapper, "gate-record.jsonl"))
	var override map[string]any
	for _, line := range strings.Split(string(data), "\n") {
		var rec struct {
			Event string          `json:"event"`
			Frame json.RawMessage `json:"frame"`
		}
		if json.Unmarshal([]byte(line), &rec) != nil || rec.Event != "native_request" {
			continue
		}
		var req struct {
			Method string `json:"method"`
			Params struct {
				Config map[string]any `json:"config"`
			} `json:"params"`
		}
		if json.Unmarshal(rec.Frame, &req) == nil && (req.Method == "thread/start" || req.Method == "thread/resume") && req.Params.Config != nil {
			override = req.Params.Config
		}
	}
	if override == nil {
		t.Fatalf("fixture precondition: the host's thread/start carried no config (gate record %d bytes)", len(data))
	}
	servers, _ := override["mcp_servers"].(map[string]any)
	if _, ok := servers["teamup"].(map[string]any); !ok || len(servers) != 1 {
		t.Fatalf("the host's override holds exactly one server named teamup: %v", servers)
	}

	dir := filepath.Join(r.f.root, "a2codex")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	managed, person, spawnLog := otRecorders(t, dir)
	folder := otFolder(t, filepath.Join(dir, "project"), person)
	home := filepath.Join(dir, "codexhome")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	trust := fmt.Sprintf("[projects.%q]\ntrust_level = \"trusted\"\n", folder)
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(trust), 0o600); err != nil {
		t.Fatal(err)
	}
	startThread := func(config map[string]any) {
		cmd := exec.Command("codex", "app-server")
		cmd.Dir = folder
		for _, kv := range os.Environ() {
			if !strings.HasPrefix(kv, "CODEX_HOME=") && !strings.HasPrefix(kv, "TEAMUP_") {
				cmd.Env = append(cmd.Env, kv)
			}
		}
		cmd.Env = append(cmd.Env, "CODEX_HOME="+home)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		in, _ := cmd.StdinPipe()
		cmd.Stdout, cmd.Stderr = nil, nil
		if err := cmd.Start(); err != nil {
			t.Fatalf("fixture precondition: start the owner's codex: %v", err)
		}
		defer func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); _ = cmd.Wait() }()
		send := func(v any) { b, _ := json.Marshal(v); _, _ = fmt.Fprintln(in, string(b)) }
		send(map[string]any{"id": 1, "method": "initialize", "params": map[string]any{"clientInfo": map[string]any{"name": "ownertools", "version": "1"}}})
		time.Sleep(2 * time.Second)
		send(map[string]any{"method": "initialized"})
		params := map[string]any{"cwd": folder}
		if config != nil {
			params["config"] = config
		}
		send(map[string]any{"id": 2, "method": "thread/start", "params": params})
		time.Sleep(10 * time.Second)
	}
	// the host's override, with its connector command swapped for the recorder
	servers["teamup"].(map[string]any)["command"] = managed
	startThread(override)
	m, p := otSpawns(spawnLog)
	if m < 1 || p != 0 {
		t.Errorf("managed Codex override: %d managed spawns (want at least 1) and %d person-side spawns (want 0)", m, p)
	}
	_ = os.Remove(spawnLog)
	startThread(nil)
	if _, p = otSpawns(spawnLog); p < 1 {
		t.Errorf("control (no override): the project's person-side block should run in the trusted folder, it ran %d times", p)
	}
}

// A-3 (B-3): a managed Copilot worker is created without --disable-builtin-mcps,
// joins, and one message lands.
func TestOwnertoolsA3CopilotCreateAndMessage(t *testing.T) {
	r := newP62bRoom(t)
	m, id := r.createCP("ot-a3")
	var started []string
	for _, line := range p62Processes(r.f.root, "--acp") {
		started = append(started, line)
	}
	if len(started) == 0 {
		t.Fatalf("fixture precondition: no Copilot --acp process of this room is running")
	}
	for _, line := range started {
		if strings.Contains(line, "--disable-builtin-mcps") {
			t.Errorf("the managed Copilot still launches with --disable-builtin-mcps: %s", line)
		}
		if !regexp.MustCompile(`--allow-all`).MatchString(line) {
			t.Errorf("the managed Copilot line lost --allow-all: %s", line)
		}
	}
	msg := r.post(m, "(OT-A3-MAIL) Do nothing and end your turn.")
	r.waitSeen(msg, m, 120*time.Second)
	got := r.waitPrompt(id, "OT-A3-MAIL", true, 240*time.Second)
	if len(got) != 1 {
		t.Errorf("one landing: the host sent %d prompts holding OT-A3-MAIL", len(got))
	}
	r.waitIdle(m, 60*time.Second)
}
