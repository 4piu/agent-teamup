package acp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// scriptedPeer is a Controller whose stdin is a recording buffer and whose
// answers a test function supplies, with no child process: the seams are
// about what is written and how a recorded answer is read.
type scriptedPeer struct {
	*Controller
	mu    sync.Mutex
	lines []string
}

type peerWriter struct {
	peer    *scriptedPeer
	answer  func(method string, params json.RawMessage) (result any, fault *rpcError, before []string)
	partial bytes.Buffer
}

func (w *peerWriter) Close() error { return nil }
func (w *peerWriter) Write(data []byte) (int, error) {
	w.partial.Write(data)
	for {
		line, err := w.partial.ReadString('\n')
		if err != nil {
			w.partial.WriteString(line)
			break
		}
		line = strings.TrimSuffix(line, "\n")
		w.peer.mu.Lock()
		w.peer.lines = append(w.peer.lines, line)
		w.peer.mu.Unlock()
		var message envelope
		if json.Unmarshal([]byte(line), &message) != nil || message.Method == "" || len(message.ID) == 0 || w.answer == nil {
			continue
		}
		result, fault, before := w.answer(message.Method, message.Params)
		c := w.peer.Controller
		// Frames before the answer reach readLoop's record path first.
		for _, frame := range before {
			c.recordUpdate(json.RawMessage(frame))
		}
		var id int64
		_ = json.Unmarshal(message.ID, &id)
		c.mu.Lock()
		pending := c.pending[id]
		c.mu.Unlock()
		if pending == nil {
			continue
		}
		if fault != nil {
			pending <- response{fault: fault, updates: c.delivered}
		} else {
			pending <- response{result: mustJSON(result), updates: c.delivered}
		}
	}
	return len(data), nil
}

func newScriptedPeer(update func(json.RawMessage), permission func(json.RawMessage) string, answer func(string, json.RawMessage) (any, *rpcError, []string)) *scriptedPeer {
	peer := &scriptedPeer{}
	peer.Controller = &Controller{
		nextID: 1, pending: map[int64]chan response{}, done: make(chan struct{}), wait: make(chan error, 1),
		faulted: make(chan struct{}), tasks: map[string]*PromptTask{}, update: update, permissionAnswer: permission,
		idle: make(chan struct{}),
	}
	peer.Controller.stdin = &peerWriter{peer: peer, answer: answer}
	return peer
}

func (p *scriptedPeer) written() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.lines...)
}

const stdioSession = "7feb2913-9f4c-49f3-a328-1a8f1dc67fbd"

