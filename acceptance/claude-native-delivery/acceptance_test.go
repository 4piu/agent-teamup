//go:build acceptance

// Package claude-native-delivery tests the person-run Antigravity connector through real
// processes and a fresh room. It never starts agy or spends a model turn.
package claudenativedelivery

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/testenv"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMain(m *testing.M) {
	testenv.ScrubHostHarness()
	os.Exit(m.Run())
}

const conversation = "34800000-1234-4234-8234-123456789abc"
const idleNote = "Antigravity reads new Teamup messages while it works. While Antigravity is idle, they wait until you send it a message."

type room struct {
	t                   *testing.T
	root, project, core string
	env                 []string
}

func cleanEnv() []string {
	var env []string
	for _, v := range os.Environ() {
		k, _, _ := strings.Cut(v, "=")
		if !strings.HasPrefix(k, "TEAMUP_") && !strings.HasPrefix(k, "XDG_") && !strings.HasPrefix(k, "CLAUDE_") && !strings.HasPrefix(k, "CODEX_") && k != "TMUX" && k != "TMUX_PANE" && k != "HOME" {
			env = append(env, v)
		}
	}
	return env
}
func newRoom(t *testing.T) *room {
	t.Helper()
	core := os.Getenv("CLAUDE_NATIVE_DELIVERY_CORE")
	if !filepath.IsAbs(core) {
		t.Fatal("CLAUDE_NATIVE_DELIVERY_CORE must name the exact absolute core build")
	}
	root, err := os.MkdirTemp(os.Getenv("CLAUDE_NATIVE_DELIVERY_ROOMS"), "a348-")
	if err != nil {
		t.Fatal(err)
	}
	r := &room{t: t, root: root, project: filepath.Join(root, "project"), core: core}
	for _, n := range []string{"project", "home", "run", "tmp"} {
		if err := os.Mkdir(filepath.Join(root, n), 0700); err != nil {
			t.Fatal(err)
		}
	}
	r.env = append(cleanEnv(), "HOME="+filepath.Join(root, "home"), "TMPDIR="+filepath.Join(root, "tmp"), "XDG_CONFIG_HOME="+filepath.Join(root, "config"), "XDG_DATA_HOME="+filepath.Join(root, "data"), "XDG_STATE_HOME="+filepath.Join(root, "state"), "XDG_RUNTIME_DIR="+filepath.Join(root, "run"), "TEAMUP_ENABLE_TEST_COMMANDS=1")
	t.Cleanup(func() {
		out, err := r.run("stop", "--force")
		if err != nil {
			t.Errorf("scratch shutdown: %v %s (retained %s)", err, out, root)
			return
		}
		if err := os.RemoveAll(root); err != nil {
			t.Error(err)
		}
	})
	r.must("init", r.project)
	// Existing baseline settings only. No candidate-only setting can hide the
	// missing connector entry point on main.
	if err := os.WriteFile(filepath.Join(r.project, ".teamup/config/settings.json"), []byte(`{"format_version":2,"normal_delay_ms":0,"low_delay_ms":-1}`), 0600); err != nil {
		t.Fatal(err)
	}
	entry := os.Getenv("CLAUDE_NATIVE_DELIVERY_ENTRY")
	if !filepath.IsAbs(entry) {
		t.Fatal("CLAUDE_NATIVE_DELIVERY_ENTRY must name the exact manager build")
	}
	install := exec.Command(entry, "install", r.core)
	install.Dir = r.project
	install.Env = r.env
	if out, e := install.CombinedOutput(); e != nil {
		t.Fatalf("scratch product install: %v %s", e, out)
	}
	r.core = filepath.Join(r.project, ".teamup/programs/core/teamup-core")
	r.must("start")
	t.Logf("owned scratch room %s", root)
	return r
}
func (r *room) command(args ...string) *exec.Cmd {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	r.t.Cleanup(cancel)
	c := exec.CommandContext(ctx, r.core, args...)
	c.Dir = r.project
	c.Env = r.env
	return c
}
func (r *room) run(args ...string) (string, error) {
	b, e := r.command(args...).CombinedOutput()
	return string(b), e
}
func (r *room) must(args ...string) string {
	r.t.Helper()
	s, e := r.run(args...)
	if e != nil {
		r.t.Fatalf("%v: %v\n%s", args, e, s)
	}
	return s
}
func decode(t *testing.T, s string, v any) {
	t.Helper()
	if e := json.Unmarshal([]byte(s), v); e != nil {
		t.Fatalf("JSON: %v: %s", e, s)
	}
}
func (r *room) member() string {
	var p struct {
		Members []struct {
			ID          string
			Subject     string `json:"subject_value"`
			DisplayName string `json:"display_name"`
		}
	}
	decode(r.t, r.must("members", "--json"), &p)
	for _, m := range p.Members {
		if m.Subject == conversation || strings.HasPrefix(m.DisplayName, "Antigravity ") {
			return m.ID
		}
	}
	r.t.Fatal("joined Antigravity member missing")
	return ""
}
func (r *room) send(member, priority string) string {
	var p struct{ Channels []struct{ ID, Name string } }
	decode(r.t, r.must("channels", "--json"), &p)
	var channel string
	for _, c := range p.Channels {
		if c.Name == "global" {
			channel = c.ID
		}
	}
	if channel == "" {
		r.t.Fatal("global missing")
	}
	var sent struct{ Message struct{ ID string } }
	decode(r.t, r.must("send", "--channel", channel, "--to", member, "--text", "claude-native-delivery acceptance "+priority, "--priority", priority, "--json"), &sent)
	if sent.Message.ID == "" {
		r.t.Fatal("missing sent ID")
	}
	return sent.Message.ID
}
func (r *room) seen(id, member string) bool {
	r.t.Helper()
	var p struct {
		ReadState []struct {
			MemberID string  `json:"member_id"`
			SeenAt   *string `json:"seen_at"`
		} `json:"read_state"`
	}
	decode(r.t, r.must("show", id, "--json"), &p)
	for _, s := range p.ReadState {
		if s.MemberID == member {
			return s.SeenAt != nil
		}
	}
	r.t.Fatalf("message %s has no read_state entry for recipient %s", id, member)
	return false
}
func wait(t *testing.T, why string, p func() bool) {
	t.Helper()
	end := time.Now().Add(12 * time.Second)
	for time.Now().Before(end) {
		if p() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("timed out: " + why)
}
func connect(t *testing.T, r *room) *mcp.ClientSession {
	t.Helper()
	c := r.command("connector", "antigravity", "mcp")
	var stderr bytes.Buffer
	c.Stderr = &stderr
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	s, e := mcp.NewClient(&mcp.Implementation{Name: "claude-native-delivery-model-free", Version: "1"}, nil).Connect(ctx, &mcp.CommandTransport{Command: c}, nil)
	if e != nil {
		t.Fatalf("own-app MCP entry point: %v; stderr: %s", e, stderr.String())
	}
	t.Cleanup(func() { s.Close() })
	return s
}
func call(t *testing.T, s *mcp.ClientSession, name string, args map[string]any) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	v, e := s.CallTool(ctx, &mcp.CallToolParams{Meta: mcp.Meta{"antigravity.google/conversation_id": conversation}, Name: name, Arguments: args})
	if e != nil {
		t.Fatal(e)
	}
	var text []string
	for _, c := range v.Content {
		if c, ok := c.(*mcp.TextContent); ok {
			text = append(text, c.Text)
		}
	}
	out := strings.Join(text, "\n")
	if v.IsError {
		t.Fatalf("%s tool error: %s", name, out)
	}
	return out
}
func (r *room) hook(event, input string, idle bool) map[string]any {
	r.t.Helper()
	b, _ := json.Marshal(map[string]any{"hookEventName": event, "conversationId": conversation, "cwd": r.project, "lastUserInput": input, "invocationNum": 1, "executionNum": 0, "fullyIdle": idle})
	c := r.command("connector", "antigravity", "hook")
	c.Stdin = bytes.NewReader(b)
	var stderr bytes.Buffer
	c.Stderr = &stderr
	start := time.Now()
	out, e := c.Output()
	if e != nil || stderr.Len() != 0 {
		r.t.Fatalf("hook %s: %v stderr=%s", event, e, stderr.String())
	}
	if time.Since(start) > 5*time.Second {
		r.t.Fatal("hook exceeded 5s")
	}
	var v map[string]any
	decode(r.t, string(out), &v)
	return v
}
func (r *room) traces() string {
	var all strings.Builder
	filepath.WalkDir(filepath.Join(r.project, ".teamup"), func(p string, d os.DirEntry, e error) error {
		if e == nil && !d.IsDir() && (strings.HasSuffix(p, ".trace") || strings.HasSuffix(p, ".log")) {
			b, _ := os.ReadFile(p)
			all.Write(b)
		}
		return nil
	})
	return all.String()
}

