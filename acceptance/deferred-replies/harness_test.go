//go:build acceptance

// Package deferred-reply holds the tester-owned real-server acceptance cases for deferred-reply
// (a request with a reply deadline comes back to its sender): delivery, wake-ups
// and restarts. Owner: Claude-Tester. Developers don't edit these files; a
// needed change goes to the tester.
//
// The harness is black-box. It starts a real server process in a scratch room
// under ~/teamup-logs/deferred-reply/ and drives two real BYOC Claude connector
// processes over MCP, one as the sender and one as the recipient. Claude itself
// is replaced only at its native messaging socket (each wake-up arrives there
// as one user frame) and at the native hook events. No model runs. Notices are
// counted by reading the scratch room's database read-only.
//
// Run: DEFERRED_REPLY_BINARY=/abs/teamup-core go test -tags acceptance -count=1 -v ./acceptance/deferred-replies/
package deferredreply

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
	"regexp"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/testenv"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var binary string

func evidenceRoot() string {
	home, err := os.UserHomeDir()
	if err != nil {
		panic(err)
	}
	return filepath.Join(home, "teamup-logs", "deferred-reply", "scratch")
}

func TestMain(m *testing.M) {
	testenv.ScrubHostHarness()
	binary = os.Getenv("DEFERRED_REPLY_BINARY")
	if !filepath.IsAbs(binary) {
		fmt.Fprintln(os.Stderr, "DEFERRED_REPLY_BINARY must name the absolute exact build under test")
		os.Exit(2)
	}
	if _, err := os.Stat(binary); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if err := os.MkdirAll(evidenceRoot(), 0o700); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	os.Exit(m.Run())
}

// room is one scratch project with its own isolated home and a real server.
type room struct {
	t            *testing.T
	root, path   string
	env          []string
	graceRefused bool // the build refused reply_grace_ms at start; see start()
}

