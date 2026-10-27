//go:build acceptance

package p2config

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A model-free controlled Claude host, as in AT-188: the real
// `teamup connector claude mcp` server is driven over stdio by an MCP client
// that plays the host, and a unix socket stands in for Claude's native message
// intake. It lets C-10 and C-11 read a real tool result (excerpt size, the
// instruction revision) with no model, credential or native application.

const claudeSessionID = "2c8e0f3a-5b1d-4e6f-8a7b-9c0d1e2f3a4b"

type claudeHost struct {
	t       *testing.T
	f       *fixture
	session *mcp.ClientSession
	wakes   chan string
}

func (f *fixture) startClaude() *claudeHost {
	f.t.Helper()
	socket := filepath.Join(f.root, "native.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = listener.Close() })
	h := &claudeHost{t: f.t, f: f, wakes: make(chan string, 64)}
	go func() {
		for {
			conn, err := listener.AcceptUnix()
			if err != nil {
				return
			}
			_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
			scanner := bufio.NewScanner(conn)
			scanner.Buffer(make([]byte, 4096), 1<<20)
			var auth struct{ Type, Token string }
			if scanner.Scan() && json.Unmarshal(scanner.Bytes(), &auth) == nil && auth.Token == "p2-token" && scanner.Scan() {
				var frame struct {
					Message struct{ Content string }
				}
				if json.Unmarshal(scanner.Bytes(), &frame) == nil {
					h.wakes <- frame.Message.Content
				}
			}
			_ = conn.Close()
		}
	}()
	var status struct {
		ProjectID string `json:"project_id"`
	}
	if err := json.Unmarshal([]byte(f.must("server", "status", "--json")), &status); err != nil || status.ProjectID == "" {
		f.t.Fatalf("server status has no project_id: %v", err)
	}
	cmd := exec.Command(f.executable(), "connector", "claude", "mcp")
	cmd.Dir = f.project
	cmd.Env = append(append([]string{}, f.env...), "CLAUDE_CODE_SESSION_ID="+claudeSessionID, "CLAUDE_PROJECT_DIR="+f.project,
		"TEAMUP_EXPECTED_ROOM_ID="+status.ProjectID, "CLAUDE_CODE_MESSAGING_SOCKET="+socket, "CLAUDE_CODE_MESSAGING_TOKEN=p2-token")
	stderr, err := os.Create(filepath.Join(f.root, "connector.stderr"))
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = stderr.Close() })
	cmd.Stderr = stderr
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "p2-controlled-host", Version: "1"}, nil)
	if h.session, err = client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil); err != nil {
		f.t.Fatalf("fixture precondition: connect to the connector's MCP server: %v", err)
	}
	f.t.Cleanup(func() { _ = h.session.Close() })
	if joined := h.call("join", map[string]any{"session_id": claudeSessionID, "idempotency_key": "p2-join"}); !strings.Contains(joined, "joined_ready") {
		f.t.Fatalf("fixture precondition: join did not become ready: %s", joined)
	}
	return h
}

func (h *claudeHost) call(name string, args map[string]any) string {
	h.t.Helper()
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
	if result.IsError {
		h.t.Fatalf("%s: %s", name, strings.Join(texts, "\n"))
	}
	return strings.Join(texts, "\n")
}

func (h *claudeHost) inbox() string {
	return h.call("inbox", map[string]any{"session_id": claudeSessionID, "after_sequence": 0, "limit": 100})
}

func (f *fixture) claudeMember() string {
	f.t.Helper()
	var page struct {
		Members []struct {
			ID          string `json:"id"`
			DisplayName string `json:"display_name"`
			Kind        string `json:"kind"`
		} `json:"members"`
	}
	handle := f.operator()
	f.do("GET", "/v1/members", handle, nil).decode(f.t, &page)
	for _, m := range page.Members {
		if m.Kind == "agent" {
			return m.ID
		}
	}
	f.t.Fatalf("no agent member after join: %+v", page)
	return ""
}

