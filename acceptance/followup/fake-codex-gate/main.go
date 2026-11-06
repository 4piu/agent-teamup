//go:build acceptance

// fake-codex-gate stands in for `codex` as the host's codex_binary in P6-2a
// case K-14. Without the file `gate-on` beside this executable it execs the
// real Codex named in `real-codex`, unchanged. With it, it relays the
// app-server's WebSocket-over-Unix-socket traffic to a real app-server and
// withholds the `turn/completed` notification of the onboarding turn only (the
// turn whose turn/start carries "Teamup created this conversation"), so the
// host's onboarding wait runs to its bound. Requests and every other frame,
// including every other turn's completion, pass through untouched. It records
// what it saw in `gate-record.jsonl` beside this executable, one JSON object
// per line, so a case can require the native turn ID before it starts timing.
// HOSTFIX modes (`no-withhold` lets the onboarding turn complete), each switched by a file beside this executable and read on
// every frame, so a case turns them on and off while the app runs:
// `no-model` answers every turn/start itself (a started and completed turn,
// never forwarded), so no model call is made; `drop-settings` withholds the
// settings notification of the next thread/settings/update (the app applies the
// pair but never reports it); `hold-read`
// swallows thread/read (the read-back never answers). `record-methods` records
// the method of every client request in `gate-record.jsonl`.
// On SIGTERM or SIGINT it stops its child and removes both sockets, so a
// capability read that closes it leaves nothing behind.
package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

func main() {
	self, _ := os.Executable()
	dir := filepath.Dir(self)
	raw, err := os.ReadFile(filepath.Join(dir, "real-codex"))
	if err != nil {
		os.Exit(97)
	}
	real := strings.TrimSpace(string(raw))
	if _, err := os.Stat(filepath.Join(dir, "gate-on")); err != nil {
		_ = syscall.Exec(real, append([]string{real}, os.Args[1:]...), os.Environ())
		os.Exit(98)
	}
	args := append([]string(nil), os.Args[1:]...)
	var front string
	// The real app-server listens on a socket outside the front socket's
	// directory: the host removes only that directory's own socket and then the
	// directory, so a second socket inside it would make the removal fail.
	var rawName [6]byte
	_, _ = rand.Read(rawName[:])
	realPath := filepath.Join(os.TempDir(), "gate-"+base64.RawURLEncoding.EncodeToString(rawName[:])+".sock")
	for i, a := range args {
		if a == "--listen" && i+1 < len(args) && strings.HasPrefix(args[i+1], "unix://") {
			front = strings.TrimPrefix(args[i+1], "unix://")
			args[i+1] = "unix://" + realPath
		}
	}
	if front == "" {
		_ = syscall.Exec(real, append([]string{real}, os.Args[1:]...), os.Environ())
		os.Exit(98)
	}
	recordPath := filepath.Join(dir, "gate-record.jsonl")
	cmd := exec.Command(real, args...)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	if err := cmd.Start(); err != nil {
		os.Exit(99)
	}
	for i := 0; i < 200; i++ {
		if _, err := os.Stat(realPath); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	ln, err := net.Listen("unix", front)
	if err != nil {
		os.Exit(96)
	}
	_ = os.Chmod(front, 0o600)
	go func() { _ = cmd.Wait(); _ = os.Remove(realPath); os.Exit(0) }()
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		<-stop
		_ = ln.Close()
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = os.Remove(front)
		_ = os.Remove(realPath)
		os.Exit(0)
	}()
	_, observeErr := os.Stat(filepath.Join(dir, "observe-only"))
	state := &gateState{path: recordPath, dir: dir, observeOnly: observeErr == nil}
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go relay(c, realPath, state)
	}
}

