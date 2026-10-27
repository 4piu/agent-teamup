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
	send := func(text string) (string, int) { return f.sendCLI(channels.Channels[0].ID, member, text) }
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
	if out, code := send(strings.Repeat("a", 2000)); code != 0 {
		t.Fatalf("send (exit %d):\n%s", code, out)
	}
	if n, marker := renderedBody(host.inbox(), 'a', 2000); n != 100 || !marker {
		t.Fatalf("with excerpt_bytes 100 the rendered body is %d bytes (marker %v), want 100 and the marker", n, marker)
	}
	doc := f.doc(handle)
	if r := f.put(handle, "settings", doc.Revision, map[string]any{"excerpt_bytes": 600}); r.Status != 200 {
		t.Fatalf("write: %d %s", r.Status, r.Body)
	}
	wrote := time.Now() // the PUT's success response
	if out, code := send(strings.Repeat("b", 2000)); code != 0 {
		t.Fatalf("send after write (exit %d):\n%s", code, out)
	}
	// A8, fixed in advance: one render every 250 ms from the PUT response
	// until 5 s, every sample recorded. The sequence must be zero or more
	// 100-byte renders, then 600-byte renders through the end of the window,
	// each with the excerpt marker. At least one 600 must appear by 5 s. A 100
	// after a 600, any third length, or a missing marker fails. The window is
	// never extended.
	const bound = 5 * time.Second
	// The send above consumed part of the same 5 s budget; the schedule is
	// relative to the PUT response and is never restarted. A bad sample (a
	// third length or a missing marker) ends the polling at once.
	var samples []renderSample
	for scheduled := time.Duration(0); ; scheduled += 250 * time.Millisecond {
		if wait := scheduled - time.Since(wrote); wait > 0 {
			time.Sleep(wait)
		}
		started := time.Since(wrote)
		if started > bound {
			break
		}
		n, marker := renderedBody(host.inbox(), 'b', 2000)
		samples = append(samples, renderSample{scheduled: scheduled, at: started, n: n, marker: marker})
		if _, failure, _ := renderOrder(samples, bound); failure != "" && (!marker || (n != 100 && n != 600)) {
			break
		}
	}
	first600, failure, trace := renderOrder(samples, bound)
	t.Logf("C-10 render samples (every 250 ms from the PUT response): %v", trace)
	if failure != "" {
		t.Fatalf("A8 ordering oracle: %s\nsamples: %v", failure, trace)
	}
	t.Logf("C-10 render first reached 600 bytes at %s", first600)
}

// C-11, read through real tool results, per the connector's rendering
// (developer facts msg_vzkyvwywz756mndkjpnze75y0w): `read_instructions
// {room:true}` returns one text block, the JSON
// {"room_instructions":{...,"text":T,"revision":N,...},"guidance":...}; the next
// decorated tool result after a change carries
// "<base>\n\n# Room instructions\n<that same JSON>" once, with the revision.
func TestC11NextToolResultCarriesTheRevision(t *testing.T) {
	f := newFixture(t)
	f.must("connector", "claude", "install")
	f.resetConfig(settingsWith())
	f.up()
	host := f.startClaude()
	host.call("status", map[string]any{"session_id": claudeSessionID}) // consumes what is pending
	before := host.roomPolicy()

	const text = "Bounded requests only.\nÜñî ✓\n"
	f.writeConfig("instructions/room.md", text)
	f.must("config", "reload")
	result := host.call("status", map[string]any{"session_id": claudeSessionID})
	const marker = "\n\n# Room instructions\n"
	at := strings.Index(result, marker)
	if at < 0 {
		t.Fatalf("the next tool result carries no `# Room instructions` block (a pending-update hint is a different outcome):\n%s", result)
	}
	presented, err := decodeRoomPolicy(result[at+len(marker):])
	if err != nil {
		t.Fatalf("the presented block is not the room policy JSON: %v\n%s", err, result[at:])
	}
	if presented.Revision != before.Revision+1 || presented.Text != text {
		t.Fatalf("presented policy revision %d text %q, want revision %d text %q", presented.Revision, presented.Text, before.Revision+1, text)
	}
	if read := host.roomPolicy(); read.Revision != presented.Revision || read.Text != text {
		t.Fatalf("explicit read after the change: %+v, presented %+v", read, presented)
	}
	if again := host.call("status", map[string]any{"session_id": claudeSessionID}); strings.Contains(again, marker) {
		t.Fatalf("an already presented instruction was presented twice:\n%s", again)
	}
}

type roomPolicy struct {
	Text     string `json:"text"`
	Revision int64  `json:"revision"`
}

// decodeRoomPolicy decodes the room policy JSON block (a leading JSON value;
// anything after it, such as other decoration, is ignored).
func decodeRoomPolicy(block string) (roomPolicy, error) {
	var doc struct {
		RoomInstructions *struct {
			Text     *string `json:"text"`
			Revision *int64  `json:"revision"`
		} `json:"room_instructions"`
	}
	if err := json.NewDecoder(strings.NewReader(strings.TrimPrefix(block, "[oversized result: exceeds max_tool_result_bytes; returned whole]\n"))).Decode(&doc); err != nil {
		return roomPolicy{}, err
	}
	if doc.RoomInstructions == nil || doc.RoomInstructions.Text == nil || doc.RoomInstructions.Revision == nil {
		return roomPolicy{}, fmt.Errorf("room_instructions lacks text or revision")
	}
	return roomPolicy{Text: *doc.RoomInstructions.Text, Revision: *doc.RoomInstructions.Revision}, nil
}

// roomPolicy reads the whole room policy through the connector's own tool.
func (h *claudeHost) roomPolicy() roomPolicy {
	h.t.Helper()
	out := h.call("read_instructions", map[string]any{"session_id": claudeSessionID, "room": true})
	policy, err := decodeRoomPolicy(out)
	if err != nil {
		h.t.Fatalf("read_instructions room:true is not the room policy JSON: %v\n%s", err, out)
	}
	return policy
}

type renderSample struct {
	scheduled time.Duration // the planned offset from the PUT response
	at        time.Duration // when the render actually started
	n         int
	marker    bool
}

// renderOrder applies the A8 ordering oracle to the samples: zero or more
// 100-byte renders, then 600-byte renders to the end; at least one 600; no 100
// after a 600; no third length; every sample has the marker. It returns the
// time of the first 600 (-1 if none), the first failure ("" if none) and the
// trace of every sample.
func renderOrder(samples []renderSample, bound time.Duration) (time.Duration, string, []string) {
	first600 := time.Duration(-1)
	var failure string
	var trace []string
	for _, sm := range samples {
		trace = append(trace, fmt.Sprintf("sched=%dms actual=%dms %dB marker=%v", sm.scheduled.Milliseconds(), sm.at.Milliseconds(), sm.n, sm.marker))
		switch {
		case !sm.marker:
			if failure == "" {
				failure = fmt.Sprintf("sample at %s has no excerpt marker", sm.at)
			}
		case sm.n == 600:
			if first600 < 0 {
				first600 = sm.at
			}
		case sm.n == 100:
			if first600 >= 0 && failure == "" {
				failure = fmt.Sprintf("the render went back to 100 bytes at %s after reaching 600 at %s", sm.at, first600)
			}
		default:
			if failure == "" {
				failure = fmt.Sprintf("sample at %s rendered %d bytes, neither the old 100 nor the new 600", sm.at, sm.n)
			}
		}
	}
	if failure == "" && first600 < 0 {
		failure = fmt.Sprintf("600 bytes did not appear within %s of the write", bound)
	}
	return first600, failure, trace
}
