//go:build acceptance

// Package at141 holds the tester-owned end-to-end acceptance tests for AT-141
// (a conversation is woken by every new message after a room restart). Owner:
// Claude-Tester. Developers don't edit these files; a needed change goes to the
// tester. Run them with: go test -tags acceptance -count=1 -v ./acceptance/at141/
//
// The harness is black-box: it builds the teamup binary once, creates scratch
// rooms under /tmp, starts real server processes, and drives a real BYOC Claude
// connector over MCP. Claude itself is replaced only at its native messaging
// socket, where each wake-up arrives as one user frame.
package at141

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/testenv"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var builtBinary string

// t11ChildEnv marks T-11's second writer process (wake_log_test.go).
const t11ChildEnv = "AT141_T11_CHILD"

func TestMain(m *testing.M) {
	// The tests start teamup and connector subprocesses: never pass this
	// session's own harness variables into a scratch room.
	testenv.ScrubHostHarness()
	if os.Getenv(t11ChildEnv) != "" {
		os.Exit(m.Run()) // the T-11 second writer process: no build needed
	}
	directory, err := os.MkdirTemp("/tmp", "tu-at141-bin-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	binDirectory = directory
	// AT141_COMMIT names the build under test (a candidate); the default is
	// this checkout. The tests themselves always come from this branch.
	if commit := os.Getenv("AT141_COMMIT"); commit != "" {
		builtBinary, err = buildCommit(commit)
	} else {
		builtBinary = filepath.Join(directory, "teamup")
		build := exec.Command("go", "build", "-o", builtBinary, "./cmd/teamup-core")
		build.Dir = moduleRoot()
		build.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off")
		if output, buildErr := build.CombinedOutput(); buildErr != nil {
			err = fmt.Errorf("build teamup: %v\n%s", buildErr, output)
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	fmt.Fprintf(os.Stderr, "build under test: %s\n", builtBinary)
	code := m.Run()
	_ = os.RemoveAll(directory)
	os.Exit(code)
}

var binDirectory string

// migrators maps a built teamup binary to the migration helper built from the
// same source; a binary without one is migrated by this checkout's storage.
var migrators = map[string]string{}

// buildCommit builds teamup at a commit from a git archive, leaving the
// repository untouched.
func buildCommit(commit string) (string, error) {
	source, err := os.MkdirTemp("/tmp", "tu-at141-src-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(source)
	archive := exec.Command("sh", "-c", "git -C \"$1\" archive \"$2\" | tar -x -C \"$3\"", "sh", moduleRoot(), commit, source)
	if output, err := archive.CombinedOutput(); err != nil {
		return "", fmt.Errorf("archive %s: %v\n%s", commit, err, output)
	}
	binary := filepath.Join(binDirectory, "teamup-"+commit)
	build := exec.Command("go", "build", "-o", binary, "./cmd/teamup-core")
	build.Dir = source
	build.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off", "GOWORK=off")
	if output, err := build.CombinedOutput(); err != nil {
		return "", fmt.Errorf("build %s: %v\n%s", commit, err, output)
	}
	// The hand migration must use the same build's storage package, so its
	// migrations are the ones that build expects.
	migrator := filepath.Join(binDirectory, "migrate-"+commit)
	build = exec.Command("go", "build", "-o", migrator, "./acceptance/at141/t6/migrate")
	build.Dir = source
	build.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off", "GOWORK=off")
	if output, err := build.CombinedOutput(); err == nil {
		migrators[binary] = migrator
	} else if _, statErr := os.Stat(filepath.Join(source, "acceptance", "at141", "t6", "migrate")); statErr == nil {
		return "", fmt.Errorf("build the migration helper at %s: %v\n%s", commit, err, output)
	}
	return binary, nil
}

func moduleRoot() string {
	output, err := exec.Command("go", "env", "GOMOD").Output()
	if err != nil {
		panic(err)
	}
	return filepath.Dir(strings.TrimSpace(string(output)))
}

// room is one scratch project with its own isolated home and a real server.
type room struct {
	t      *testing.T
	root   string
	path   string
	env    []string
	binary string
}

func newRoom(t *testing.T) *room { t.Helper(); return newRoomWith(t, builtBinary, builtBinary) }

// newRoomWith initialises the room with one teamup binary (which writes its
// config) and installs another.
func newRoomWith(t *testing.T, initBinary, binary string) *room {
	t.Helper()
	root, err := os.MkdirTemp("/tmp", "tu-at141-")
	if err != nil {
		t.Fatal(err)
	}
	caches, err := exec.Command("go", "env", "GOMODCACHE", "GOCACHE").Output()
	if err != nil {
		t.Fatal(err)
	}
	cache := strings.Split(strings.TrimSpace(string(caches)), "\n")
	for _, directory := range []string{"home", "run"} {
		if err := os.Mkdir(filepath.Join(root, directory), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	r := &room{t: t, root: root, path: filepath.Join(root, "project"), binary: initBinary}
	// Registered first, so a failure anywhere below still removes the room.
	t.Cleanup(func() {
		_, _ = r.run(r.path, nil, "server", "down", "--force")
		if os.Getenv("AT141_KEEP") == "" {
			_ = os.RemoveAll(root)
		}
	})
	r.env = append(os.Environ(),
		"GOMODCACHE="+cache[0], "GOCACHE="+cache[1],
		"HOME="+filepath.Join(root, "home"),
		"XDG_CONFIG_HOME="+filepath.Join(root, "config"),
		"XDG_DATA_HOME="+filepath.Join(root, "data"),
		"XDG_STATE_HOME="+filepath.Join(root, "state"),
		"XDG_RUNTIME_DIR="+filepath.Join(root, "run"),
		"TEAMUP_ENABLE_TEST_COMMANDS=1",
	)
	if err := os.Mkdir(r.path, 0o700); err != nil {
		t.Fatal(err)
	}
	r.mustRun(root, "init", r.path)
	// The wake is what's tested, not the normal-priority delay.
	r.setConfig("normal_delay_ms", 0)
	r.install(binary)
	r.mustRun(r.path, "connector", "claude", "install")
	r.up()
	return r
}

// install installs a teamup binary into the project, as an install does.
func (r *room) install(binary string) {
	r.t.Helper()
	entry := filepath.Join(r.root, "teamup-entry")
	build := exec.Command("go", "build", "-o", entry, "./cmd/teamup")
	build.Dir = moduleRoot()
	build.Env = append(append([]string{}, r.env...), "GOWORK=off", "GOPROXY=off", "GOSUMDB=off", "CGO_ENABLED=0")
	if output, err := build.CombinedOutput(); err != nil {
		r.t.Fatalf("build teamup entry: %v\n%s", err, output)
	}
	install := exec.Command(entry, "install", binary)
	install.Dir = r.path
	install.Env = append([]string{}, r.env...)
	if output, err := install.CombinedOutput(); err != nil {
		r.t.Fatalf("install %s: %v\n%s", binary, err, output)
	}
	r.binary = binary
}

// buildAt builds teamup at another commit, cached for the test binary's lifetime.
func buildAt(t *testing.T, commit string) string {
	t.Helper()
	if built, ok := builtAt[commit]; ok {
		return built
	}
	binary, err := buildCommit(commit)
	if err != nil {
		t.Fatal(err)
	}
	builtAt[commit] = binary
	return binary
}

var builtAt = map[string]string{}

// setConfig edits one room setting. A room initialised by the build under
// test keeps its settings in .teamup/config/settings.json (P2 D1). The
// version-skew cases also initialise rooms with an OLD build (AT141_OLD_COMMIT)
// that predates P2 and writes .teamup/config.json itself; to keep those
// scenarios' intent (the old build must honour the setting) its own file is
// edited in place. That is the historical build's file, never a P2 path and
// never read by the build under test.
func (r *room) setConfig(name string, value any) {
	path := filepath.Join(r.path, ".teamup", "config", "settings.json")
	document := map[string]any{"format_version": 2}
	if _, err := os.Stat(filepath.Join(r.path, ".teamup", "config.json")); err == nil {
		path = filepath.Join(r.path, ".teamup", "config.json")
		document = nil
	}
	if data, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(data, &document); err != nil {
			r.t.Fatal(err)
		}
	} else if !os.IsNotExist(err) {
		r.t.Fatal(err)
	}
	document[name] = value
	data, err := json.Marshal(document)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func (r *room) command(directory string, extra []string, arguments ...string) *exec.Cmd {
	binary := filepath.Join(r.path, ".teamup", "bin", "teamup-core")
	if info, err := os.Lstat(binary); err != nil || !info.Mode().IsRegular() {
		binary = r.binary // before install, only bootstrap commands are valid
	}
	command := exec.Command(binary, arguments...)
	command.Dir = directory
	command.Env = append(append([]string{}, r.env...), extra...)
	return command
}

func (r *room) run(directory string, extra []string, arguments ...string) (string, error) {
	output, err := r.command(directory, extra, arguments...).CombinedOutput()
	return string(output), err
}

func (r *room) mustRun(directory string, arguments ...string) string {
	r.t.Helper()
	output, err := r.run(directory, nil, arguments...)
	if err != nil {
		r.t.Fatalf("teamup %v: %v\n%s", arguments, err, output)
	}
	return output
}

// up starts the server and holds it: reads never start it or extend an idle timeout.
func (r *room) up() { r.t.Helper(); r.mustRun(r.path, "server", "up", "-d") }

// restart stops the real server process and starts a new one.
func (r *room) restart() {
	r.t.Helper()
	before := r.serverPID()
	r.mustRun(r.path, "server", "down")
	r.up()
	if after := r.serverPID(); after == before || after == "" {
		r.t.Fatalf("server process did not change across the restart: %q -> %q", before, after)
	}
}

func (r *room) serverPID() string {
	for _, line := range strings.Split(r.mustRun(r.path, "server", "status"), "\n") {
		if strings.HasPrefix(line, "PID: ") {
			return strings.TrimPrefix(line, "PID: ")
		}
	}
	return ""
}

func (r *room) roomID() string {
	for _, line := range strings.Split(r.mustRun(r.path, "server", "status"), "\n") {
		if strings.HasPrefix(line, "Room: ") {
			return strings.TrimPrefix(line, "Room: ")
		}
	}
	r.t.Fatal("no room ID in server status")
	return ""
}

func (r *room) memberID(displayName string) string {
	r.t.Helper()
	var page struct {
		Members []struct {
			ID          string `json:"id"`
			DisplayName string `json:"display_name"`
		} `json:"members"`
	}
	output := r.mustRun(r.path, "chat", "members", "--json")
	if err := json.Unmarshal([]byte(output), &page); err != nil {
		r.t.Fatal(err)
	}
	for _, member := range page.Members {
		if member.DisplayName == displayName {
			return member.ID
		}
	}
	r.t.Fatalf("member %q not found: %s", displayName, output)
	return ""
}

func (r *room) globalChannel() string {
	r.t.Helper()
	var page struct {
		Channels []struct{ ID, Name string } `json:"channels"`
	}
	output := r.mustRun(r.path, "chat", "channels", "--json")
	if err := json.Unmarshal([]byte(output), &page); err != nil {
		r.t.Fatal(err)
	}
	for _, channel := range page.Channels {
		if channel.Name == "global" {
			return channel.ID
		}
	}
	r.t.Fatalf("no global channel: %s", output)
	return ""
}

// readState is one recipient's mailbox state for a message, from the CLI.
func (r *room) readState(messageID, memberID string) string {
	r.t.Helper()
	output := r.mustRun(r.path, "chat", "show", messageID, "--json")
	type state struct {
		MemberID string `json:"member_id"`
		State    string `json:"state"`
	}
	var shown struct {
		ReadState []state `json:"read_state"`
		Message   *struct {
			ReadState []state `json:"read_state"`
		} `json:"message"`
	}
	if err := json.Unmarshal([]byte(output), &shown); err != nil {
		r.t.Fatalf("show %s: %v %s", messageID, err, output)
	}
	states := shown.ReadState
	if shown.Message != nil {
		states = shown.Message.ReadState
	}
	for _, s := range states {
		if s.MemberID == memberID {
			return s.State
		}
	}
	r.t.Fatalf("no read state for %s on %s: %s", memberID, messageID, output)
	return ""
}

// send posts a message from the operator to one member and returns its ID.
func (r *room) send(to, text, priority string) string {
	r.t.Helper()
	output := r.mustRun(r.path, "chat", "send", "--channel", r.globalChannel(), "--to", to, "--text", text, "--priority", priority, "--json")
	var admission struct {
		Message struct{ ID string } `json:"message"`
	}
	if err := json.Unmarshal([]byte(output), &admission); err != nil || admission.Message.ID == "" {
		r.t.Fatalf("send: %v %s", err, output)
	}
	return admission.Message.ID
}

// claude is a BYOC Claude conversation: the real connector process, joined to
// the room, with a fake native messaging socket standing in for Claude Code.
type claude struct {
	t         *testing.T
	sessionID string
	memberID  string
	session   *mcp.ClientSession
	process   *exec.Cmd
	wakes     chan string
	socketErr chan error
	// The fake native socket, so a test can make Claude Code refuse wakes.
	socketPath string
	listener   *net.UnixListener
	refusing   atomic.Bool
}

func (r *room) joinClaude(sessionID string) *claude {
	r.t.Helper()
	socketPath := filepath.Join(r.root, "claude-native-"+sessionID[:8]+".sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socketPath, Net: "unix"})
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = listener.Close() })
	c := &claude{t: r.t, sessionID: sessionID, wakes: make(chan string, 32), socketErr: make(chan error, 8), socketPath: socketPath, listener: listener}
	go c.serve(listener)
	c.process = r.command(r.path, []string{
		"CLAUDE_CODE_SESSION_ID=" + sessionID,
		"CLAUDE_PROJECT_DIR=" + r.path,
		"TEAMUP_EXPECTED_ROOM_ID=" + r.roomID(),
		"CLAUDE_CODE_MESSAGING_SOCKET=" + socketPath,
		"CLAUDE_CODE_MESSAGING_TOKEN=acceptance-token",
	}, "connector", "claude", "mcp")
	stderr, err := os.Create(filepath.Join(r.root, "connector-"+sessionID[:8]+".stderr"))
	if err != nil {
		r.t.Fatal(err)
	}
	c.process.Stderr = stderr
	r.t.Cleanup(func() {
		_ = stderr.Close()
		if r.t.Failed() {
			if output, _ := os.ReadFile(stderr.Name()); len(output) > 0 {
				r.t.Logf("connector stderr:\n%s", output)
			}
		}
	})
	client := mcp.NewClient(&mcp.Implementation{Name: "at141-acceptance", Version: "1"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: c.process}, nil)
	if err != nil {
		r.t.Fatal(err)
	}
	c.session = session
	r.t.Cleanup(func() { _ = session.Close() })
	joined := c.call("join", map[string]any{"session_id": sessionID, "idempotency_key": "at141-join"})
	if !strings.Contains(joined, `"outcome":"joined_ready"`) {
		r.t.Fatalf("join: %s", joined)
	}
	c.memberID = r.memberID("Claude " + sessionID[:8])
	return c
}

func (c *claude) call(tool string, arguments map[string]any) string {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	result, err := c.session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: arguments})
	if err != nil {
		c.t.Fatalf("%s: %v", tool, err)
	}
	var parts []string
	for _, content := range result.Content {
		if text, ok := content.(*mcp.TextContent); ok {
			parts = append(parts, text.Text)
		}
	}
	text := strings.Join(parts, "\n")
	if result.IsError {
		return "ERROR: " + text
	}
	return text
}

// connected is the connector's own status: what it reports to Claude.
func (c *claude) connected() (bool, string) {
	text := c.call("status", map[string]any{"session_id": c.sessionID})
	return strings.Contains(text, `"connected":true`), text
}

// awaitConnected waits for the connector to report connected again.
func (c *claude) awaitConnected(within time.Duration) {
	c.t.Helper()
	deadline := time.Now().Add(within)
	last := ""
	for time.Now().Before(deadline) {
		ok, text := c.connected()
		if ok {
			return
		}
		last = text
		time.Sleep(250 * time.Millisecond)
	}
	c.t.Fatalf("connector did not report connected within %s; last status: %s", within, last)
}

// expectWake waits for one wake-up on the native socket.
func (c *claude) expectWake(within time.Duration, what string) string {
	c.t.Helper()
	select {
	case wake := <-c.wakes:
		return wake
	case err := <-c.socketErr:
		c.t.Fatalf("%s: %v", what, err)
	case <-time.After(within):
		c.t.Fatalf("%s: no wake-up reached the conversation within %s", what, within)
	}
	return ""
}

// serve accepts wake submissions on the fake native socket until it closes.
func (c *claude) serve(listener *net.UnixListener) {
	for {
		connection, err := listener.AcceptUnix()
		if err != nil {
			return
		}
		if c.refusing.Load() {
			_ = connection.Close() // Claude Code refuses: the submission fails
			continue
		}
		scanner := bufio.NewScanner(connection)
		var auth map[string]any
		if !scanner.Scan() || json.Unmarshal(scanner.Bytes(), &auth) != nil || auth["type"] != "auth" || auth["token"] != "acceptance-token" {
			c.socketErr <- errors.New("invalid native socket auth frame")
			_ = connection.Close()
			continue
		}
		var frame struct {
			Type    string                         `json:"type"`
			Message struct{ Role, Content string } `json:"message"`
		}
		if !scanner.Scan() || json.Unmarshal(scanner.Bytes(), &frame) != nil || frame.Type != "user" || frame.Message.Content == "" {
			c.socketErr <- errors.New("invalid native socket message frame")
			_ = connection.Close()
			continue
		}
		c.wakes <- frame.Message.Content
		_ = connection.Close()
	}
}

// refuseNative makes Claude Code's side refuse wakes: the same native socket
// stays (the connector verifies it), but every submission is closed unread.
func (c *claude) refuseNative() { c.refusing.Store(true) }

// restoreNative accepts wakes on the native socket again.
func (c *claude) restoreNative() { c.refusing.Store(false) }

// readAndAcknowledge reads the conversation's inbox and acknowledges one
// message, as the agent would after a wake, so no reminder is left pending.
func (c *claude) readAndAcknowledge(messageID string) {
	c.t.Helper()
	inbox := c.call("inbox", map[string]any{"session_id": c.sessionID, "after_sequence": 0, "limit": 50})
	if !strings.Contains(inbox, messageID) {
		c.t.Fatalf("inbox lacks %s: %s", messageID, inbox)
	}
	if acked := c.call("acknowledge", map[string]any{"session_id": c.sessionID, "ids": []string{messageID}}); strings.HasPrefix(acked, "ERROR") {
		c.t.Fatalf("acknowledge: %s", acked)
	}
}

// drainWakes discards wake-ups already delivered.
func (c *claude) drainWakes() {
	for {
		select {
		case <-c.wakes:
		case <-time.After(300 * time.Millisecond):
			return
		}
	}
}