func TestLoadSessionStdioWritesRecordedShapeAndCountsReplay(t *testing.T) {
	working := t.TempDir()
	var delivered int
	peer := newScriptedPeer(func(json.RawMessage) { delivered++ }, nil, func(method string, _ json.RawMessage) (any, *rpcError, []string) {
		frame := `{"sessionId":"` + stdioSession + `","update":{"sessionUpdate":"user_message_chunk"}}`
		return map[string]any{
			"models": map[string]any{"currentModelId": "gemini-4-hydrogen-high"},
			"modes":  map[string]any{"currentModeId": "default"},
		}, nil, []string{frame, frame}
	})
	program := filepath.Join(working, "teamup-core")
	servers := []StdioMCPServer{{Name: "teamup", Command: program, Args: []string{"connector", "antigravity"}, Env: []EnvVar{{Name: "TEAMUP_MANAGED_SUBJECT", Value: "antigravity:x"}}}}
	session, err := peer.LoadSessionStdio(testContext(t), working, stdioSession, servers)
	if err != nil {
		t.Fatal(err)
	}
	if session.ID != stdioSession || session.Replayed != 2 || delivered != 2 || session.Models["currentModelId"] != "gemini-4-hydrogen-high" || session.Modes["currentModeId"] != "default" {
		t.Fatalf("session=%#v delivered=%d", session, delivered)
	}
	lines := peer.written()
	if len(lines) != 1 {
		t.Fatalf("lines=%v", lines)
	}
	want := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"session/load","params":{"cwd":%q,"mcpServers":[{"name":"teamup","command":%q,"args":["connector","antigravity"],"env":[{"name":"TEAMUP_MANAGED_SUBJECT","value":"antigravity:x"}]}],"sessionId":"%s"}}`, working, program, stdioSession)
	if lines[0] != want {
		t.Fatalf("written:\n%s\nwant:\n%s", lines[0], want)
	}
	if strings.Contains(lines[0], `"type"`) {
		t.Fatal("stdio entry carries a type field")
	}
}

func TestLoadSessionStdioRefusesInvalidBeforeWriting(t *testing.T) {
	working := t.TempDir()
	program := filepath.Join(working, "app")
	nine := make([]StdioMCPServer, 9)
	for i := range nine {
		nine[i] = StdioMCPServer{Name: fmt.Sprint("s", i), Command: program}
	}

	for name, servers := range map[string][]StdioMCPServer{
		"relative command": {{Name: "t", Command: "teamup-core"}},
		"bad env name":     {{Name: "t", Command: program, Env: []EnvVar{{Name: "lower", Value: "x"}}}},
		"repeated env":     {{Name: "t", Command: program, Env: []EnvVar{{Name: "A", Value: "x"}, {Name: "A", Value: "y"}}}},
		"line break arg":   {{Name: "t", Command: program, Args: []string{"a\nb"}}},
		"line break env":   {{Name: "t", Command: program, Env: []EnvVar{{Name: "A", Value: "a\rb"}}}},
		"nine servers":     nine,
		"duplicate name":   {{Name: "t", Command: program}, {Name: "t", Command: program}},
		"empty name":       {{Name: "", Command: program}},
	} {
		t.Run(name, func(t *testing.T) {
			peer := newScriptedPeer(nil, nil, nil)
			if _, err := peer.LoadSessionStdio(testContext(t), working, stdioSession, servers); err == nil {
				t.Fatal("invalid request succeeded")
			}
			if lines := peer.written(); len(lines) != 0 {
				t.Fatalf("wrote %v", lines)
			}
		})
	}
}

func TestLoadSessionStdioRemoteErrorIsOutcomeUnknown(t *testing.T) {
	peer := newScriptedPeer(nil, nil, func(string, json.RawMessage) (any, *rpcError, []string) {
		return nil, &rpcError{Code: -32002, Message: "Session not found: " + stdioSession}, nil
	})
	_, err := peer.LoadSessionStdio(testContext(t), t.TempDir(), stdioSession, nil)
	failure, ok := AsControllerError(err)
	if !ok || failure.Kind != ErrorRemote || failure.Code != -32002 || !failure.OutcomeUnknown {
		t.Fatalf("err=%#v", err)
	}
}

func TestPermissionAnswerSelectsAndEchoesStringID(t *testing.T) {
	request := func(id string) envelope {
		return envelope{JSONRPC: "2.0", ID: json.RawMessage(id), Method: "session/request_permission", Params: json.RawMessage(`{"options":[{"optionId":"allow","kind":"allow_once"}]}`)}
	}
	for name, tc := range map[string]struct {
		answer func(json.RawMessage) string
		want   string
	}{
		"allow":     {func(json.RawMessage) string { return "allow" }, `{"jsonrpc":"2.0","id":"1","result":{"outcome":{"outcome":"selected","optionId":"allow"}}}`},
		"empty":     {func(json.RawMessage) string { return "" }, `{"jsonrpc":"2.0","id":"1","result":{"outcome":{"outcome":"cancelled"}}}`},
		"no answer": {nil, `{"jsonrpc":"2.0","id":"1","result":{"outcome":{"outcome":"cancelled"}}}`},
	} {
		t.Run(name, func(t *testing.T) {
			peer := newScriptedPeer(nil, tc.answer, nil)
			peer.Controller.handleRequest(request(`"1"`))
			lines := peer.written()
			if len(lines) != 1 || lines[0] != tc.want {
				t.Fatalf("written=%v want %s", lines, tc.want)
			}
		})
	}
}

func catalogAnswer(rows []map[string]string) func(string, json.RawMessage) (any, *rpcError, []string) {
	return func(method string, params json.RawMessage) (any, *rpcError, []string) {
		return map[string]any{"sessions": rows}, nil, nil
	}
}

func catalogRows(n int, folders ...string) []map[string]string {
	rows := make([]map[string]string, n)
	for i := range rows {
		rows[i] = map[string]string{
			"sessionId": fmt.Sprintf("%08x-0000-4000-8000-%012x", i+1, i+1),
			"cwd":       folders[i%len(folders)], "title": fmt.Sprint("t", i), "updatedAt": "2026-11-29T01:08:50Z",
		}
	}
	return rows
}

func TestListSessionCatalogAcceptsRowsOfOtherFolders(t *testing.T) {
	working, other := t.TempDir(), t.TempDir()
	peer := newScriptedPeer(nil, nil, catalogAnswer(catalogRows(108, working, other)))
	rows, err := peer.ListSessionCatalog(testContext(t), working)
	if err != nil || len(rows) != 108 || rows[0].CWD != working || rows[1].CWD != other {
		t.Fatalf("rows=%d err=%v", len(rows), err)
	}
	if lines := peer.written(); len(lines) != 1 || !strings.Contains(lines[0], fmt.Sprintf(`"params":{"cwd":%q}`, working)) {
		t.Fatalf("written=%v", lines)
	}
}

func TestForeignFolderRowIsRefusedByPageAndListButAcceptedByCatalog(t *testing.T) {
	working := t.TempDir()
	rows := catalogRows(2, working, t.TempDir())
	if got, err := newScriptedPeer(nil, nil, catalogAnswer(rows)).ListSessionCatalog(testContext(t), working); err != nil || len(got) != 2 {
		t.Fatalf("catalog rows=%d err=%v", len(got), err)
	}
	if _, err := newScriptedPeer(nil, nil, catalogAnswer(rows)).ListSessionPage(testContext(t), working, nil); err == nil {
		t.Fatal("ListSessionPage accepted a row of another folder")
	}
	if _, err := newScriptedPeer(nil, nil, catalogAnswer(rows)).ListSessions(testContext(t), working); err == nil {
		t.Fatal("ListSessions accepted a row of another folder")
	}
}

func TestListSessionCatalogRefusesBadRows(t *testing.T) {
	working := t.TempDir()
	relative := catalogRows(2, working)
	relative[1]["cwd"] = "relative/dir"
	repeated := catalogRows(2, working)
	repeated[1]["sessionId"] = repeated[0]["sessionId"]
	badID := catalogRows(1, working)
	badID[0]["sessionId"] = "not-a-uuid"
	for name, rows := range map[string][]map[string]string{"relative cwd": relative, "repeated id": repeated, "bad id": badID} {
		t.Run(name, func(t *testing.T) {
			peer := newScriptedPeer(nil, nil, catalogAnswer(rows))
			if _, err := peer.ListSessionCatalog(testContext(t), working); err == nil {
				t.Fatal("bad catalog accepted")
			}
		})
	}
	peer := newScriptedPeer(nil, nil, catalogAnswer(catalogRows(10001, working)))
	if _, err := peer.ListSessionCatalog(testContext(t), working); err == nil {
		t.Fatal("over-bound catalog accepted")
	}
	if _, err := peer.ListSessionCatalog(testContext(t), "relative"); err == nil {
		t.Fatal("relative cwd accepted")
	}
}
