package claudedriver

import (
	"bufio"
	"context"
	"encoding/json"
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
	})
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
