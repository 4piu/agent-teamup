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
	state := &gateState{path: recordPath, observeOnly: observeErr == nil}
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
	go func() { pump(cr, upstream, true, false, state); done <- struct{}{} }()
	go func() { pump(ur, client, false, true, state); done <- struct{}{} }()
	<-done
}

// pump copies WebSocket frames. maskOut masks frames written (client role);
// filter drops whole text messages that carry a turn/completed notification.
func pump(in *bufio.Reader, out net.Conn, maskOut, filter bool, state *gateState) {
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
	mu          sync.Mutex
	path        string
	requestID   string // raw JSON id of the onboarding turn/start request
	turnID      string
	observeOnly bool // transparent native-boundary recording, with no withheld frame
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
	g.mu.Lock()
	defer g.mu.Unlock()
	if m.Method == "" && g.requestID != "" && string(m.ID) == g.requestID && m.Result.Turn.ID != "" && g.turnID == "" {
		g.turnID = m.Result.Turn.ID
		go g.record("onboarding_turn_id", map[string]any{"turn_id": g.turnID})
		return false
	}
	if m.Method == "turn/completed" {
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
