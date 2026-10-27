//go:build acceptance

// Package at185 exercises the real server and real Claude BYOC connector.
// Only the native host socket is controlled; no model is launched.
package at185

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/testenv"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const evidenceRoot = "/home/foo/teamup-logs/at185"

var binary string

func TestMain(m *testing.M) {
	testenv.ScrubHostHarness()
	if os.Getenv("AT185_PROXY_CHILD") == "1" {
		os.Exit(m.Run())
	}
	binary = os.Getenv("AT185_BINARY")
	if !filepath.IsAbs(binary) {
		fmt.Fprintln(os.Stderr, "AT185_BINARY must name the absolute exact build under test")
		os.Exit(2)
	}
	if _, err := os.Stat(binary); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	os.Exit(m.Run())
}

type room struct {
	t               *testing.T
	root, path      string
	env             []string
	connectorPrefix []string
	retainEvidence  bool
}

func newRoom(t *testing.T) *room {
	t.Helper()
	return newRoomWithSettings(t, nil)
}

// Settings are written before the scratch server starts. The unchanged
// newRoom path deliberately adds no new setting to the fail-before fixture.
func newRoomWithSettings(t *testing.T, settings map[string]any) *room {
	t.Helper()
	root, err := os.MkdirTemp(evidenceRoot, "r-")
	if err != nil {
		t.Fatal(err)
	}
	r := &room{t: t, root: root, path: filepath.Join(root, "project")}
	caches, err := exec.Command("go", "env", "GOMODCACHE", "GOCACHE").Output()
	if err != nil {
		t.Fatal(err)
	}
	cache := strings.Split(strings.TrimSpace(string(caches)), "\n")
	for _, name := range []string{"home", "run", "project"} {
		if err := os.Mkdir(filepath.Join(root, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	r.env = append(os.Environ(), "GOMODCACHE="+cache[0], "GOCACHE="+cache[1], "HOME="+filepath.Join(root, "home"),
		"XDG_CONFIG_HOME="+filepath.Join(root, "config"), "XDG_DATA_HOME="+filepath.Join(root, "data"),
		"XDG_STATE_HOME="+filepath.Join(root, "state"), "XDG_RUNTIME_DIR="+filepath.Join(root, "run"),
		"TMPDIR="+root,
		"TEAMUP_ENABLE_TEST_COMMANDS=1")
	t.Cleanup(func() {
		_, _ = r.run("server", "down", "--force")
		if !t.Failed() && !r.retainEvidence {
			_ = os.RemoveAll(root)
		} else {
			t.Logf("retained scratch evidence: %s", root)
		}
	})
	r.must("init", r.path)
	// Existing baseline keys only: an unknown new setting must not mask the
	// first feature assertion on the pre-change server.
	// P2 D1: the settings live in config/settings.json (format_version 2).
	config := map[string]any{"format_version": 2, "normal_delay_ms": 0, "low_delay_ms": -1}
	for name, value := range settings {
		config[name] = value
	}
	data, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(r.path, ".teamup", "config", "settings.json")
	if err := os.MkdirAll(filepath.Dir(configPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	module, err := exec.Command("go", "env", "GOMOD").Output()
	if err != nil {
		t.Fatal(err)
	}
	sourceRoot := filepath.Dir(strings.TrimSpace(string(module)))
	entry := filepath.Join(root, "teamup-entry")
	build := exec.Command("go", "build", "-o", entry, "./cmd/teamup")
	build.Dir = sourceRoot
	build.Env = append(append([]string{}, r.env...), "GOWORK=off", "GOPROXY=off", "GOSUMDB=off", "CGO_ENABLED=0")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build teamup entry: %v\n%s", err, output)
	}
	install := exec.Command(entry, "install", binary)
	install.Dir = r.path
	install.Env = append([]string{}, r.env...)
	if output, err := install.CombinedOutput(); err != nil {
		t.Fatalf("scratch install: %v\n%s", err, output)
	}
	r.must("connector", "claude", "install")
	r.must("server", "up", "-d")
	t.Logf("scratch room: %s; binary: %s", root, binary)
	return r
}

// Editing the stored file does not restart the serving generation.
func (r *room) storeSetting(name string, value any) {
	r.t.Helper()
	path := filepath.Join(r.path, ".teamup", "config", "settings.json")
	data, err := os.ReadFile(path)
	if err != nil {
		r.t.Fatal(err)
	}
	var config map[string]any
	decode(r.t, string(data), &config)
	config[name] = value
	data, err = json.Marshal(config)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		r.t.Fatal(err)
	}
}

func (r *room) command(args ...string) *exec.Cmd {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	r.t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, r.executable(), args...)
	cmd.Dir = r.path
	cmd.Env = r.env
	return cmd
}

func (r *room) connectorCommand(args ...string) *exec.Cmd {
	if len(r.connectorPrefix) == 0 {
		return exec.Command(r.executable(), args...)
	}
	command := append(append([]string{}, r.connectorPrefix...), r.executable())
	command = append(command, args...)
	return exec.Command(command[0], command[1:]...)
}

// Bootstrap uses the supplied build; installed project commands must use
// that exact build's project-local copy, as in the existing AT-141 helper.
func (r *room) executable() string {
	installed := filepath.Join(r.path, ".teamup", "bin", "teamup-core")
	if info, err := os.Lstat(installed); err == nil && info.Mode().IsRegular() {
		return installed
	}
	return binary
}

func (r *room) run(args ...string) (string, error) {
	data, err := r.command(args...).CombinedOutput()
	return string(data), err
}
func (r *room) must(args ...string) string {
	r.t.Helper()
	text, err := r.run(args...)
	if err != nil {
		r.t.Fatalf("%v: %v\n%s", args, err, text)
	}
	return text
}

func decode(t *testing.T, text string, target any) {
	t.Helper()
	if err := json.Unmarshal([]byte(text), target); err != nil {
		t.Fatalf("decode: %v\n%s", err, text)
	}
}

func (r *room) status() (string, string) {
	var status struct {
		ProjectID  string `json:"project_id"`
		SocketPath string `json:"socket_path"`
	}
	decode(r.t, r.must("server", "status", "--json"), &status)
	if status.ProjectID == "" || status.SocketPath == "" {
		r.t.Fatal("incomplete server discovery")
	}
	return status.ProjectID, status.SocketPath
}

func (r *room) member(name string) string {
	var page struct {
		Members []struct {
			ID          string
			DisplayName string `json:"display_name"`
		}
	}
	decode(r.t, r.must("chat", "members", "--json"), &page)
	for _, member := range page.Members {
		if member.DisplayName == name {
			return member.ID
		}
	}
	r.t.Fatalf("member %q missing", name)
	return ""
}

func (r *room) channel() string {
	var page struct{ Channels []struct{ ID, Name string } }
	decode(r.t, r.must("chat", "channels", "--json"), &page)
	for _, channel := range page.Channels {
		if channel.Name == "global" {
			return channel.ID
		}
	}
	r.t.Fatal("global channel missing")
	return ""
}

func (r *room) send(to, text, priority string) string {
	r.t.Helper()
	var sent struct{ Message struct{ ID string } }
	decode(r.t, r.must("chat", "send", "--channel", r.channel(), "--to", to, "--text", text, "--priority", priority, "--json"), &sent)
	if sent.Message.ID == "" {
		r.t.Fatal("send returned no message ID")
	}
	return sent.Message.ID
}

type readState struct {
	MemberID string `json:"member_id"`
	State    string
	SeenAt   *string `json:"seen_at"`
}

func (r *room) state(id, member string) readState {
	r.t.Helper()
	var shown struct {
		ReadState []readState `json:"read_state"`
		Message   *struct {
			ReadState []readState `json:"read_state"`
		}
	}
	decode(r.t, r.must("chat", "show", id, "--json"), &shown)
	states := shown.ReadState
	if shown.Message != nil {
		states = shown.Message.ReadState
	}
	for _, state := range states {
		if state.MemberID == member {
			return state
		}
	}
	r.t.Fatalf("no recipient state for %s", id)
	return readState{}
}

func (r *room) api(method, path string, body any, handle string) map[string]any {
	r.t.Helper()
	_, socket := r.status()
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	defer transport.CloseIdleConnections()
	var data []byte
	var err error
	if body != nil {
		data, err = json.Marshal(body)
		if err != nil {
			r.t.Fatal(err)
		}
	}
	req, err := http.NewRequest(method, "http://teamup.local"+path, bytes.NewReader(data))
	if err != nil {
		r.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if handle != "" {
		req.Header.Set("Authorization", "TeamupSession "+handle)
	}
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	response, err := client.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer response.Body.Close()
	out, err := io.ReadAll(response.Body)
	if err != nil {
		r.t.Fatal(err)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		r.t.Fatalf("%s %s: %d %s", method, path, response.StatusCode, out)
	}
	if len(bytes.TrimSpace(out)) == 0 {
		return map[string]any{}
	}
	var result map[string]any
	decode(r.t, string(out), &result)
	return result
}

func (r *room) operator() string {
	return r.operatorSession(false)
}

// Chat admission needs an acting human, unlike operator-only control reads.
func (r *room) sender() string {
	return r.operatorSession(true)
}

func (r *room) operatorSession(attachHuman bool) string {
	result := r.api("POST", "/v1/sessions/operator", map[string]any{"attach_human": attachHuman}, "")
	handle, _ := result["session_handle"].(string)
	if handle == "" {
		r.t.Fatal("operator bootstrap returned no handle")
	}
	return handle
}

// A short, owned tool-temporary alias keeps native Unix paths below100 bytes.
// All actual control files stay in the card's scratch root; only this symlink
// lives in /tmp and is removed after the manager/native children are stopped.
func (r *room) managedSocketTemp() string {
	r.t.Helper()
	real := filepath.Join(r.root, "native-control-tmp")
	if err := os.Mkdir(real, 0700); err != nil {
		r.t.Fatal(err)
	}
	file, err := os.CreateTemp("/tmp", "t185-")
	if err != nil {
		r.t.Fatal(err)
	}
	alias := file.Name()
	if err := file.Close(); err != nil {
		r.t.Fatal(err)
	}
	if err := os.Remove(alias); err != nil {
		r.t.Fatal(err)
	}
	if err := os.Symlink(real, alias); err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() {
		target, err := os.Readlink(alias)
		if os.IsNotExist(err) {
			return
		}
		if err != nil || target != real {
			r.t.Errorf("owned managed temp alias changed: %s", alias)
			return
		}
		if err := os.Remove(alias); err != nil {
			r.t.Error(err)
		}
	})
	r.t.Logf("owned managed control alias: %s -> %s", alias, real)
	return alias
}

type host struct {
	t          *testing.T
	r          *room
	id, member string
	session    *mcp.ClientSession
	wakes      chan string
	errs       chan error
	calls      []string
	listener   *net.UnixListener
}

func (r *room) join(id string, consumeInstructions bool) *host {
	r.t.Helper()
	socket := filepath.Join(r.root, "native-"+id[:8]+".sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = listener.Close() })
	h := &host{t: r.t, r: r, id: id, wakes: make(chan string, 64), errs: make(chan error, 64), listener: listener}
	go func() {
		for {
			conn, err := listener.AcceptUnix()
			if err != nil {
				return
			}
			_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
			scanner := bufio.NewScanner(conn)
			scanner.Buffer(make([]byte, 4096), 1024*1024)
			var auth struct{ Type, Token string }
			if !scanner.Scan() || json.Unmarshal(scanner.Bytes(), &auth) != nil || auth.Type != "auth" || auth.Token != "at185-token" {
				h.errs <- fmt.Errorf("invalid native auth frame")
				_ = conn.Close()
				continue
			}
			var frame struct {
				Type    string
				Message struct{ Role, Content string }
			}
			if !scanner.Scan() || json.Unmarshal(scanner.Bytes(), &frame) != nil || frame.Type != "user" || frame.Message.Role != "user" || frame.Message.Content == "" {
				h.errs <- fmt.Errorf("invalid native user frame")
				_ = conn.Close()
				continue
			}
			h.wakes <- frame.Message.Content
			_ = conn.Close()
		}
	}()
	roomID, _ := r.status()
	cmd := r.connectorCommand("connector", "claude", "mcp")
	cmd.Dir = r.path
	cmd.Env = append(append([]string{}, r.env...), "CLAUDE_CODE_SESSION_ID="+id, "CLAUDE_PROJECT_DIR="+r.path,
		"TEAMUP_EXPECTED_ROOM_ID="+roomID, "CLAUDE_CODE_MESSAGING_SOCKET="+socket, "CLAUDE_CODE_MESSAGING_TOKEN=at185-token")
	stderr, err := os.Create(filepath.Join(r.root, "connector.stderr"))
	if err != nil {
		r.t.Fatal(err)
	}
	cmd.Stderr = stderr
	r.t.Cleanup(func() { _ = stderr.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "at185-controlled-host", Version: "1"}, nil)
	h.session, err = client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = h.session.Close() })
	joined := h.call("join", map[string]any{"session_id": id, "idempotency_key": "at185-join"})
	if !strings.Contains(joined, "joined_ready") {
		r.t.Fatalf("join did not become ready: %s", joined)
	}
	h.member = r.member("Claude " + id[:8])
	if consumeInstructions {
		h.call("status", map[string]any{"session_id": id})
	}
	stopped := h.event("stop")
	var observation struct{ Observed, Root bool }
	decode(r.t, stopped, &observation)
	if !observation.Observed || !observation.Root {
		r.t.Fatalf("native Stop hook did not establish root idle: %s", stopped)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		var page struct {
			Members []struct {
				ID, Presence string
				Activity     *struct {
					Status     string
					Historical bool
					ObservedAt *string `json:"observed_at"`
				}
			}
		}
		decode(r.t, r.must("chat", "members", "--json"), &page)
		for _, member := range page.Members {
			if member.ID == h.member && member.Presence == "online" && member.Activity != nil && member.Activity.Status == "idle" && !member.Activity.Historical && member.Activity.ObservedAt != nil {
				r.t.Logf("controlled native host idle established: Stop observed/root=true; member=%s status=idle historical=false observed_at=%s", h.member, *member.Activity.ObservedAt)
				return h
			}
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("controlled native host idle not demonstrated: %+v", page)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (h *host) call(name string, args map[string]any) string {
	h.t.Helper()
	h.calls = append(h.calls, name)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	result, err := h.session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		h.t.Fatalf("%s: %v", name, err)
	}
	var texts []string
	for _, part := range result.Content {
		if text, ok := part.(*mcp.TextContent); ok {
			texts = append(texts, text.Text)
		}
	}
	text := strings.Join(texts, "\n")
	if result.IsError {
		h.t.Fatalf("%s: %s", name, text)
	}
	return text
}
func (h *host) event(event string) string {
	return h.call("session_event", map[string]any{"native_subject": h.id, "event": event})
}
func (h *host) wake() string {
	h.t.Helper()
	select {
	case text := <-h.wakes:
		h.t.Logf("native wake (%d UTF-8 bytes): %s", len(text), text)
		return text
	case err := <-h.errs:
		h.t.Fatal(err)
	case <-time.After(15 * time.Second):
		h.t.Fatal("no native wake within 15s")
	}
	return ""
}
func (h *host) quiet() {
	h.t.Helper()
	select {
	case text := <-h.wakes:
		h.t.Fatalf("unexpected additional native wake: %s", text)
	case err := <-h.errs:
		h.t.Fatal(err)
	case <-time.After(2 * time.Second):
	}
}
func (h *host) ack(ids ...string) {
	h.call("acknowledge", map[string]any{"session_id": h.id, "ids": ids})
}
func (h *host) inbox() string {
	return h.call("inbox", map[string]any{"session_id": h.id, "after_sequence": 0, "limit": 100})
}