func TestHooksRealConnector(t *testing.T) {
	r := newRoom(t)
	s := connect(t, r)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	tools, e := s.ListTools(ctx, nil)
	if e != nil {
		t.Fatal(e)
	}
	if len(tools.Tools) != 25 {
		t.Fatalf("tool count=%d want25", len(tools.Tools))
	}
	for _, tool := range tools.Tools {
		b, _ := json.Marshal(tool.InputSchema)
		if strings.Contains(string(b), "session_id") {
			t.Errorf("tool %s exposes session_id", tool.Name)
		}
	}
	joined := call(t, s, "join", map[string]any{"idempotency_key": "claude-native-delivery-a1-join"})
	if !strings.Contains(joined, "joined_ready") {
		t.Fatal(joined)
	}
	call(t, s, "status", map[string]any{})
	member := r.member()
	urgent := r.send(member, "urgent")
	var injection string
	wait(t, "urgent PreInvocation injectSteps", func() bool {
		v := r.hook("PreInvocation", "", false)
		steps, _ := v["injectSteps"].([]any)
		if len(steps) == 1 {
			injection, _ = steps[0].(map[string]any)["userMessage"].(string)
			return true
		}
		return false
	})
	batch := regexp.MustCompile(`bat_[0-9a-z]{26}`).FindString(injection)
	if batch == "" || !strings.Contains(injection, "claude-native-delivery acceptance urgent") {
		t.Fatalf("injected prompt %q", injection)
	}
	if r.seen(urgent, member) {
		t.Fatal("urgent marked Seen before accepting hook")
	}
	r.hook("PostInvocation", injection, false)
	wait(t, "urgent Seen", func() bool { return r.seen(urgent, member) })
	normal := r.send(member, "normal")
	wait(t, "idle-limit diagnostic", func() bool { return strings.Contains(r.traces(), idleNote) })
	if v := r.hook("Stop", "", false); len(v) != 0 {
		t.Fatalf("fullyIdle false continued: %#v", v)
	}
	if v := r.hook("PreInvocation", "", false); len(v) != 0 {
		t.Fatalf("normal injected urgently: %#v", v)
	}
	var continued string
	wait(t, "normal Stop continuation", func() bool {
		v := r.hook("Stop", "", true)
		if v["decision"] == "continue" {
			continued, _ = v["reason"].(string)
			return true
		}
		return false
	})
	if !strings.Contains(continued, "claude-native-delivery acceptance normal") {
		t.Fatal(continued)
	}
	if r.seen(normal, member) {
		t.Fatal("normal Seen before next PreInvocation")
	}
	r.hook("PreInvocation", "person original input", false)
	wait(t, "normal Seen", func() bool { return r.seen(normal, member) })
	if n := strings.Count(r.traces(), idleNote); n != 1 {
		t.Fatalf("no-tmux idle note count %d want1", n)
	}
}

