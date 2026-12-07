//go:build claude_own_delivery

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/project"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A fake messaging socket and tmux pane capture deliveries to a person-run
// Claude Code session. The test invokes the real UserPromptSubmit hook.
//
// Run: go test -tags claude_own_delivery -count=1 -timeout 30m -run '^TestClaudeOwnDelivery' -v ./cmd/teamup-core

var claudeOwnHeader = regexp.MustCompile(`(?m)^Teamup mail(: (1 message|\d+ messages))? · batch (bat_[0-9a-z]{26})$`)

type claudeOwnRoom struct {
	t       *testing.T
	harness *runtimeHarness
	project string
	session string // Claude's session ID
	client  *mcp.ClientSession
	member  string
	channel string
	mu      sync.Mutex
	prompts []string // what the fake socket received
	tmuxLog string
}

type claudeOwnRoute struct {
	socket      bool   // serve a fake messaging socket
	badSocket   bool   // point CLAUDE_CODE_MESSAGING_SOCKET at nothing usable
	tmuxPane    string // set TMUX_PANE
	tmuxBroken  bool   // the fake tmux display-message fails
	tmuxForeign bool   // the pane's PID isn't an ancestor of the connector
	settings    map[string]int64
	sessionTail string
}

func newClaudeOwnRoom(t *testing.T, name string, route claudeOwnRoute) *claudeOwnRoom {
	t.Helper()
	harness := newRuntimeHarness(t)
	harness.env = append(harness.env, "TEAMUP_TEST_IDLE_TIMEOUT=10m")
	r := &claudeOwnRoom{t: t, harness: harness, session: "423e4567-e89b-12d3-a456-4266141740" + route.sessionTail}
	r.project = harness.newProject(t, name)
	harness.deferDown(t, r.project)
	setConfigInt(t, r.project, "fetch_interval_ms", 2000)
	for k, v := range route.settings {
		setConfigInt(t, r.project, k, v)
	}
	harness.mustRun(t, r.project, "connector", "claude", "install")
	harness.mustRun(t, r.project, "start")
	selected, err := project.Discover(context.Background(), r.project)
	if err != nil {
		t.Fatal(err)
	}
	env := []string{"CLAUDE_CODE_SESSION_ID=" + r.session, "CLAUDE_PROJECT_DIR=" + r.project, "TEAMUP_EXPECTED_ROOM_ID=" + selected.Binding.ProjectID}
	if route.socket {
		env = append(env, "CLAUDE_CODE_MESSAGING_SOCKET="+r.serveSocket(), "CLAUDE_CODE_MESSAGING_TOKEN=fixture-token")
	}
	if route.badSocket {
		env = append(env, "CLAUDE_CODE_MESSAGING_SOCKET="+filepath.Join(harness.root, "no-such.sock"), "CLAUDE_CODE_MESSAGING_TOKEN=fixture-token")
	}
	if route.tmuxPane != "" {
		bin := filepath.Join(harness.root, "fake-bin")
		_ = os.MkdirAll(bin, 0o700)
		r.tmuxLog = filepath.Join(harness.root, "tmux.log")
		// f9d15e5: '#{pane_id} #{pane_pid}' prints the pane and its PID;
		// the test process is an ancestor of the connector it starts.
		panePID := os.Getpid()
		if route.tmuxForeign {
			other := exec.Command("sleep", "600")
			if err := other.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = other.Process.Kill(); _ = other.Wait() })
			panePID = other.Process.Pid
		}
		display := fmt.Sprintf(`printf '%%s %%d\n' "$4" %d`, panePID)
		if route.tmuxBroken {
			display = `echo "no server running" >&2; exit 1`
		}
		script := fmt.Sprintf(`#!/bin/sh
log=%q
printf 'argv:%%s\n' "$*" >> "$log"
case "$1" in
display-message) %s ;;
load-buffer) printf 'stdin:' >> "$log"; cat >> "$log"; printf '\n' >> "$log" ;;
esac
exit 0
`, r.tmuxLog, display)
		if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		env = append(env, "TMUX_PANE="+route.tmuxPane, "TMUX=/tmp/fake-tmux,1,0", "PATH="+bin+":"+os.Getenv("PATH"))
	}
	command := harness.command(r.project, env, "connector", "claude", "mcp")
	client := mcp.NewClient(&mcp.Implementation{Name: "claude-own", Version: "1"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	r.client, err = client.Connect(ctx, &mcp.CommandTransport{Command: command}, nil)
	cancel()
	if err != nil {
		t.Fatalf("fixture precondition: connector MCP start: %v", err)
	}
	t.Cleanup(func() { _ = r.client.Close() })
	claudeJoinSession(t, r.client, r.session)
	// Delivery treats an unknown activity as busy; the person's session starts
	// idle (Stop hook), and the busy case sets busy itself.
	r.event("stop")
	r.member = blackboxMemberID(t, harness, r.project, "Claude "+r.session[:8])
	r.channel = blackboxChannelID(t, harness, r.project, "global")
	return r
}

// serveSocket is Claude Code's messaging socket: each hand-over is one
// connection with an auth line and a user line (interface socket_frames).
func (r *claudeOwnRoom) serveSocket() string {
	path := filepath.Join(r.harness.root, "claude-msg.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.AcceptUnix()
			if err != nil {
				return
			}
			scanner := bufio.NewScanner(conn)
			scanner.Buffer(make([]byte, 1<<16), 1<<20)
			var auth map[string]any
			var frame struct {
				Type    string `json:"type"`
				Message struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				} `json:"message"`
			}
			if scanner.Scan() && json.Unmarshal(scanner.Bytes(), &auth) == nil && auth["type"] == "auth" && auth["token"] == "fixture-token" &&
				scanner.Scan() && json.Unmarshal(scanner.Bytes(), &frame) == nil && frame.Type == "user" && frame.Message.Role == "user" {
				r.mu.Lock()
				r.prompts = append(r.prompts, frame.Message.Content)
				r.mu.Unlock()
			} else {
				r.mu.Lock()
				r.prompts = append(r.prompts, "INVALID FRAME")
				r.mu.Unlock()
			}
			_ = conn.Close()
		}
	}()
	return path
}

