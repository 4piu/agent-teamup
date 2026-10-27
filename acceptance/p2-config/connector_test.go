//go:build acceptance

package p2config

import (
	"bufio"
	"context"
	"encoding/json"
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

// values collects every value of key anywhere in a JSON document.
func values(text, key string) []any {
	var doc any
	if json.Unmarshal([]byte(text), &doc) != nil {
		return nil
	}
	var out []any
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, child := range x {
				if k == key {
					out = append(out, child)
				}
				walk(child)
			}
		case []any:
			for _, child := range x {
				walk(child)
			}
		}
	}
	walk(doc)
	return out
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

// C-10, read through a real tool result: the next render uses excerpt_bytes
// without a restart, and the next send uses max_message_bytes.
func TestC10RenderUsesLiveExcerptBytes(t *testing.T) {
	f := newFixture(t)
	f.must("connector", "claude", "install")
	f.resetConfig(settingsWith("excerpt_bytes", "100"))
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
	longest := func(box string) int {
		best := 0
		for _, v := range values(box, "excerpt") {
			if s, ok := v.(string); ok && len(s) > best {
				best = len(s)
			}
		}
		return best
	}
	if r := send(strings.Repeat("a", 2000)); r.Status >= 300 {
		t.Fatalf("send: %d %s", r.Status, r.Body)
	}
	before := longest(host.inbox())
	if before == 0 || before > 100+64 {
		t.Fatalf("with excerpt_bytes 100 the rendered excerpt is %d bytes", before)
	}
	doc := f.doc(handle)
	if r := f.put(handle, "settings", doc.Revision, map[string]any{"excerpt_bytes": 600}); r.Status != 200 {
		t.Fatalf("write: %d %s", r.Status, r.Body)
	}
	if r := send(strings.Repeat("b", 2000)); r.Status >= 300 {
		t.Fatalf("send after write: %d %s", r.Status, r.Body)
	}
	after := longest(host.inbox())
	if after <= before || after > 600+64 {
		t.Fatalf("after excerpt_bytes 600 without restart the rendered excerpt is %d bytes (was %d)", after, before)
	}
}

// C-11, read through a real tool result: a hand edit plus reload bumps the
// revision by one and the next tool result carries it with the new text.
func TestC11NextToolResultCarriesTheRevision(t *testing.T) {
	f := newFixture(t)
	f.must("connector", "claude", "install")
	f.resetConfig(settingsWith())
	f.up()
	handle := f.operator()
	host := f.startClaude()
	host.call("status", map[string]any{"session_id": claudeSessionID}) // consumes the instructions seen so far
	var before struct {
		Revision int `json:"revision"`
	}
	f.do("GET", "/v1/room/instructions", handle, nil).decode(t, &before)

	f.writeConfig("instructions/room.md", "Bounded requests only.\nÜñî ✓\n")
	f.must("config", "reload")
	result := host.call("status", map[string]any{"session_id": claudeSessionID})
	if !strings.Contains(result, "Bounded requests only.") {
		t.Fatalf("the next tool result lacks the new instruction text:\n%s", result)
	}
	found := false
	for _, v := range values(result, "revision") {
		if n, ok := v.(float64); ok && int(n) == before.Revision+1 {
			found = true
		}
	}
	if !found {
		t.Fatalf("the next tool result does not carry revision %d:\n%s", before.Revision+1, result)
	}
	if again := host.call("status", map[string]any{"session_id": claudeSessionID}); strings.Contains(again, "Bounded requests only.") {
		t.Fatalf("an already presented instruction was presented twice:\n%s", again)
	}
}