func TestInstallUninstall(t *testing.T) {
	r := newRoom(t)
	for name, content := range map[string]string{
		filepath.Join(r.project, ".agents/mcp_config.json"):                 `{"mcpServers":{"personal":{"command":"personal-tool","args":[]}},"untouched":7}`,
		filepath.Join(r.project, ".agents/hooks.json"):                      `{"personal":{"Stop":[{"type":"command","command":"true"}]}}`,
		filepath.Join(r.root, "home/.gemini/antigravity-cli/settings.json"): `{"permissions":{"allow":["shell(echo)"]},"personal":true}`,
	} {
		if e := os.MkdirAll(filepath.Dir(name), 0700); e != nil {
			t.Fatal(e)
		}
		if e := os.WriteFile(name, []byte(content), 0600); e != nil {
			t.Fatal(e)
		}
	}
	r.must("connector", "antigravity", "install")
	home := filepath.Join(r.root, "home/.gemini/antigravity-cli/settings.json")
	var user map[string]any
	b, e := os.ReadFile(home)
	if e != nil {
		t.Fatal(e)
	}
	decode(t, string(b), &user)
	if user["personal"] != true || !strings.Contains(string(b), "shell(echo)") {
		t.Fatal("install changed unrelated user settings")
	}
	if !strings.Contains(string(b), `mcp(teamup/*)`) {
		t.Fatal("shared permission rule missing")
	}
	for _, name := range []string{"mcp_config.json", "hooks.json"} {
		b, e := os.ReadFile(filepath.Join(r.project, ".agents", name))
		if e != nil {
			t.Fatal(e)
		}
		if !strings.Contains(string(b), `"teamup"`) {
			t.Fatal("owned entry missing")
		}
		if name == "hooks.json" && strings.Contains(string(b), "PreToolUse") {
			t.Fatal("PreToolUse must not be installed")
		}
	}
	before := append([]byte{}, b...)
	r.must("connector", "antigravity", "install")
	after, _ := os.ReadFile(home)
	if !bytes.Equal(before, after) {
		t.Fatal("second install changed user settings")
	}
	out := r.must("connector", "antigravity", "uninstall")
	if !strings.Contains(out, "Kept mcp(teamup/*) in "+home) {
		t.Fatal(out)
	}
	after, _ = os.ReadFile(home)
	if !bytes.Equal(before, after) {
		t.Fatal("uninstall changed shared rule")
	}
	for _, name := range []string{"mcp_config.json", "hooks.json"} {
		b, e := os.ReadFile(filepath.Join(r.project, ".agents", name))
		if e != nil {
			t.Fatal(e)
		}
		var doc map[string]any
		decode(t, string(b), &doc)
		if name == "mcp_config.json" {
			servers := doc["mcpServers"].(map[string]any)
			if servers["teamup"] != nil || doc["untouched"] != float64(7) || servers["personal"] == nil {
				t.Fatalf("uninstall changed foreign MCP data: %s", b)
			}
		} else if doc["teamup"] != nil || doc["personal"] == nil {
			t.Fatalf("uninstall changed foreign hooks: %s", b)
		}
	}
	d := r.must("check")
	if !strings.Contains(d, "not_installed") || !strings.Contains(d, home) {
		t.Fatal("diagnostics missing not_installed/rule location: " + d)
	}
}

