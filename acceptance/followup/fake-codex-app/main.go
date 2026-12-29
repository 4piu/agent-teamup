//go:build acceptance

// fake-codex-app stands in for `codex` as the host's codex_binary in TURNFAIL
// It is model-free and reads no real Codex home. Run as
// `codex app-server --listen unix://<path>` it listens on that socket, speaks
// WebSocket like the real app-server, and serves every request from the
// repository's conformance fixture (`fixture-codex-app-server`, started as a
// child beside this executable). The fixture's `turn/start` scenario
// (`$CODEX_HOME/scenario.json`: `fail_unauthorized`, `fail_server_overloaded`,
// `complete`) decides each turn's outcome.
//
// The fixture lacks three requests the host makes; this wrapper answers them:
//   - thread/archive, thread/delete: `{}` (recorded in `app-calls.jsonl` beside
//     this executable, so a case can see a deleted setup thread);
//   - account/rateLimits/read: a JSON-RPC error whose message is the recorded 401
//     text when the file `usage-401` sits beside this executable, otherwise a
//     plain "not available" error; or, when the file `usage-signedout` sits beside
//     it, the signed-out shape recorded 2026-11-19 (SIGNEDOUT): JSON-RPC -32600
//     `codex account authentication required to read rate limits`.
//
// `--version` prints a version line; any other invocation exits 0.
package main

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const recorded401 = "failed to fetch codex rate limits: GET https://chatgpt.com/backend-api/wham/usage failed: 401 Unauthorized; content-type=text/plain; body={\"error\":{\"message\":\"Encountered invalidated oauth token for user, failing request\",\"code\":\"token_revoked\"},\"status\":401}"

func main() {
	args := os.Args[1:]
	for _, a := range args {
		if a == "--version" {
			os.Stdout.WriteString("codex-cli 0.169.0\n")
			return
		}
	}
	var front string
	for i, a := range args {
		if a == "--listen" && i+1 < len(args) && strings.HasPrefix(args[i+1], "unix://") {
			front = strings.TrimPrefix(args[i+1], "unix://")
		}
	}
	if front == "" {
		return
	}
	self, _ := os.Executable()
	dir := filepath.Dir(self)
	ln, err := net.Listen("unix", front)
	if err != nil {
		os.Exit(96)
	}
	_ = os.Chmod(front, 0o600)
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		<-stop
		_ = ln.Close()
		_ = os.Remove(front)
		os.Exit(0)
	}()
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go serve(c, dir)
	}
}

var callMu sync.Mutex

