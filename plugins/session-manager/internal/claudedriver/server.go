// Package claudedriver serves host.md §8's authenticated managed link. Native
// calls and worker state stay in the actor reached through Handler.
package claudedriver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/google/uuid"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"
	"unicode/utf8"
)

const maximumFrame = 524288

type Frame struct {
	Type         string `json:"type"`
	Protocol     int    `json:"protocol,omitempty"`
	MemberID     string `json:"member_id,omitempty"`
	LaunchNonce  string `json:"launch_nonce,omitempty"`
	Room         string `json:"room,omitempty"`
	RequestID    string `json:"request_id,omitempty"`
	BatchID      string `json:"batch_id,omitempty"`
	Priority     string `json:"priority,omitempty"`
	Prompt       string `json:"prompt,omitempty"`
	Reason       string `json:"reason,omitempty"`
	ReceiptState string `json:"receipt_state,omitempty"`
}
type Handler func(context.Context, Frame) Frame
type Server struct {
	listener    *net.UnixListener
	path        string
	ctx         context.Context
	cancel      context.CancelFunc
	handler     Handler
	wg          sync.WaitGroup
	mu          sync.Mutex
	connections map[*net.UnixConn]struct{}
	once        sync.Once
}

func Listen(ctx context.Context, path string, handle Handler) (*Server, error) {
	if ctx == nil || handle == nil || !filepath.IsAbs(path) {
		return nil, errors.New("managed link dependencies are required")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	// A socket left by a dead host is never an app/process adoption authority.
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, errors.New("managed link path is not a socket")
		}
		c, e := net.DialTimeout("unix", path, time.Second)
		if e == nil {
			c.Close()
			return nil, errors.New("managed link is already running")
		}
		if err = os.Remove(path); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	l.SetUnlinkOnClose(true)
	if err = os.Chmod(path, 0600); err != nil {
		l.Close()
		return nil, err
	}
	lifetime, cancel := context.WithCancel(ctx)
	s := &Server{listener: l, path: path, ctx: lifetime, cancel: cancel, handler: handle, connections: map[*net.UnixConn]struct{}{}}
	s.wg.Add(1)
	go s.accept()
	return s, nil
}
func (s *Server) Path() string { return s.path }
func (s *Server) Close() error {
	var err error
	s.once.Do(func() {
		s.cancel()
		err = s.listener.Close()
		s.mu.Lock()
		for c := range s.connections {
			c.Close()
		}
		s.mu.Unlock()
		s.wg.Wait()
	})
	if errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}
func (s *Server) accept() {
	defer s.wg.Done()
	for {
		c, err := s.listener.AcceptUnix()
		if err != nil {
			return
		}
		s.mu.Lock()
		if s.ctx.Err() != nil {
			s.mu.Unlock()
			c.Close()
			return
		}
		s.connections[c] = struct{}{}
		s.wg.Add(1)
		s.mu.Unlock()
		go s.serve(c)
	}
}
func (s *Server) serve(c *net.UnixConn) {
	defer s.wg.Done()
	defer c.Close()
	defer func() { s.mu.Lock(); delete(s.connections, c); s.mu.Unlock() }()
	if validatePeerUID(c) != nil {
		return
	}
	reader := bufio.NewScanner(c)
	reader.Buffer(make([]byte, 4096), maximumFrame+1)
	write := func(f Frame) bool {
		c.SetWriteDeadline(time.Now().Add(15 * time.Second))
		err := json.NewEncoder(c).Encode(f)
		c.SetWriteDeadline(time.Time{})
		return err == nil
	}
	read := func() (Frame, bool) {
		if !reader.Scan() {
			return Frame{}, false
		}
		raw := reader.Bytes()
		if len(raw) > maximumFrame || !utf8.Valid(raw) {
			return Frame{}, false
		}
		var f Frame
		d := json.NewDecoder(bytes.NewReader(raw))
		d.DisallowUnknownFields()
		if d.Decode(&f) != nil {
			return Frame{}, false
		}
		var trailing any
		if !errors.Is(d.Decode(&trailing), io.EOF) {
			return Frame{}, false
		}
		return f, true
	}
	c.SetReadDeadline(time.Now().Add(15 * time.Second))
	hello, ok := read()
	if !ok || hello.Type != "hello" || hello.Protocol != 1 || hello.MemberID == "" || len(hello.LaunchNonce) != 64 {
		write(Frame{Type: "refused", Reason: "protocol"})
		return
	}
	response := s.handler(s.ctx, hello)
	if response.Type == "" || !write(response) || response.Type != "welcome" {
		return
	}
	c.SetReadDeadline(time.Time{})
	for {
		f, ok := read()
		if !ok {
			return
		}
		switch f.Type {
		case "joined":
		case "status":
			if f.Room != "connected" && f.Room != "lost" {
				return
			}
		case "land":
			id, e := uuid.Parse(f.RequestID)
			if e != nil || id.String() != f.RequestID || f.Prompt == "" || len(f.BatchID) < 5 || f.BatchID[:4] != "bat_" || (f.Priority != "normal" && f.Priority != "urgent") {
				return
			}
		default:
			return
		}
		f.MemberID = hello.MemberID
		f.LaunchNonce = hello.LaunchNonce
		result := s.handler(s.ctx, f)
		if f.Type == "land" && !write(result) {
			return
		}
	}
}
