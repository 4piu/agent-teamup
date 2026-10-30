//go:build acceptance

// fake-codex-gate stands in for `codex` as the host's codex_binary in P6-2a
// case K-14. Without the file `gate-on` beside this executable it execs the
// real Codex named in `real-codex`, unchanged. With it, it relays the
// app-server's WebSocket-over-Unix-socket traffic to a real app-server and
// withholds every `turn/completed` notification, so the host's onboarding wait
// runs to its bound. Requests and every other frame pass through untouched.
package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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
	for i, a := range args {
		if a == "--listen" && i+1 < len(args) && strings.HasPrefix(args[i+1], "unix://") {
			front = strings.TrimPrefix(args[i+1], "unix://")
			args[i+1] = "unix://" + front + ".real"
		}
	}
	if front == "" {
		_ = syscall.Exec(real, append([]string{real}, os.Args[1:]...), os.Environ())
		os.Exit(98)
	}
	cmd := exec.Command(real, args...)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	if err := cmd.Start(); err != nil {
		os.Exit(99)
	}
	for i := 0; i < 200; i++ {
		if _, err := os.Stat(front + ".real"); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	ln, err := net.Listen("unix", front)
	if err != nil {
		os.Exit(96)
	}
	_ = os.Chmod(front, 0o600)
	go func() { _ = cmd.Wait(); os.Exit(0) }()
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go relay(c, front+".real")
	}
}

func relay(client net.Conn, realSocket string) {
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
	go func() { pump(cr, upstream, true, false); done <- struct{}{} }()
	go func() { pump(ur, client, false, true); done <- struct{}{} }()
	<-done
}

// pump copies WebSocket frames. maskOut masks frames written (client role);
// filter drops whole text messages that carry a turn/completed notification.
func pump(in *bufio.Reader, out net.Conn, maskOut, filter bool) {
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
		if filter && fin && op == 1 && bytes.Contains(payload, []byte(`"method":"turn/completed"`)) {
			continue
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