// frame logs every frame crossing the wrapper to `frames.jsonl` beside it, so a
// failed case shows what the host asked and what the fixture answered.
func frame(dir, dir2 string, payload []byte) {
	callMu.Lock()
	defer callMu.Unlock()
	f, err := os.OpenFile(filepath.Join(dir, "frames.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	text := string(payload)
	if len(text) > 8000 {
		text = text[:8000]
	}
	line, _ := json.Marshal(map[string]any{"at": time.Now().UTC().Format(time.RFC3339Nano), "dir": dir2, "frame": text})
	_, _ = f.Write(append(line, '\n'))
}

func record(dir, method string, params json.RawMessage) {
	callMu.Lock()
	defer callMu.Unlock()
	f, err := os.OpenFile(filepath.Join(dir, "app-calls.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	line, _ := json.Marshal(map[string]any{"at": time.Now().UTC().Format(time.RFC3339Nano), "method": method, "params": params})
	_, _ = f.Write(append(line, '\n'))
}

func serve(conn net.Conn, dir string) {
	defer conn.Close()
	br := bufio.NewReader(conn)
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	sum := sha1.Sum([]byte(req.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	_, _ = io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: "+base64.StdEncoding.EncodeToString(sum[:])+"\r\n\r\n")

	child := exec.Command(filepath.Join(dir, "fixture-codex-app-server"), "app-server")
	child.Env = os.Environ()
	child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	stdin, err := child.StdinPipe()
	if err != nil {
		return
	}
	stdout, err := child.StdoutPipe()
	if err != nil {
		return
	}
	child.Stderr = os.Stderr
	if err := child.Start(); err != nil {
		return
	}
	defer func() { _ = syscall.Kill(-child.Process.Pid, syscall.SIGKILL); _ = child.Wait() }()

	// A real app launches the teamup MCP server lazily, after the resume is
	// answered; the fixture launches it inside the resume and waits, which the
	// host cannot satisfy (it accepts the connector's link only after the resume
	// answers). So the wrapper strips the MCP launch from the resume and starts
	// the connector itself once the resume has been answered.
	var pmu sync.Mutex
	pending := map[string]*mcpSpec{}
	var mcpProc *exec.Cmd
	var mcpInbox func()
	defer func() {
		if mcpProc != nil && mcpProc.Process != nil {
			_ = syscall.Kill(-mcpProc.Process.Pid, syscall.SIGKILL)
			_ = mcpProc.Wait()
		}
	}()
	var rmu sync.Mutex
	reads := map[string]string{} // thread/read request ID -> thread
	var wmu sync.Mutex
	send := func(payload []byte) error {
		wmu.Lock()
		defer wmu.Unlock()
		_, err := conn.Write(textFrame(payload))
		return err
	}
	go func() {
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 1<<20), 1<<26)
		for sc.Scan() {
			frame(dir, "fixture>host", sc.Bytes())
			var out struct {
				ID     json.RawMessage `json:"id"`
				Result json.RawMessage `json:"result"`
			}
			var note struct {
				Method string `json:"method"`
			}
			if json.Unmarshal(sc.Bytes(), &note) == nil && note.Method == "turn/completed" {
				pmu.Lock()
				inbox := mcpInbox
				pmu.Unlock()
				if inbox != nil {
					go inbox()
				}
			}
			if json.Unmarshal(sc.Bytes(), &out) == nil && len(out.ID) > 0 && len(out.Result) > 0 {
				pmu.Lock()
				spec := pending[string(out.ID)]
				delete(pending, string(out.ID))
				pmu.Unlock()
				if spec != nil {
					go func(sp *mcpSpec) {
						cmd, inbox := runMCP(dir, sp)
						pmu.Lock()
						mcpProc, mcpInbox = cmd, inbox
						pmu.Unlock()
					}(spec)
				}
			}
			outgoing := append([]byte(nil), sc.Bytes()...)
			if len(out.ID) > 0 {
				rmu.Lock()
				threadID, isRead := reads[string(out.ID)]
				delete(reads, string(out.ID))
				rmu.Unlock()
				if isRead {
					outgoing = withDaybreak(dir, threadID, outgoing)
				}
			}
			if send(outgoing) != nil {
				return
			}
		}
		_ = conn.Close()
	}()
	for {
		msg, op, err := readMessage(br)
		if err != nil || op == 8 {
			return
		}
		if op == 9 {
			continue
		}
		frame(dir, "host>fixture", msg)
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(msg, &m) == nil && len(m.ID) > 0 {
			switch m.Method {
			case "thread/archive", "thread/delete", "thread/unarchive":
				record(dir, m.Method, m.Params)
				a, _ := json.Marshal(map[string]any{"id": json.RawMessage(m.ID), "result": map[string]any{}})
				_ = send(a)
				continue
			case "thread/metadata/update":
				// Daybreak is kept per thread beside this executable; the next thread/read shows it.
				record(dir, m.Method, m.Params)
				var p struct {
					ThreadID        string `json:"threadId"`
					DaybreakEnabled *bool  `json:"daybreakEnabled"`
				}
				_ = json.Unmarshal(m.Params, &p)
				if p.ThreadID != "" && p.DaybreakEnabled != nil {
					_ = os.WriteFile(filepath.Join(dir, "daybreak-"+p.ThreadID), []byte(strconv.FormatBool(*p.DaybreakEnabled)), 0o600)
				}
				a, _ := json.Marshal(map[string]any{"id": json.RawMessage(m.ID), "result": map[string]any{}})
				_ = send(a)
				continue
			case "thread/compact/start":
				record(dir, m.Method, m.Params)
				a, _ := json.Marshal(map[string]any{"id": json.RawMessage(m.ID), "result": map[string]any{}})
				_ = send(a)
				var p struct {
					ThreadID string `json:"threadId"`
				}
				_ = json.Unmarshal(m.Params, &p)
				go workTurn(dir, send, p.ThreadID, "compact-turn-"+string(m.ID))
				continue
			case "review/start":
				record(dir, m.Method, m.Params)
				var p struct {
					ThreadID string `json:"threadId"`
				}
				_ = json.Unmarshal(m.Params, &p)
				a, _ := json.Marshal(map[string]any{"id": json.RawMessage(m.ID), "result": map[string]any{
					"turn": map[string]any{"id": "review-turn", "status": "inProgress", "items": []any{}, "error": nil}, "reviewThreadId": p.ThreadID}})
				_ = send(a)
				go workTurn(dir, send, p.ThreadID, "review-turn")
				continue
			case "account/rateLimits/read":
				if _, err := os.Stat(filepath.Join(dir, "usage-signedout")); err == nil {
					a, _ := json.Marshal(map[string]any{"id": json.RawMessage(m.ID), "error": map[string]any{"code": -32600, "message": "codex account authentication required to read rate limits"}})
					_ = send(a)
					continue
				}
				text := "rate limits are not available"
				if _, err := os.Stat(filepath.Join(dir, "usage-401")); err == nil {
					text = recorded401
				}
				a, _ := json.Marshal(map[string]any{"id": json.RawMessage(m.ID), "error": map[string]any{"code": -32603, "message": "codex account/rateLimits/read: " + text}})
				_ = send(a)
				continue
			}
		}
		if len(m.ID) > 0 && m.Method == "thread/read" {
			var p struct {
				ThreadID string `json:"threadId"`
			}
			_ = json.Unmarshal(m.Params, &p)
			rmu.Lock()
			reads[string(m.ID)] = p.ThreadID
			rmu.Unlock()
		}
		if len(m.ID) > 0 && m.Method == "thread/resume" {
			if stripped, spec := stripMCP(msg); spec != nil {
				pmu.Lock()
				pending[string(m.ID)] = spec
				pmu.Unlock()
				msg = stripped
			}
		}
		line := strings.ReplaceAll(strings.ReplaceAll(string(msg), "\n", " "), "\r", " ")
		if _, err := io.WriteString(stdin, line+"\n"); err != nil {
			return
		}
	}
}

// readMessage returns one reassembled client text message (or a control frame's opcode).
func readMessage(in *bufio.Reader) ([]byte, byte, error) {
	var out []byte
	for {
		var head [2]byte
		if _, err := io.ReadFull(in, head[:]); err != nil {
			return nil, 0, err
		}
		fin, op := head[0]&0x80 != 0, head[0]&0x0f
		masked := head[1]&0x80 != 0
		n := uint64(head[1] & 0x7f)
		switch n {
		case 126:
			var b [2]byte
			if _, err := io.ReadFull(in, b[:]); err != nil {
				return nil, 0, err
			}
			n = uint64(binary.BigEndian.Uint16(b[:]))
		case 127:
			var b [8]byte
			if _, err := io.ReadFull(in, b[:]); err != nil {
				return nil, 0, err
			}
			n = binary.BigEndian.Uint64(b[:])
		}
		var mask [4]byte
		if masked {
			if _, err := io.ReadFull(in, mask[:]); err != nil {
				return nil, 0, err
			}
		}
		payload := make([]byte, n)
		if _, err := io.ReadFull(in, payload); err != nil {
			return nil, 0, err
		}
		if masked {
			for i := range payload {
				payload[i] ^= mask[i%4]
			}
		}
		if op == 8 || op == 9 || op == 10 {
			return nil, op, nil
		}
		out = append(out, payload...)
		if fin {
			return out, 1, nil
		}
	}
}

func textFrame(payload []byte) []byte {
	frame := []byte{0x81}
	n := len(payload)
	switch {
	case n < 126:
		frame = append(frame, byte(n))
	case n < 65536:
		frame = append(frame, 126, byte(n>>8), byte(n))
	default:
		frame = append(frame, 127)
		frame = binary.BigEndian.AppendUint64(frame, uint64(n))
	}
	return append(frame, payload...)
}

type mcpSpec struct {
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	CWD     string            `json:"cwd"`
	Env     map[string]string `json:"env"`
	Thread  string
}

// stripMCP removes config.mcp_servers.teamup from a thread/resume request and
// returns the launch it carried.
func stripMCP(msg []byte) ([]byte, *mcpSpec) {
	var req map[string]json.RawMessage
	if json.Unmarshal(msg, &req) != nil {
		return msg, nil
	}
	var params map[string]json.RawMessage
	if json.Unmarshal(req["params"], &params) != nil {
		return msg, nil
	}
	var config map[string]json.RawMessage
	if json.Unmarshal(params["config"], &config) != nil {
		return msg, nil
	}
	var servers map[string]mcpSpec
	if json.Unmarshal(config["mcp_servers"], &servers) != nil {
		return msg, nil
	}
	spec, ok := servers["teamup"]
	if !ok {
		return msg, nil
	}
	_ = json.Unmarshal(params["threadId"], &spec.Thread)
	delete(config, "mcp_servers")
	params["config"], _ = json.Marshal(config)
	req["params"], _ = json.Marshal(params)
	out, _ := json.Marshal(req)
	return out, &spec
}

// runMCP starts the managed connector over MCP stdio and attaches the thread,
// as a real app does for a thread whose config names the teamup server.
func runMCP(dir string, spec *mcpSpec) (*exec.Cmd, func()) {
	cmd := exec.Command(spec.Command, spec.Args...)
	cmd.Dir = spec.CWD
	cmd.Env = os.Environ()
	for k, v := range spec.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		frame(dir, "mcp", []byte("start failed: "+err.Error()))
		return nil, nil
	}
	var callMu sync.Mutex
	lines := bufio.NewReaderSize(out, 1<<20)
	call := func(id int, method, label string, params any) {
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
		_, _ = in.Write(append(b, '\n'))
		for {
			line, err := lines.ReadBytes('\n')
			if err != nil {
				frame(dir, "mcp", []byte(method+" read: "+err.Error()))
				return
			}
			var r struct {
				ID json.RawMessage `json:"id"`
			}
			if json.Unmarshal(line, &r) == nil && string(r.ID) == string(mustJSON(id)) {
				frame(dir, "mcp", append([]byte(label+" -> "), line...))
				return
			}
		}
	}
	call(1, "initialize", "initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]string{"name": "fake-codex-app", "version": "1"}})
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized", "params": map[string]any{}})
	_, _ = in.Write(append(b, '\n'))
	call(2, "tools/call", "attach", map[string]any{"name": "attach", "arguments": map[string]any{"native_subject": spec.Thread, "source": "resume"}, "_meta": map[string]any{"threadId": spec.Thread}})
	// readInbox is the agent's inbox tool call after a turn: the result text is
	// recorded as an "inbox -> " frame beside the others.
	nextID := 10
	readInbox := func() {
		// Only a case that asks for it (a file named inbox-read beside this
		// executable) has the fake agent read its inbox.
		if _, err := os.Stat(filepath.Join(dir, "inbox-read")); err != nil {
			return
		}
		callMu.Lock()
		defer callMu.Unlock()
		nextID++
		call(nextID, "tools/call", "inbox", map[string]any{"name": "inbox", "arguments": map[string]any{"limit": 100}, "_meta": map[string]any{"threadId": spec.Thread}})
	}
	return cmd, readInbox
}

func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }

// withDaybreak adds the thread's daybreakEnabled to a thread/read answer: null
// until a thread/metadata/update set it, as the recorded app answered.
func withDaybreak(dir, threadID string, answer []byte) []byte {
	var doc map[string]json.RawMessage
	if json.Unmarshal(answer, &doc) != nil {
		return answer
	}
	var result map[string]json.RawMessage
	if json.Unmarshal(doc["result"], &result) != nil {
		return answer
	}
	var thread map[string]json.RawMessage
	if json.Unmarshal(result["thread"], &thread) != nil {
		return answer
	}
	value := json.RawMessage("null")
	if raw, err := os.ReadFile(filepath.Join(dir, "daybreak-"+threadID)); err == nil {
		value = json.RawMessage(strings.TrimSpace(string(raw)))
	}
	thread["daybreakEnabled"] = value
	result["thread"], _ = json.Marshal(thread)
	doc["result"], _ = json.Marshal(result)
	out, err := json.Marshal(doc)
	if err != nil {
		return answer
	}
	return out
}

// workTurn is a turn the app starts on its own for a command (compaction, review):
// it starts, then completes shortly after, as turn notifications.
func workTurn(dir string, send func([]byte) error, threadID, id string) {
	note := func(method, status string) {
		raw, _ := json.Marshal(map[string]any{"method": method, "params": map[string]any{"threadId": threadID, "turn": map[string]any{"id": id, "status": status, "items": []any{}}}})
		_ = send(raw)
	}
	time.Sleep(50 * time.Millisecond)
	note("turn/started", "inProgress")
	time.Sleep(300 * time.Millisecond)
	note("turn/completed", "completed")
	record(dir, "synthetic/turn_completed", json.RawMessage(`{"turn":"`+id+`"}`))
}