func (r *claudeOwnRoom) got() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.prompts...)
}

func (r *claudeOwnRoom) waitPrompts(n int, within time.Duration) []string {
	r.t.Helper()
	deadline := time.Now().Add(within)
	for len(r.got()) < n {
		if time.Now().After(deadline) {
			r.t.Fatalf("want %d socket hand-over(s) within %s, got %d", n, within, len(r.got()))
		}
		time.Sleep(50 * time.Millisecond)
	}
	return r.got()
}

func (r *claudeOwnRoom) send(text, priority string) string {
	r.t.Helper()
	args := []string{"send", "--channel", r.channel, "--to", r.member, "--text", text, "--json"}
	if priority != "" {
		args = append(args, "--priority", priority)
	}
	return decodeBlackboxAdmission(r.t, r.harness.mustRun(r.t, r.project, args...), r.member).Message.ID
}

// hook calls the UserPromptSubmit hook entry with the prompt Claude Code
// received, and returns the hook's text.
func (r *claudeOwnRoom) hook(prompt string) string {
	r.t.Helper()
	result, err := r.client.CallTool(context.Background(), &mcp.CallToolParams{Name: "session_event", Arguments: map[string]any{
		"native_subject": r.session, "event": "user_prompt_submit", "prompt": prompt,
	}})
	if err != nil || result == nil || result.IsError {
		r.t.Fatalf("session_event user_prompt_submit: %+v %v", result, err)
	}
	return claudeToolText(result)
}

func (r *claudeOwnRoom) seen(id string) bool {
	r.t.Helper()
	seen := blackboxSeen(r.t, r.harness, r.project, id, r.member)
	return seen
}

