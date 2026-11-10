package codex

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// A zero-buffer native pipe accepts no bytes until the peer reads. It also
// supports the same write deadlines as the production stdin pipe.
func TestUsageWriteBoundBackpressure(t *testing.T) {
	local, peer := net.Pipe()
	defer local.Close()
	defer peer.Close()
	c := newController(newLineTransport(peer, local), "", time.Second, false)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	returned := make(chan error, 1)
	go func() { _, err := c.ReadRateLimits(ctx); returned <- err }()
	select {
	case err := <-returned:
		if err == nil {
			t.Fatal("stalled write succeeded")
		}
	case <-time.After(time.Second):
		local.Close()
		<-returned
		t.Fatal("usage read exceeded context while native write was blocked")
	}
	// A read of the still-open peer cannot receive an abandoned request later.
	peer.SetReadDeadline(time.Now().Add(30 * time.Millisecond))
	if n, err := peer.Read(make([]byte, 4096)); n != 0 || err == nil || err == io.EOF {
		t.Fatalf("late data or closed native pipe: n=%d err=%v", n, err)
	}
}

func TestUsageWriteBoundContention(t *testing.T) {
	local, peer := net.Pipe()
	defer local.Close()
	defer peer.Close()
	c := newController(newLineTransport(peer, local), "", time.Second, false)
	firstCtx, firstCancel := context.WithCancel(context.Background())
	defer firstCancel()
	first := make(chan error, 1)
	go func() { _, err := c.ReadRateLimits(firstCtx); first <- err }()
	// Observe admission to the writer without accepting the full frame: a
	// one-byte peer read leaves the first write blocked on the remaining bytes.
	if n, err := peer.Read(make([]byte, 1)); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	secondCtx, secondCancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer secondCancel()
	second := make(chan error, 1)
	go func() { _, err := c.ReadRateLimits(secondCtx); second <- err }()
	select {
	case err := <-second:
		if err == nil {
			t.Fatal("contending read succeeded")
		}
	case <-time.After(time.Second):
		local.Close()
		<-first
		<-second
		t.Fatal("contending usage read exceeded context waiting for writer")
	}
	firstCancel()
	select {
	case <-first:
	case <-time.After(time.Second):
		local.Close()
		<-first
		t.Fatal("cancel did not release writer")
	}
	peer.SetReadDeadline(time.Now().Add(30 * time.Millisecond))
	if n, err := peer.Read(make([]byte, 4096)); n != 0 || err == nil || err == io.EOF {
		t.Fatalf("late data or closed native pipe: n=%d err=%v", n, err)
	}
}

func TestUsageWriteBoundPollerTimeoutAndExit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		local, peer := net.Pipe()
		defer local.Close()
		defer peer.Close()
		c := newController(newLineTransport(peer, local), "", time.Second, false)
		c.usage = func([]RuntimeLimitWindow) { t.Error("blocked read published windows") }
		var logs bytes.Buffer
		old := log.Writer()
		log.SetOutput(&logs)
		defer log.SetOutput(old)
		c.startUsageReadings()
		time.Sleep(11 * time.Second)
		synctest.Wait()
		if strings.Count(logs.String(), "Codex usage read failed") != 1 {
			t.Fatal(logs.String())
		}
		// The next read also reaches native backpressure. Exit must cancel that
		// physical write and finish the poller without releasing the peer.
		c.usagePoll.Trigger()
		synctest.Wait()
		close(c.done)
		c.usagePoll.Wait()
		if c.NotificationCursor() != 0 {
			t.Fatal("read changed native state")
		}
		c.mu.Lock()
		pending := len(c.pending)
		c.mu.Unlock()
		if pending != 0 {
			t.Fatal("pending read left behind", pending)
		}
		if strings.Count(logs.String(), "Codex usage read failed") != 1 {
			t.Fatal(logs.String())
		}
		peer.SetReadDeadline(time.Now().Add(time.Second))
		if n, err := peer.Read(make([]byte, 4096)); n != 0 || err == nil || err == io.EOF {
			t.Fatal(n, err)
		}
	})
}

func TestUsageWriteBoundContenderDoesNotWriteAfterRelease(t *testing.T) {
	local, peer := net.Pipe()
	defer local.Close()
	defer peer.Close()
	c := newController(newLineTransport(peer, local), "", time.Second, false)
	first := make(chan error, 1)
	go func() { first <- c.write(context.Background(), map[string]any{"method": "first"}) }()
	if n, err := peer.Read(make([]byte, 1)); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	contender := make(chan error, 1)
	go func() { _, err := c.ReadRateLimits(ctx); contender <- err }()
	select {
	case err := <-contender:
		if err == nil {
			t.Fatal("contender succeeded")
		}
	case <-time.After(time.Second):
		local.Close()
		<-first
		<-contender
		t.Fatal("contender stuck")
	}
	reader := bufio.NewReader(peer)
	peer.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := reader.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	next := make(chan error, 1)
	go func() { next <- c.write(context.Background(), map[string]any{"method": "after"}) }()
	line, err := reader.ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	if err := <-next; err != nil {
		t.Fatal(err)
	}
	var frame struct {
		Method string `json:"method"`
	}
	if json.Unmarshal(line, &frame) != nil || frame.Method != "after" {
		t.Fatalf("cancelled request written later: %s", line)
	}
	peer.SetReadDeadline(time.Now().Add(30 * time.Millisecond))
	if n, err := peer.Read(make([]byte, 4096)); n != 0 || err == nil {
		t.Fatal(n, err)
	}
}

func TestUsageWriteBoundStdioPipe(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	transport := newLineTransport(reader, writer)
	payload := bytes.Repeat([]byte("x"), 1<<20)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	returned := make(chan error, 1)
	go func() { returned <- transport.WriteMessage(ctx, payload) }()
	select {
	case err := <-returned:
		if err == nil {
			t.Fatal("backpressured pipe accepted full frame")
		}
	case <-time.After(time.Second):
		writer.Close()
		<-returned
		t.Fatal("stdio write wasn't bounded")
	}
	writer.Close()
	written, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if len(written) >= len(payload)+1 {
		t.Fatal("timed-out write completed late")
	}
}

func TestUsageWriteBoundPartialStdioFrameStopsLaterWrites(t *testing.T) {
	local, peer := net.Pipe()
	defer local.Close()
	defer peer.Close()
	transport := newLineTransport(peer, local)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	returned := make(chan error, 1)
	go func() { returned <- transport.WriteMessage(ctx, []byte("partial")) }()
	if n, err := peer.Read(make([]byte, 1)); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	cancel()
	if err := <-returned; err == nil {
		t.Fatal("partial write succeeded")
	}
	go func() { returned <- transport.WriteMessage(context.Background(), []byte("after")) }()
	select {
	case err := <-returned:
		if err == nil {
			t.Fatal("wrote into incomplete frame")
		}
	case <-time.After(time.Second):
		local.Close()
		<-returned
		t.Fatal("later write reached native stream")
	}
	peer.SetReadDeadline(time.Now().Add(30 * time.Millisecond))
	if n, err := peer.Read(make([]byte, 4096)); n != 0 || err == nil {
		t.Fatal("later write corrupted frame", n, err)
	}
}