// newRoom makes a room whose reply grace period is graceMS.
func newRoom(t *testing.T, graceMS int) *room {
	t.Helper()
	root, err := os.MkdirTemp(evidenceRoot(), "r-")
	if err != nil {
		t.Fatal(err)
	}
	caches, err := exec.Command("go", "env", "GOMODCACHE", "GOCACHE").Output()
	if err != nil {
		t.Fatal(err)
	}
	cache := strings.Split(strings.TrimSpace(string(caches)), "\n")
	r := &room{t: t, root: root, path: filepath.Join(root, "project")}
	for _, name := range []string{"home", "run", "project"} {
		if err := os.Mkdir(filepath.Join(root, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	r.env = append(os.Environ(), "GOMODCACHE="+cache[0], "GOCACHE="+cache[1], "HOME="+filepath.Join(root, "home"),
		"XDG_CONFIG_HOME="+filepath.Join(root, "config"), "XDG_DATA_HOME="+filepath.Join(root, "data"),
		"XDG_STATE_HOME="+filepath.Join(root, "state"), "XDG_RUNTIME_DIR="+filepath.Join(root, "run"),
		"TMPDIR="+root, "TEAMUP_ENABLE_TEST_COMMANDS=1")
	t.Cleanup(func() {
		_, _ = r.run("stop", "--force")
		if !t.Failed() && os.Getenv("DEFERRED_REPLY_KEEP") == "" {
			_ = os.RemoveAll(root)
		} else {
			t.Logf("retained scratch evidence: %s", root)
		}
	})
	r.must("init", r.path)
	r.config(map[string]any{"normal_delay_ms": 0, "low_delay_ms": -1, "reply_grace_ms": graceMS})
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
	r.start()
	t.Logf("scratch room: %s; binary: %s; reply_grace_ms=%d (refused by build: %v)", root, binary, graceMS, r.graceRefused)
	return r
}

// start brings the server up. A build without the reply-deadline feature
// refuses the unknown reply_grace_ms key at start; so that the first failure of
// every case is the feature itself (a deadline the build cannot honour), the
// room then starts without the key and records that. Every case calls
// requireGrace after its first deadline send, so a build that supports the
// feature but wrongly refuses the key still fails.
func (r *room) start() {
	r.t.Helper()
	output, err := r.run("start")
	if err == nil {
		return
	}
	if !strings.Contains(output, "reply_grace_ms") {
		r.t.Fatalf("start: %v\n%s", err, output)
	}
	r.t.Logf("build refused reply_grace_ms at start: %s", strings.TrimSpace(output))
	r.graceRefused = true
	path := filepath.Join(r.path, ".teamup", "config", "settings.json")
	var config map[string]any
	data, err := os.ReadFile(path)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := json.Unmarshal(data, &config); err != nil {
		r.t.Fatal(err)
	}
	delete(config, "reply_grace_ms")
	data, _ = json.Marshal(config)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		r.t.Fatal(err)
	}
	r.must("start")
}

func (r *room) requireGrace() {
	r.t.Helper()
	if r.graceRefused {
		r.t.Fatal("the build refused the reply_grace_ms setting (contract D6)")
	}
}

func (r *room) config(values map[string]any) {
	r.t.Helper()
	path := filepath.Join(r.path, ".teamup", "config", "settings.json")
	config := map[string]any{"format_version": 2}
	if data, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(data, &config); err != nil {
			r.t.Fatal(err)
		}
	} else if !os.IsNotExist(err) {
		r.t.Fatal(err)
	}
	for key, value := range values {
		config[key] = value
	}
	data, err := json.Marshal(config)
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

func (r *room) executable() string {
	installed := filepath.Join(r.path, ".teamup", "bin", "teamup-core")
	if info, err := os.Lstat(installed); err == nil && info.Mode().IsRegular() {
		return installed
	}
	return binary
}

func (r *room) run(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, r.executable(), args...)
	cmd.Dir = r.path
	cmd.Env = r.env
	data, err := cmd.CombinedOutput()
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

// restart stops the real server process and starts a new one.
func (r *room) restart() { r.stop(); r.start() }

func (r *room) stop() { r.t.Helper(); r.must("stop") }

func decode(t *testing.T, text string, target any) {
	t.Helper()
	if err := json.Unmarshal([]byte(text), target); err != nil {
		t.Fatalf("decode: %v\n%s", err, text)
	}
}

func (r *room) roomID() string {
	var status struct {
		ProjectID string `json:"project_id"`
	}
	decode(r.t, r.must("status", "--json"), &status)
	return status.ProjectID
}

func (r *room) channel() string {
	var page struct{ Channels []struct{ ID, Name string } }
	decode(r.t, r.must("channels", "--json"), &page)
	for _, channel := range page.Channels {
		if channel.Name == "global" {
			return channel.ID
		}
	}
	r.t.Fatal("global channel missing")
	return ""
}

type memberInfo struct {
	ID, Presence   string
	DeliveryPaused bool   `json:"delivery_paused"`
	DisplayName    string `json:"display_name"`
	Activity       *struct {
		Status string
	}
}

func (r *room) members() []memberInfo {
	var page struct{ Members []memberInfo }
	decode(r.t, r.must("members", "--json"), &page)
	return page.Members
}

func (r *room) memberByName(name string) memberInfo {
	for _, member := range r.members() {
		if member.DisplayName == name {
			return member
		}
	}
	r.t.Fatalf("member %q missing", name)
	return memberInfo{}
}

func (r *room) member(id string) memberInfo {
	for _, member := range r.members() {
		if member.ID == id {
			return member
		}
	}
	r.t.Fatalf("member %s missing", id)
	return memberInfo{}
}

// waitFor polls until ok reports true or the time is up.
func waitFor(t *testing.T, within time.Duration, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		if ok() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: not within %s", what, within)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// ---- the durable notice oracle ----

type notice struct {
	ID, Owner, Kind, State, Key string
	Created                     time.Time
	Body                        map[string]any
}

// notices reads every notice from the scratch room's database, read-only. It
// never opens a live database and never writes.
func (r *room) notices() []notice {
	r.t.Helper()
	path := filepath.Join(r.path, ".teamup", "data", "room.sqlite3")
	if rel, err := filepath.Rel(r.root, path); err != nil || strings.HasPrefix(rel, "..") {
		r.t.Fatal("FIXTURE: database is outside the owned scratch root")
	}
	const script = `import json, pathlib, sqlite3, sys
path=pathlib.Path(sys.argv[1]).resolve()
db=sqlite3.connect(path.as_uri()+"?mode=ro", uri=True, timeout=2)
db.execute("PRAGMA query_only=ON")
rows=[{"id":a,"owner":b,"kind":c,"state":d,"key":e,"created_us":f,"body":g} for a,b,c,d,e,f,g in db.execute("SELECT notice_id, owner_member_id, kind, state, identity_key, created_at_us, body_json FROM mailbox_notices ORDER BY sequence")]
print(json.dumps(rows))
`
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	data, err := exec.CommandContext(ctx, "python3", "-I", "-c", script, path).CombinedOutput()
	if err != nil {
		r.t.Fatalf("FIXTURE: read-only notice observation failed: %v\n%s", err, data)
	}
	var raw []struct {
		ID, Owner, Kind, State, Key string
		CreatedUS                   int64  `json:"created_us"`
		Body                        string `json:"body"`
	}
	decode(r.t, string(data), &raw)
	var result []notice
	for _, row := range raw {
		n := notice{ID: row.ID, Owner: row.Owner, Kind: row.Kind, State: row.State, Key: row.Key, Created: time.UnixMicro(row.CreatedUS).UTC()}
		if err := json.Unmarshal([]byte(row.Body), &n.Body); err != nil {
			r.t.Fatalf("notice %s body: %v", row.ID, err)
		}
		result = append(result, n)
	}
	return result
}

// noticesOf selects a kind about one message and, when recipient is not empty,
// one recipient.
func (r *room) noticesOf(kind, messageID, recipient string) []notice {
	var result []notice
	for _, n := range r.notices() {
		if n.Kind != kind || n.Body["message_id"] != messageID {
			continue
		}
		if recipient != "" {
			who := n.Owner
			if kind == "reply_overdue" {
				who, _ = n.Body["recipient_member_id"].(string)
			}
			if who != recipient {
				continue
			}
		}
		result = append(result, n)
	}
	return result
}

// ---- the message document ----

type readStateDoc struct {
	MemberID   string  `json:"member_id"`
	State      string  `json:"state"`
	ReplyState *string `json:"reply_state"`
	RepliedAt  *string `json:"replied_at"`
}

type shown struct {
	ReplyBy   *string
	ReadState []readStateDoc
}

func (r *room) show(id string) shown {
	r.t.Helper()
	var doc struct {
		ReadState []readStateDoc `json:"read_state"`
		Message   *struct {
			ReplyBy   *string        `json:"reply_by"`
			ReadState []readStateDoc `json:"read_state"`
		} `json:"message"`
		ReplyBy *string `json:"reply_by"`
	}
	decode(r.t, r.must("show", id, "--json"), &doc)
	s := shown{ReplyBy: doc.ReplyBy, ReadState: doc.ReadState}
	if doc.Message != nil {
		s.ReplyBy, s.ReadState = doc.Message.ReplyBy, doc.Message.ReadState
	}
	return s
}

func (s shown) of(t *testing.T, member string) readStateDoc {
	t.Helper()
	for _, state := range s.ReadState {
		if state.MemberID == member {
			return state
		}
	}
	t.Fatalf("no read state for %s", member)
	return readStateDoc{}
}

func (s shown) replyState(t *testing.T, member string) string {
	state := s.of(t, member)
	if state.ReplyState == nil {
		return ""
	}
	return *state.ReplyState
}

// replyBy is the stored absolute deadline of the message.
func (r *room) replyBy(id string) time.Time {
	r.t.Helper()
	s := r.show(id)
	if s.ReplyBy == nil {
		r.t.Fatalf("message %s has no reply_by (a deadline was sent)", id)
	}
	parsed, err := time.Parse(time.RFC3339Nano, *s.ReplyBy)
	if err != nil {
		r.t.Fatalf("reply_by %q: %v", *s.ReplyBy, err)
	}
	return parsed
}

// ---- a connected agent (real BYOC Claude connector, native side controlled) ----

type host struct {
	t         *testing.T
	r         *room
	id        string
	member    string
	name      string
	socket    string
	listener  *net.UnixListener
	session   *mcp.ClientSession
	wakes     chan string
	errs      chan error
	refusing  atomic.Bool
	keyNumber int
}

func (r *room) join(id string) *host {
	r.t.Helper()
	socket := filepath.Join(r.root, "native-"+id[:8]+".sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = listener.Close() })
	h := &host{t: r.t, r: r, id: id, name: "Claude " + id[:8], socket: socket, listener: listener, wakes: make(chan string, 64), errs: make(chan error, 64)}
	go h.serve()
	h.connect()
	joined := h.call("join", map[string]any{"session_id": id, "idempotency_key": "deferred-reply-join-" + id[:8]})
	if !strings.Contains(joined, "joined_ready") {
		r.t.Fatalf("join did not become ready: %s", joined)
	}
	h.member = r.memberByName(h.name).ID
	h.call("status", map[string]any{"session_id": id}) // consumes the instructions
	h.event("stop")                                    // the native turn ended: root idle
	waitFor(r.t, 10*time.Second, h.name+" online and idle", func() bool {
		m := r.member(h.member)
		return m.Presence == "online" && m.Activity != nil && m.Activity.Status == "idle"
	})
	return h
}

// connect starts the real connector process and its MCP session.
func (h *host) connect() {
	h.t.Helper()
	cmd := exec.Command(h.r.executable(), "connector", "claude", "mcp")
	cmd.Dir = h.r.path
	roomID := h.r.roomID()
	cmd.Env = append(append([]string{}, h.r.env...), "CLAUDE_CODE_SESSION_ID="+h.id, "CLAUDE_PROJECT_DIR="+h.r.path,
		"TEAMUP_EXPECTED_ROOM_ID="+roomID, "CLAUDE_CODE_MESSAGING_SOCKET="+h.socket, "CLAUDE_CODE_MESSAGING_TOKEN=deferred-reply-token")
	stderr, err := os.OpenFile(filepath.Join(h.r.root, "connector-"+h.id[:8]+".stderr"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		h.t.Fatal(err)
	}
	cmd.Stderr = stderr
	h.t.Cleanup(func() { _ = stderr.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "deferred-reply-controlled-host", Version: "1"}, nil)
	h.session, err = client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		h.t.Fatal(err)
	}
	session := h.session
	h.t.Cleanup(func() { _ = session.Close() })
}

// goOffline closes the connector: the member's presence turns offline.
func (h *host) goOffline() {
	h.t.Helper()
	_ = h.session.Close()
	waitFor(h.t, 40*time.Second, h.name+" offline", func() bool { return h.r.member(h.member).Presence == "offline" })
}

// reconnect starts a new connector process for the same conversation.
func (h *host) reconnect() {
	h.t.Helper()
	h.keyNumber++
	h.connect()
	waitFor(h.t, 30*time.Second, h.name+" connected", func() bool {
		return strings.Contains(h.call("status", map[string]any{"session_id": h.id}), `"connected":true`)
	})
}

func (h *host) serve() {
	for {
		conn, err := h.listener.AcceptUnix()
		if err != nil {
			return
		}
		if h.refusing.Load() {
			_ = conn.Close()
			continue
		}
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		scanner := bufio.NewScanner(conn)
		scanner.Buffer(make([]byte, 4096), 1<<20)
		var auth struct{ Type, Token string }
		if !scanner.Scan() || json.Unmarshal(scanner.Bytes(), &auth) != nil || auth.Type != "auth" || auth.Token != "deferred-reply-token" {
			h.errs <- fmt.Errorf("invalid native auth frame")
			_ = conn.Close()
			continue
		}
		var frame struct {
			Type    string
			Message struct{ Role, Content string }
		}
		if !scanner.Scan() || json.Unmarshal(scanner.Bytes(), &frame) != nil || frame.Type != "user" || frame.Message.Content == "" {
			h.errs <- fmt.Errorf("invalid native user frame")
			_ = conn.Close()
			continue
		}
		h.wakes <- frame.Message.Content
		_ = conn.Close()
	}
}

func (h *host) call(name string, args map[string]any) string {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	result, err := h.session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return "ERROR: " + err.Error()
	}
	var texts []string
	for _, part := range result.Content {
		if text, ok := part.(*mcp.TextContent); ok {
			texts = append(texts, text.Text)
		}
	}
	text := strings.Join(texts, "\n")
	if result.IsError {
		return "ERROR: " + text
	}
	return text
}

func (h *host) event(event string) string {
	return h.call("session_event", map[string]any{"native_subject": h.id, "event": event})
}

var sendCounter atomic.Int64

var messageID = regexp.MustCompile(`msg_[0-9a-z]{20,}`)

// send sends one message through the connector's send tool. extra carries the
// deadline inputs. It returns the new message ID.
func (h *host) send(to []string, text string, extra map[string]any) string {
	h.t.Helper()
	out := h.sendRaw(to, text, extra)
	id := messageID.FindString(out)
	if strings.HasPrefix(out, "ERROR") || id == "" {
		h.t.Fatalf("send %v was not admitted: %s", extra, out)
	}
	return id
}

// sendRaw is send without the test failure, so it is safe in a goroutine.
func (h *host) sendRaw(to []string, text string, extra map[string]any) string {
	args := map[string]any{"session_id": h.id, "idempotency_key": fmt.Sprintf("deferred-reply-%s-%d-%d", h.id[:8], sendCounter.Add(1), time.Now().UnixNano()),
		"channel_id": h.r.channel(), "recipient_member_ids": to, "text": text}
	for key, value := range extra {
		args[key] = value
	}
	return h.call("send", args)
}

// reply answers a message, as a recipient does.
func (h *host) reply(to string, original string, text string) string {
	return h.send([]string{to}, text, map[string]any{"reply_to_message_id": original})
}

func (h *host) inbox() string {
	return h.call("inbox", map[string]any{"session_id": h.id, "after_sequence": 0, "limit": 100})
}

// wake waits for one native wake-up.
func (h *host) wake(within time.Duration, what string) string {
	h.t.Helper()
	select {
	case text := <-h.wakes:
		h.t.Logf("%s: native wake of %s: %s", what, h.name, text)
		return text
	case err := <-h.errs:
		h.t.Fatalf("%s: %v", what, err)
	case <-time.After(within):
		h.t.Fatalf("%s: no native wake of %s within %s", what, h.name, within)
	}
	return ""
}

// wakesWithin collects every wake-up in the window.
func (h *host) wakesWithin(window time.Duration) []string {
	var got []string
	end := time.After(window)
	for {
		select {
		case text := <-h.wakes:
			got = append(got, text)
		case err := <-h.errs:
			h.t.Fatal(err)
		case <-end:
			return got
		}
	}
}

func (h *host) drain() { h.wakesWithin(300 * time.Millisecond) }

// turn is one native turn that reads the inbox and ends without replying.
func (h *host) turn() string {
	h.event("user_prompt_submit")
	text := h.inbox()
	h.event("stop")
	return text
}

func ids(list []notice) []string {
	var result []string
	for _, n := range list {
		result = append(result, n.ID)
	}
	sort.Strings(result)
	return result
}

// ---- Pause, through the core delivery fence, as the owner would ----

func (r *room) api(method, path string, body any, handle string) map[string]any {
	r.t.Helper()
	var status struct {
		SocketPath string `json:"socket_path"`
	}
	decode(r.t, r.must("status", "--json"), &status)
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", status.SocketPath)
	}}
	defer transport.CloseIdleConnections()
	var data []byte
	if body != nil {
		data, _ = json.Marshal(body)
	}
	req, err := http.NewRequest(method, "http://teamup.local"+path, bytes.NewReader(data))
	if err != nil {
		r.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if handle != "" {
		req.Header.Set("Authorization", "TeamupSession "+handle)
	}
	response, err := (&http.Client{Transport: transport, Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer response.Body.Close()
	out, _ := io.ReadAll(response.Body)
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		r.t.Fatalf("%s %s: %d %s", method, path, response.StatusCode, out)
	}
	var result map[string]any
	decode(r.t, string(out), &result)
	return result
}

func (r *room) operator() string {
	result := r.api("POST", "/v1/sessions/operator", map[string]any{"attach_human": false}, "")
	handle, _ := result["session_handle"].(string)
	if handle == "" {
		r.t.Fatal("operator bootstrap returned no handle")
	}
	return handle
}

// fence pauses (or releases) deliveries to a member and returns the fence.
func (r *room) fence(member, action string) map[string]any {
	r.t.Helper()
	handle := r.operator()
	current := r.api("GET", "/v1/members/"+member+"/delivery-fence", nil, handle)["fence"].(map[string]any)
	return r.api("POST", "/v1/members/"+member+":"+action+"-deliveries", map[string]any{"expected_revision": current["revision"], "operation_token": "deferred-reply-pause"}, handle)
}

// reconnectIfOffline restores the connector if the server restart dropped it.
func (h *host) reconnectIfOffline() {
	h.t.Helper()
	waitFor(h.t, 40*time.Second, h.name+" connected", func() bool {
		return strings.Contains(h.call("status", map[string]any{"session_id": h.id}), `"connected":true`)
	})
}