// C-10, read through a real tool result: the next rendered inbox excerpt has
// exactly excerpt_bytes bytes without a restart (the renderer cuts at that
// size and marks the message `[excerpt: true, N bytes in full; ...]`).
func TestC10RenderUsesLiveExcerptBytes(t *testing.T) {
	f := newFixture(t)
	f.must("connector", "claude", "install")
	f.resetConfig(settingsWith("excerpt_bytes", "100", "max_message_bytes", "4096"))
	f.up()
	handle := f.operator()
	host := f.startClaude()
	member := f.claudeMember()
	var channels struct {
		Channels []struct{ ID string } `json:"channels"`
	}
	f.do("GET", "/v1/channels", handle, nil).decode(t, &channels)
	send := func(text string) apiResult {
		return f.do("POST", "/v1/messages", handle, map[string]any{"channel_id": channels.Channels[0].ID, "recipient_member_ids": []string{member},
			"content": map[string]any{"format": "text/plain", "text": text}})
	}
	// renderedBody returns the length of the line made only of letter c in the
	// rendered inbox, and whether the excerpt marker names the full size.
	renderedBody := func(box string, c byte, full int) (int, bool) {
		length, marker := 0, strings.Contains(box, fmt.Sprintf("[excerpt: true, %d bytes in full;", full))
		for _, line := range strings.Split(box, "\n") {
			if line != "" && strings.Trim(line, string(c)) == "" && len(line) > length {
				length = len(line)
			}
		}
		return length, marker
	}
	if r := send(strings.Repeat("a", 2000)); r.Status >= 300 {
		t.Fatalf("send: %d %s", r.Status, r.Body)
	}
	if n, marker := renderedBody(host.inbox(), 'a', 2000); n != 100 || !marker {
		t.Fatalf("with excerpt_bytes 100 the rendered body is %d bytes (marker %v), want 100 and the marker", n, marker)
	}
	doc := f.doc(handle)
	if r := f.put(handle, "settings", doc.Revision, map[string]any{"excerpt_bytes": 600}); r.Status != 200 {
		t.Fatalf("write: %d %s", r.Status, r.Body)
	}
	if r := send(strings.Repeat("b", 2000)); r.Status >= 300 {
		t.Fatalf("send after write: %d %s", r.Status, r.Body)
	}
	if n, marker := renderedBody(host.inbox(), 'b', 2000); n != 600 || !marker {
		t.Fatalf("after excerpt_bytes 600, without restart, the rendered body is %d bytes (marker %v), want 600 and the marker", n, marker)
	}
}

// C-11, read through real tool results: after a hand edit plus reload the
// room policy the connector reads (`read_instructions` with room:true,
// structured output) has the new text and revision+1, and the next ordinary
// tool result presents the new text once.
func TestC11NextToolResultCarriesTheRevision(t *testing.T) {
	f := newFixture(t)
	f.must("connector", "claude", "install")
	f.resetConfig(settingsWith())
	f.up()
	host := f.startClaude()
	host.call("status", map[string]any{"session_id": claudeSessionID}) // consumes what is pending
	before := host.roomPolicy()

	f.writeConfig("instructions/room.md", "Bounded requests only.\nÜñî ✓\n")
	f.must("config", "reload")
	result := host.call("status", map[string]any{"session_id": claudeSessionID})
	if !strings.Contains(result, "Bounded requests only.") {
		t.Fatalf("the next tool result lacks the new instruction text:\n%s", result)
	}
	after := host.roomPolicy()
	if after.Revision != before.Revision+1 || after.Text != "Bounded requests only.\nÜñî ✓\n" {
		t.Fatalf("room policy read through the connector: revision %d->%d text %q", before.Revision, after.Revision, after.Text)
	}
	if again := host.call("status", map[string]any{"session_id": claudeSessionID}); strings.Contains(again, "Bounded requests only.") {
		t.Fatalf("an already presented instruction was presented twice:\n%s", again)
	}
}

type roomPolicy struct {
	Text     string `json:"text"`
	Revision int64  `json:"revision"`
}

// roomPolicy reads the whole room policy through the connector's own tool and
// decodes its structured result; a missing structured result is a fixture
// failure, not a product finding.
func (h *claudeHost) roomPolicy() roomPolicy {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	result, err := h.session.CallTool(ctx, &mcp.CallToolParams{Name: "read_instructions", Arguments: map[string]any{"session_id": claudeSessionID, "room": true}})
	if err != nil || result.IsError {
		h.t.Fatalf("fixture precondition: read_instructions room:true: %v %+v", err, result)
	}
	data, err := json.Marshal(result.StructuredContent)
	if err != nil || result.StructuredContent == nil {
		h.t.Fatalf("fixture precondition: read_instructions returned no structured content: %+v", result)
	}
	var policy struct {
		Text     *string `json:"text"`
		Revision *int64  `json:"revision"`
	}
	if json.Unmarshal(data, &policy) != nil || policy.Text == nil || policy.Revision == nil {
		h.t.Fatalf("fixture precondition: read_instructions structured result lacks text and revision: %s", data)
	}
	return roomPolicy{Text: *policy.Text, Revision: *policy.Revision}
}
