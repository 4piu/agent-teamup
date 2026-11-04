package managedlink

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestManagedLinkProtocolAndCleanup(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "p6-link-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	frames := make(chan Frame, 8)
	path := filepath.Join(dir, "host-link.sock")
	s, err := Listen(context.Background(), path, func(_ context.Context, f Frame) Frame {
		frames <- f
		if f.Type == "hello" {
			if f.LaunchNonce != strings.Repeat("a", 64) {
				return Frame{Type: "refused", Reason: "stale_launch"}
			}
			return Frame{Type: "welcome", Protocol: 1}
		}
		return Frame{Type: "land_result", RequestID: f.RequestID, ReceiptState: "queued"}
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, err)
	}
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(time.Second))
	enc := json.NewEncoder(c)
	reader := bufio.NewReader(c)
	enc.Encode(Frame{Type: "hello", Protocol: 1, MemberID: "mem_worker", LaunchNonce: strings.Repeat("a", 64)})
	line, err := reader.ReadString('\n')
	if err != nil || strings.TrimSpace(line) != `{"type":"welcome","protocol":1}` {
		t.Fatal(line, err)
	}
	enc.Encode(Frame{Type: "joined"})
	enc.Encode(Frame{Type: "status", Room: "lost"})
	enc.Encode(Frame{Type: "land", RequestID: "12345678-1234-4234-8234-123456789012", BatchID: "bat_test", Priority: "urgent", Prompt: "Hello"})
	line, err = reader.ReadString('\n')
	if err != nil || !strings.Contains(line, `"receipt_state":"queued"`) || strings.Contains(line, `reason`) {
		t.Fatal(line, err)
	}
	for _, kind := range []string{"hello", "joined", "status", "land"} {
		f := <-frames
		if f.Type != kind || f.MemberID != "mem_worker" || f.LaunchNonce != strings.Repeat("a", 64) {
			t.Fatal(f)
		}
	}
	enc.Encode(Frame{Type: "unknown"})
	if _, err = reader.ReadString('\n'); err == nil {
		t.Fatal("unknown frame retained link")
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("socket survived cleanup", err)
	}
}

func TestManagedLinkFrameByteBoundary(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "p6-cap-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "link.sock")
	s, err := Listen(context.Background(), socket, func(_ context.Context, f Frame) Frame {
		if f.Type == "hello" {
			return Frame{Type: "welcome", Protocol: 1}
		}
		return Frame{Type: "land_result", RequestID: f.RequestID, ReceiptState: "queued"}
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, size := range []int{524288, 524289} {
		t.Run(string(rune(size-524288+'0')), func(t *testing.T) {
			c, err := net.Dial("unix", socket)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			c.SetDeadline(time.Now().Add(time.Second))
			json.NewEncoder(c).Encode(Frame{Type: "hello", Protocol: 1, MemberID: "member", LaunchNonce: strings.Repeat("a", 64)})
			reader := bufio.NewReader(c)
			if _, err = reader.ReadString('\n'); err != nil {
				t.Fatal(err)
			}
			f := Frame{Type: "land", RequestID: "12345678-1234-4234-8234-123456789012", BatchID: "bat_test", Priority: "normal", Prompt: "x"}
			raw, _ := json.Marshal(f)
			f.Prompt = strings.Repeat("x", size-len(raw)+1)
			raw, _ = json.Marshal(f)
			if len(raw) != size {
				t.Fatal(len(raw))
			}
			if _, err = c.Write(append(raw, '\n')); err != nil {
				t.Fatal(err)
			}
			line, err := reader.ReadString('\n')
			if size == 524288 {
				if err != nil || !strings.Contains(line, `"receipt_state":"queued"`) {
					t.Fatal(line, err)
				}
			} else if netErr := (net.Error)(nil); err == nil || errors.As(err, &netErr) && netErr.Timeout() {
				t.Fatal("oversize frame was accepted", line, err)
			}
		})
	}
}
