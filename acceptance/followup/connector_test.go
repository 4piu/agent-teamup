//go:build acceptance

package followup

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A model-free controlled Claude host, as in the room-settings and room-configuration cases: the
// real `teamup connector claude mcp` server is driven over stdio by an MCP
// client that plays the host, and a unix socket stands in for Claude's native
// message intake. No model, credential or native application is involved.
type claudeHost struct {
	t       *testing.T
	f       *fixture
	session *mcp.ClientSession
	pid     int
	id      string
	stderr  string
	wakes   chan string
}

func (f *fixture) startClaude(sessionID string) *claudeHost {
	return f.startClaudeWith(f.executable(), sessionID)
}

// startClaudeWith runs the connector from an explicit core build.
func (f *fixture) startClaudeWith(exe, sessionID string) *claudeHost {
	f.t.Helper()
	tag := sprintf("%s-%d", sessionID[:8], atomic.AddUint64(&hostCounter, 1))
	short, err := os.MkdirTemp("", "fu-n-")
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = os.RemoveAll(short) })
	socket := filepath.Join(short, "n.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = listener.Close() })
	h := &claudeHost{t: f.t, f: f, id: sessionID, wakes: make(chan string, 64), stderr: filepath.Join(f.root, "connector-"+tag+".stderr")}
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
			if scanner.Scan() && json.Unmarshal(scanner.Bytes(), &auth) == nil && auth.Token == "connector-fixture-token" && scanner.Scan() {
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
	cmd := exec.Command(exe, "connector", "claude", "mcp")
	cmd.Dir = f.project
	cmd.Env = append(append([]string{}, f.env...), "CLAUDE_CODE_SESSION_ID="+sessionID, "CLAUDE_PROJECT_DIR="+f.project,
		"TEAMUP_EXPECTED_ROOM_ID="+f.projectID(), "CLAUDE_CODE_MESSAGING_SOCKET="+socket, "CLAUDE_CODE_MESSAGING_TOKEN=connector-fixture-token")
	errFile, err := os.Create(h.stderr)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = errFile.Close() })
	cmd.Stderr = errFile
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "fu-controlled-host", Version: "1"}, nil)
	if h.session, err = client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil); err != nil {
		f.t.Fatalf("fixture precondition: connect to the connector's MCP server: %v", err)
	}
	h.pid = cmd.Process.Pid
	f.t.Cleanup(func() { _ = h.session.Close() })
	return h
}

// try calls a connector tool and returns its text and whether it was an error
// result. Transport failures are fatal.
func (h *claudeHost) try(name string, args map[string]any) (string, bool) {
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
	return strings.Join(texts, "\n"), result.IsError
}

func (h *claudeHost) join(key string) {
	h.t.Helper()
	text, isErr := h.try("join", map[string]any{"session_id": h.id, "idempotency_key": key})
	if isErr || !strings.Contains(text, "joined_ready") {
		h.t.Fatalf("fixture precondition: join did not become ready: %s", text)
	}
}

func (h *claudeHost) inbox() (string, bool) {
	return h.try("inbox", map[string]any{"session_id": h.id, "after_sequence": 0, "limit": 100})
}

func (h *claudeHost) log() string {
	data, _ := os.ReadFile(h.stderr)
	return string(data)
}

var hostCounter uint64