// The peer runs inside our private real tmux pane. It uses the real connector
// And acknowledges only bytes actually pasted into that pane, without a model.
func TestTmuxPeer(t *testing.T) {
	if os.Getenv("CLAUDE_NATIVE_DELIVERY_PEER") == "" {
		t.Skip("private tmux child only")
	}
	root := os.Getenv("CLAUDE_NATIVE_DELIVERY_PEER")
	// TestMain scrubs inherited harness endpoints, including in this re-exec.
	// Restore only the endpoints explicitly supplied by our private tmux pane.
	for _, name := range []string{"TMUX", "TMUX_PANE"} {
		value := os.Getenv("CLAUDE_NATIVE_DELIVERY_PEER_" + name)
		if value == "" {
			t.Fatalf("private pane did not supply %s", name)
		}
		t.Setenv(name, value)
	}
	r := &room{t: t, root: root, project: filepath.Join(root, "project"), core: os.Getenv("CLAUDE_NATIVE_DELIVERY_CORE"), env: os.Environ()}
	s := connect(t, r)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if _, e := s.ListTools(ctx, nil); e != nil {
		t.Fatal(e)
	}
	call(t, s, "join", map[string]any{"idempotency_key": "claude-native-delivery-tmux-join"})
	call(t, s, "status", map[string]any{})
	if e := os.WriteFile(filepath.Join(root, "peer-ready"), []byte("ready"), 0600); e != nil {
		t.Fatal(e)
	}
	var prompt strings.Builder
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 4096), 256*1024)
	for scanner.Scan() {
		prompt.WriteString(scanner.Text())
		prompt.WriteByte('\n')
		if regexp.MustCompile(`bat_[0-9a-z]{26}`).MatchString(prompt.String()) {
			r.hook("PreInvocation", prompt.String(), false)
			os.WriteFile(filepath.Join(root, "peer-prompt"), []byte(prompt.String()), 0600)
		}
	}
}
func TestTmuxInjection(t *testing.T) {
	if _, e := exec.LookPath("tmux"); e != nil {
		t.Fatal("tmux required; no silent skip of injection")
	}
	r := newRoom(t)
	socket := filepath.Join(r.root, "tmux.sock")
	peer, _ := os.Executable()
	tmux := func(args ...string) string {
		t.Helper()
		c := exec.Command("tmux", append([]string{"-S", socket}, args...)...)
		c.Env = append(r.env, "CLAUDE_NATIVE_DELIVERY_PEER="+r.root, "CLAUDE_NATIVE_DELIVERY_CORE="+r.core)
		b, e := c.CombinedOutput()
		if e != nil {
			t.Fatalf("tmux %v: %v %s", args, e, b)
		}
		return string(b)
	}
	t.Cleanup(func() {
		if t.Failed() {
			c := exec.Command("tmux", "-S", socket, "capture-pane", "-p", "-S", "-200", "-t", "claude-native-delivery")
			b, _ := c.CombinedOutput()
			t.Logf("owned tmux pane failure trace: %s", b)
		}
		exec.Command("tmux", "-S", socket, "kill-server").Run()
	})
	tmux("new-session", "-d", "-s", "claude-native-delivery", `CLAUDE_NATIVE_DELIVERY_PEER_TMUX="$TMUX" CLAUDE_NATIVE_DELIVERY_PEER_TMUX_PANE="$TMUX_PANE" `+peer+" -test.run=^TestTmuxPeer$ -test.v; sleep 30")
	wait(t, "tmux peer ready", func() bool { _, e := os.Stat(filepath.Join(r.root, "peer-ready")); return e == nil })
	member := r.member()
	id := r.send(member, "urgent")
	wait(t, "tmux injected prompt and Seen", func() bool {
		b, _ := os.ReadFile(filepath.Join(r.root, "peer-prompt"))
		return strings.Contains(string(b), "claude-native-delivery acceptance urgent") && r.seen(id, member)
	})
	b, e := os.ReadFile(filepath.Join(r.root, "peer-prompt"))
	if e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(string(b), "claude-native-delivery acceptance urgent") || !regexp.MustCompile(`bat_[0-9a-z]{26}`).Match(b) {
		t.Fatalf("wrong pasted prompt: %q", b)
	}
	t.Log("real tmux injection reached the pane and its hook accepted the batch; no model turn")
}