func relay(client net.Conn, realSocket string, state *gateState) {
	defer client.Close()
	cr := bufio.NewReader(client)
	req, err := http.ReadRequest(cr)
	if err != nil {
		return
	}
	upstream, err := net.Dial("unix", realSocket)
	if err != nil {
		return
	}
	defer upstream.Close()
	key := make([]byte, 16)
	_, _ = rand.Read(key)
	k := base64.StdEncoding.EncodeToString(key)
	_, _ = io.WriteString(upstream, "GET "+req.URL.RequestURI()+" HTTP/1.1\r\nHost: codex\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: "+k+"\r\n\r\n")
	ur := bufio.NewReader(upstream)
	resp, err := http.ReadResponse(ur, req)
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		return
	}
	sum := sha1.Sum([]byte(req.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	_, _ = io.WriteString(client, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: "+base64.StdEncoding.EncodeToString(sum[:])+"\r\n\r\n")
	done := make(chan struct{}, 2)
	go func() { pump(cr, upstream, true, false, state, client); done <- struct{}{} }()
	go func() { pump(ur, client, false, true, state, nil); done <- struct{}{} }()
	<-done
}

// pump copies WebSocket frames. maskOut masks frames written (client role);
// filter drops whole text messages that carry a turn/completed notification.
func pump(in *bufio.Reader, out net.Conn, maskOut, filter bool, state *gateState, reply net.Conn) {
	var observedText []byte
	for {
		var head [2]byte
		if _, err := io.ReadFull(in, head[:]); err != nil {
			return
		}
		fin, op := head[0]&0x80 != 0, head[0]&0x0f
		masked := head[1]&0x80 != 0
		n := uint64(head[1] & 0x7f)
		switch n {
		case 126:
			var b [2]byte
			if _, err := io.ReadFull(in, b[:]); err != nil {
				return
			}
			n = uint64(binary.BigEndian.Uint16(b[:]))
		case 127:
			var b [8]byte
			if _, err := io.ReadFull(in, b[:]); err != nil {
				return
			}
			n = binary.BigEndian.Uint64(b[:])
		}
		var mask [4]byte
		if masked {
			if _, err := io.ReadFull(in, mask[:]); err != nil {
				return
			}
		}
		payload := make([]byte, n)
		if _, err := io.ReadFull(in, payload); err != nil {
			return
		}
		if masked {
			for i := range payload {
				payload[i] ^= mask[i%4]
			}
		}
		if state.observeOnly && (op == 1 || op == 0) {
			// Native WebSocket libraries fragment large text messages. Observe the
			// reassembled JSON while forwarding each original frame unchanged.
			if op == 1 {
				observedText = nil
			}
			observedText = append(observedText, payload...)
			if fin {
				if !filter {
					state.clientFrame(observedText)
				} else {
					state.serverFrame(observedText)
				}
				observedText = nil
			}
		} else if fin && op == 1 {
			if !filter {
				if answers, drop := state.hostfix(payload); drop {
					for _, a := range answers {
						_, _ = reply.Write(textFrame(a))
					}
					continue
				}
				state.clientFrame(payload)
			} else if state.serverFrame(payload) {
				continue
			}
		}
		var frame []byte
		b0 := byte(op)
		if fin {
			b0 |= 0x80
		}
		frame = append(frame, b0)
		m := byte(0)
		if maskOut {
			m = 0x80
		}
		switch {
		case n < 126:
			frame = append(frame, m|byte(n))
		case n < 65536:
			frame = append(frame, m|126, byte(n>>8), byte(n))
		default:
			frame = append(frame, m|127)
			frame = binary.BigEndian.AppendUint64(frame, n)
		}
		if maskOut {
			var mk [4]byte
			_, _ = rand.Read(mk[:])
			frame = append(frame, mk[:]...)
			for i := range payload {
				payload[i] ^= mk[i%4]
			}
		}
		frame = append(frame, payload...)
		if _, err := out.Write(frame); err != nil {
			return
		}
		if op == 8 {
			return
		}
	}
}

// gateState follows the onboarding turn: its turn/start request, the native
// turn ID in the response, and the completion that is withheld.
type gateState struct {
	mu               sync.Mutex
	path             string
	dir              string
	requestID        string // raw JSON id of the onboarding turn/start request
	turnID           string
	reads            map[string]string // ids of thread/read and thread/settings/update requests (id to method), for record-methods
	withholdSettings bool              // the next thread/settings/updated notification is withheld
	observeOnly      bool              // transparent native-boundary recording, with no withheld frame
}

func (g *gateState) record(kind string, fields map[string]any) {
	fields["event"] = kind
	fields["at"] = time.Now().UTC().Format(time.RFC3339Nano)
	line, _ := json.Marshal(fields)
	f, err := os.OpenFile(g.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(line, '\n'))
}

func (g *gateState) clientFrame(payload []byte) {
	if g.observeOnly {
		g.record("native_request", map[string]any{"frame": json.RawMessage(payload)})
		return
	}
	if !bytes.Contains(payload, []byte("turn/start")) || !bytes.Contains(payload, []byte("Teamup created this conversation")) {
		return
	}
	var m struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	if json.Unmarshal(payload, &m) != nil || m.Method != "turn/start" {
		return
	}
	g.mu.Lock()
	g.requestID = string(m.ID)
	g.mu.Unlock()
	g.record("onboarding_turn_start", map[string]any{"request_id": string(m.ID)})
}

// serverFrame reports whether the frame is the onboarding turn's completion.
func (g *gateState) serverFrame(payload []byte) bool {
	if g.observeOnly {
		g.record("native_response", map[string]any{"frame": json.RawMessage(payload)})
		return false
	}
	var m struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Result struct {
			Turn struct {
				ID string `json:"id"`
			} `json:"turn"`
		} `json:"result"`
		Params struct {
			TurnID string `json:"turnId"`
			Turn   struct {
				ID string `json:"id"`
			} `json:"turn"`
		} `json:"params"`
	}
	if json.Unmarshal(payload, &m) != nil {
		return false
	}
	if m.Method == "account/rateLimits/updated" || m.Method == "turn/completed" || m.Method == "thread/tokenUsage/updated" {
		// AUTORESUME2: what the app reported, so a case can tell a set-up failure from a product one.
		shown := payload
		if len(shown) > 6000 {
			shown = shown[:6000]
		}
		go g.record("server_notification", map[string]any{"method": m.Method, "frame": string(shown)})
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if method := g.reads[string(m.ID)]; m.Method == "" && method != "" {
		delete(g.reads, string(m.ID))
		shown := payload
		if len(shown) > 6000 {
			shown = shown[:6000]
		}
		kind := "thread_read_result"
		if method == "thread/settings/update" {
			kind = "settings_update_result"
		}
		go g.record(kind, map[string]any{"frame": string(shown)})
	}
	if m.Method == "" && g.requestID != "" && string(m.ID) == g.requestID && m.Result.Turn.ID != "" && g.turnID == "" {
		g.turnID = m.Result.Turn.ID
		go g.record("onboarding_turn_id", map[string]any{"turn_id": g.turnID})
		return false
	}
	if m.Method == "thread/settings/updated" && g.withholdSettings {
		g.withholdSettings = false
		go g.record("withheld_settings_notification", map[string]any{"frame": string(payload)})
		return true
	}
	if m.Method == "turn/completed" && !g.flag("no-withhold") {
		id := m.Params.TurnID
		if id == "" {
			id = m.Params.Turn.ID
		}
		if g.turnID != "" && id == g.turnID {
			go g.record("withheld_turn_completed", map[string]any{"turn_id": id})
			return true
		}
	}
	return false
}

func (g *gateState) flag(name string) bool {
	_, err := os.Stat(filepath.Join(g.dir, name))
	return err == nil
}

// textFrame is one unmasked, final text frame (server to client).
func textFrame(payload []byte) []byte {
	n := len(payload)
	var frame []byte
	switch {
	case n < 126:
		frame = []byte{0x81, byte(n)}
	case n < 65536:
		frame = []byte{0x81, 126, byte(n >> 8), byte(n)}
	default:
		frame = []byte{0x81, 127}
		frame = binary.BigEndian.AppendUint64(frame, uint64(n))
	}
	return append(frame, payload...)
}

// hostfix applies the HOSTFIX modes to one client frame. It returns the frames
// to send back to the client in place of forwarding, and whether the frame is
// swallowed.
func (g *gateState) hostfix(payload []byte) (answers [][]byte, drop bool) {
	var m struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			ThreadID string `json:"threadId"`
			Model    string `json:"model"`
			Effort   string `json:"effort"`
		} `json:"params"`
	}
	if json.Unmarshal(payload, &m) != nil || m.Method == "" {
		return nil, false
	}
	if g.flag("record-methods") {
		g.record("native_method", map[string]any{"method": m.Method, "model": m.Params.Model, "effort": m.Params.Effort})
		if m.Method == "thread/read" || m.Method == "thread/settings/update" {
			g.mu.Lock()
			if g.reads == nil {
				g.reads = map[string]string{}
			}
			g.reads[string(m.ID)] = m.Method
			g.mu.Unlock()
		}
	}
	switch {
	case m.Method == "account/rateLimits/read" && (g.flag("rate-limits-read-fail") || g.flag("rate-limits-read.json")):
		// AUTORESUME2 X-2: the model-free account read is answered here, from
		// rate-limits-read.json beside this executable, or fails (rate-limits-read-fail).
		g.record("account_rate_limits_read", map[string]any{"params": json.RawMessage(rawParams(payload))})
		if g.flag("rate-limits-read-fail") {
			failed, _ := json.Marshal(map[string]any{"id": json.RawMessage(m.ID), "error": map[string]any{"code": -32603, "message": "fixture: the account read failed"}})
			return [][]byte{failed}, true
		}
		body, err := os.ReadFile(filepath.Join(g.dir, "rate-limits-read.json"))
		if err != nil {
			return nil, false
		}
		answer, _ := json.Marshal(map[string]any{"id": json.RawMessage(m.ID), "result": json.RawMessage(body)})
		return [][]byte{answer}, true
	case m.Method == "turn/start" && g.flag("no-model"):
		var raw [16]byte
		_, _ = rand.Read(raw[:])
		turn := fmt.Sprintf("%x-%x-%x-%x-%x", raw[0:4], raw[4:6], raw[6:8], raw[8:10], raw[10:16])
		started, _ := json.Marshal(map[string]any{"id": json.RawMessage(m.ID), "result": map[string]any{"turn": map[string]any{"id": turn, "status": "inProgress", "items": []any{}}}})
		done, _ := json.Marshal(map[string]any{"method": "turn/completed", "params": map[string]any{"threadId": m.Params.ThreadID, "turn": map[string]any{"id": turn, "status": "completed", "items": []any{}}}})
		g.record("model_free_turn", map[string]any{"turn_id": turn})
		return [][]byte{started, done}, true
	case m.Method == "thread/settings/update" && g.flag("drop-settings"):
		// One-shot: the app applies this update, but its settings notification is
		// withheld from the host (serverFrame), so the host never sees the new pair.
		_ = os.Remove(filepath.Join(g.dir, "drop-settings"))
		g.mu.Lock()
		g.withholdSettings = true
		g.mu.Unlock()
		return nil, false
	case m.Method == "thread/read" && g.flag("hold-read"):
		g.record("withheld_thread_read", map[string]any{})
		return nil, true
	}
	return nil, false
}

// rawParams is the params member of a JSON-RPC frame, for the record.
func rawParams(payload []byte) []byte {
	var f struct {
		Params json.RawMessage `json:"params"`
	}
	if json.Unmarshal(payload, &f) != nil || len(f.Params) == 0 {
		return []byte("null")
	}
	return f.Params
}