func (r *claudeOwnRoom) waitSeen(id string, within time.Duration) {
	r.t.Helper()
	deadline := time.Now().Add(within)
	for !r.seen(id) {
		if time.Now().After(deadline) {
			r.t.Fatalf("%s is not Seen %s after its accepted landing", id, within)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

var claudeOwnDiagLine = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z) (.+)$`)

// diagnostics returns the texts of the connector log lines.
func (r *claudeOwnRoom) diagnostics() []string {
	r.t.Helper()
	data, err := os.ReadFile(filepath.Join(r.project, ".teamup", "logs", "connectors", r.member+".log"))
	if err != nil {
		return nil
	}
	var out []string
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		if m := claudeOwnDiagLine.FindStringSubmatch(line); m != nil {
			out = append(out, m[2])
		} else if line != "" {
			r.t.Errorf("diagnostics line is not `<RFC 3339 UTC time with milliseconds> <text>`: %q", line)
		}
	}
	return out
}

func (r *claudeOwnRoom) waitDiagnostic(re *regexp.Regexp, within time.Duration) {
	r.t.Helper()
	deadline := time.Now().Add(within)
	for {
		for _, l := range r.diagnostics() {
			if re.MatchString(l) {
				return
			}
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("no diagnostics line matching %q within %s; lines %q", re, within, r.diagnostics())
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func countLines(lines []string, re *regexp.Regexp) int {
	n := 0
	for _, l := range lines {
		if re.MatchString(l) {
			n++
		}
	}
	return n
}

// ---- cases ------------------------------------------------------------------

// socket route, accepted: the hand-over is one auth line and one user
// line carrying the formatted mail prompt; nothing is Seen until the
// UserPromptSubmit hook for this session carries the batch's header line;
// then it is Seen and nothing repeats.
func TestClaudeOwnDeliverySocketAcceptedByHook(t *testing.T) {
	r := newClaudeOwnRoom(t, "claude-socket", claudeOwnRoute{socket: true, sessionTail: "01", settings: map[string]int64{"normal_delay_ms": 1000}})
	id := r.send("claude-socket-body", "")
	prompts := r.waitPrompts(1, 15*time.Second)
	m := claudeOwnHeader.FindStringSubmatch(prompts[0])
	if m == nil || !strings.Contains(prompts[0], "claude-socket-body") {
		t.Fatalf("the socket user line carries the formatted mail prompt with the body: %.300q", prompts[0])
	}
	time.Sleep(2 * time.Second)
	if r.seen(id) {
		t.Fatalf("the landing is accepted only by the matching hook; it is Seen before")
	}
	if text := r.hook(prompts[0]); strings.Contains(text, "additionalContext") {
		t.Errorf("the hook adds no additionalContext (removed): %s", text)
	}
	r.waitSeen(id, 10*time.Second)
	time.Sleep(3 * time.Second)
	if n := len(r.got()); n != 1 {
		t.Errorf("nothing repeats after the accepted landing: %d hand-overs", n)
	}
}

// uncertain: no matching hook within 60 s lands again under a new batch
// ID (ReplayNewID), with the same message; the hook for the new batch
// accepts it.
func TestClaudeOwnDeliveryUncertaintyRetriesWithNewBatchID(t *testing.T) {
	r := newClaudeOwnRoom(t, "claude-uncertain", claudeOwnRoute{socket: true, sessionTail: "02", settings: map[string]int64{"normal_delay_ms": 1000}})
	id := r.send("claude-uncertain-body", "")
	first := r.waitPrompts(1, 15*time.Second)[0]
	start := time.Now()
	second := r.waitPrompts(2, 90*time.Second)[1]
	if took := time.Since(start); took < 58*time.Second || took > 70*time.Second {
		t.Errorf("the replay comes after the 60 s bound, took %s", took)
	}
	a, b := claudeOwnHeader.FindStringSubmatch(first), claudeOwnHeader.FindStringSubmatch(second)
	if a == nil || b == nil || a[3] == b[3] || !strings.Contains(second, "claude-uncertain-body") {
		t.Fatalf("the replay carries the same message under a new batch ID: %.200q / %.200q", first, second)
	}
	if r.seen(id) {
		t.Fatalf("nothing is Seen while uncertain")
	}
	r.hook(second)
	r.waitSeen(id, 10*time.Second)
}

// tmux route: with no socket and TMUX_PANE set, the route is checked
// with display-message, and each hand-over is load-buffer (prompt on stdin),
// paste-buffer -p -d, then send-keys Enter, in that order; the hook accepts.
func TestClaudeOwnDeliveryTmuxRoute(t *testing.T) {
	r := newClaudeOwnRoom(t, "claude-tmux", claudeOwnRoute{tmuxPane: "%7", sessionTail: "03", settings: map[string]int64{"normal_delay_ms": 1000}})
	id := r.send("claude-tmux-body", "")
	var log string
	deadline := time.Now().Add(15 * time.Second)
	for !strings.Contains(log, "argv:send-keys") {
		if time.Now().After(deadline) {
			t.Fatalf("no tmux hand-over within 15 s; tmux log:\n%s", log)
		}
		time.Sleep(100 * time.Millisecond)
		data, _ := os.ReadFile(r.tmuxLog)
		log = string(data)
	}
	re := regexp.MustCompile(`(?s)argv:display-message -p -t %7 #\{pane_id\} #\{pane_pid\}\n.*argv:load-buffer -b (teamup-\S+) -\nstdin:(.*?)\nargv:paste-buffer -p -d -b (teamup-\S+) -t %7\nargv:send-keys -t %7 Enter\n`)
	m := re.FindStringSubmatch(log)
	if m == nil || m[1] != m[3] || !strings.Contains(m[2], "claude-tmux-body") || claudeOwnHeader.FindStringSubmatch(m[2]) == nil {
		t.Fatalf("tmux commands in the interface's order with the prompt on load-buffer's stdin:\n%s", log)
	}
	r.hook(m[2])
	r.waitSeen(id, 10*time.Second)
}

// no route: neither variable set: mail waits (nothing handed over, not
// Seen, still readable), and one diagnostic per start, shown under
// `Recent problems:` in status.
func TestClaudeOwnDeliveryNoRouteWaitsWithOneDiagnostic(t *testing.T) {
	r := newClaudeOwnRoom(t, "claude-none", claudeOwnRoute{sessionTail: "04", settings: map[string]int64{"normal_delay_ms": 1000}})
	id := r.send("claude-none-body", "")
	text := "Claude Code offers no way to receive mail in this session; read it with the inbox tool."
	r.waitDiagnostic(regexp.MustCompile("^"+regexp.QuoteMeta(text)+"$"), 10*time.Second)
	r.send("claude-none-second", "")
	time.Sleep(4 * time.Second)
	if n := countLines(r.diagnostics(), regexp.MustCompile("^"+regexp.QuoteMeta(text)+"$")); n != 1 {
		t.Errorf("the no-route diagnostic is written once per start, got %d", n)
	}
	if r.seen(id) {
		t.Errorf("with no route nothing lands: the mail is not Seen")
	}
	status := r.tool("status", map[string]any{"session_id": r.session})
	if _, after, ok := strings.Cut(status, "Recent problems:"); !ok || !strings.Contains(after, text) {
		t.Errorf("status shows `Recent problems:` with the diagnostic: %s", status)
	}
}

func (r *claudeOwnRoom) tool(name string, args map[string]any) string {
	r.t.Helper()
	result, err := r.client.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil || result == nil || result.IsError {
		r.t.Fatalf("%s: %+v %v", name, result, err)
	}
	return claudeToolText(result)
}

// An unusable socket gives
// `Claude Code's message socket isn't usable: <error>.` and no tmux fallback;
// an unusable pane gives `The tmux pane <pane> isn't usable: <error>.`; a
// pane that doesn't run this Claude Code (its PID isn't an ancestor of the
// connector) gives `it isn't running this Claude Code` and is
// never pasted into.
func TestClaudeOwnDeliveryRouteConstructionFailures(t *testing.T) {
	t.Run("socket", func(t *testing.T) {
		r := newClaudeOwnRoom(t, "claude-badsock", claudeOwnRoute{badSocket: true, tmuxPane: "%8", sessionTail: "05", settings: map[string]int64{"normal_delay_ms": 1000}})
		r.waitDiagnostic(regexp.MustCompile(`^Claude Code's message socket isn't usable: .+\.$`), 10*time.Second)
		r.send("claude-badsock-body", "")
		time.Sleep(4 * time.Second)
		if data, _ := os.ReadFile(r.tmuxLog); strings.Contains(string(data), "load-buffer") {
			t.Errorf("no fallback to tmux after a socket construction failure:\n%s", data)
		}
	})
	t.Run("tmux", func(t *testing.T) {
		r := newClaudeOwnRoom(t, "claude-badpane", claudeOwnRoute{tmuxPane: "%9", tmuxBroken: true, sessionTail: "06", settings: map[string]int64{"normal_delay_ms": 1000}})
		r.waitDiagnostic(regexp.MustCompile(`^The tmux pane %9 isn't usable: .+\.$`), 10*time.Second)
	})
	t.Run("foreign pane", func(t *testing.T) {
		r := newClaudeOwnRoom(t, "claude-foreignpane", claudeOwnRoute{tmuxPane: "%4", tmuxForeign: true, sessionTail: "11", settings: map[string]int64{"normal_delay_ms": 1000}})
		r.waitDiagnostic(regexp.MustCompile(`^The tmux pane %4 isn't usable: it isn't running this Claude Code\.$`), 10*time.Second)
		r.send("claude-foreignpane-body", "")
		time.Sleep(4 * time.Second)
		if data, _ := os.ReadFile(r.tmuxLog); strings.Contains(string(data), "load-buffer") || strings.Contains(string(data), "paste-buffer") {
			t.Errorf("a pane that doesn't run this Claude Code is never pasted into:\n%s", data)
		}
	})
}

// capacity 327 680: the whole batch fits the route, so a large batch is
// handed over whole (above Codex's argument limit) with no capacity diagnostic.
// LANDWHOLE: land_message_bytes and land_batch_bytes no longer exist, so the
// settings drop them; every expectation is unchanged.
func TestClaudeOwnDeliveryRespectsCapacity(t *testing.T) {
	r := newClaudeOwnRoom(t, "claude-socket-capacity", claudeOwnRoute{socket: true, sessionTail: "07", settings: map[string]int64{
		"normal_delay_ms": 3000, "max_message_bytes": 65536, "max_tool_result_bytes": 4 << 20}})
	filler := strings.Repeat("c", 60000-16)
	for i := 0; i < 3; i++ {
		r.send(fmt.Sprintf("cap-msg-%d-%s", i, filler), "")
	}
	prompt := r.waitPrompts(1, 20*time.Second)[0]
	if len(prompt) > 327680 || len(prompt) < 180000 || strings.Contains(prompt, "earlier message") {
		t.Errorf("three 60 KB messages fit the 327 680-byte route whole (no count line): %d bytes", len(prompt))
	}
	for _, l := range r.diagnostics() {
		if strings.Contains(l, "accepts at most") {
			t.Errorf("no capacity diagnostic when the batch fits the route's capacity: %q", l)
		}
	}
}

// Removed: no own-session wake (no content-free `Teamup: N unread`
// prompt on the socket) and no unread summary in the hook's
// additionalContext.
func TestClaudeOwnDeliveryNoWakeNoAdditionalContext(t *testing.T) {
	r := newClaudeOwnRoom(t, "claude-nowake", claudeOwnRoute{socket: true, sessionTail: "08", settings: map[string]int64{"normal_delay_ms": 1000}})
	r.send("claude-nowake-body", "")
	prompts := r.waitPrompts(1, 15*time.Second)
	for _, p := range prompts {
		if regexp.MustCompile(`^Teamup: \d+ unread`).MatchString(p) {
			t.Errorf("no content-free own-session wake: %q", p)
		}
	}
	if text := r.hook("an unrelated prompt typed by the person"); strings.Contains(text, "additionalContext") || strings.Contains(text, "unread") {
		t.Errorf("the prompt hook adds no unread summary as additionalContext: %s", text)
	}
}

// event sends a Claude lifecycle hook (busy: pre_tool_use; idle: stop).
func (r *claudeOwnRoom) event(name string) {
	r.t.Helper()
	result, err := r.client.CallTool(context.Background(), &mcp.CallToolParams{Name: "session_event", Arguments: map[string]any{
		"native_subject": r.session, "event": name,
	}})
	if err != nil || result == nil || result.IsError {
		r.t.Fatalf("session_event %s: %+v %v", name, result, err)
	}
}

func (r *claudeOwnRoom) tmuxHandovers() int {
	data, _ := os.ReadFile(r.tmuxLog)
	return strings.Count(string(data), "argv:send-keys")
}

// For a busy session, the socket injects into a running
// turn, so normal mail waits for the turn to end while urgent mail is handed
// over at once (a steer at the next tool boundary); tmux is Claude Code's own
// queue, so a due landing is handed over at once while busy.
func TestClaudeOwnDeliveryBusySocketGatedTmuxQueue(t *testing.T) {
	t.Run("socket", func(t *testing.T) {
		r := newClaudeOwnRoom(t, "claude-busy-sock", claudeOwnRoute{socket: true, sessionTail: "09", settings: map[string]int64{"normal_delay_ms": 1000}})
		r.event("pre_tool_use")
		r.send("claude-busy-normal", "")
		time.Sleep(4 * time.Second)
		if n := len(r.got()); n != 0 {
			t.Fatalf("normal mail is not handed over through the socket during a turn: %d hand-overs", n)
		}
		r.send("claude-busy-urgent", "urgent")
		first := r.waitPrompts(1, 5*time.Second)[0]
		if !strings.Contains(first, "claude-busy-urgent") || !strings.Contains(first, " · PRIORITY") {
			t.Errorf("urgent mail is handed over at once while busy (a steer), with everything waiting: %.300q", first)
		}
		r.hook(first)
	})
	t.Run("tmux", func(t *testing.T) {
		r := newClaudeOwnRoom(t, "claude-busy-tmux", claudeOwnRoute{tmuxPane: "%5", sessionTail: "10", settings: map[string]int64{"normal_delay_ms": 1000}})
		r.event("pre_tool_use")
		start := time.Now()
		r.send("claude-busy-tmux-normal", "")
		deadline := time.Now().Add(6 * time.Second)
		for r.tmuxHandovers() == 0 {
			if time.Now().After(deadline) {
				t.Fatalf("tmux is a native queue: a due landing is handed over at once while busy")
			}
			time.Sleep(100 * time.Millisecond)
		}
		if took := time.Since(start); took > 5*time.Second {
			t.Errorf("handed over after %s while busy, want at once", took)
		}
	})
}
