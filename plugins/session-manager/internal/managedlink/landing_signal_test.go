package managedlink

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const signalRequest = "12345678-1234-4234-8234-123456789012"

type signalLink struct {
	server *Server
	enc    *json.Encoder
	reader *bufio.Reader
}

// signalServer welcomes member "mem_worker"; onLand runs inside the handler of
// each land frame, before its result is written, as an adapter's signal can.
func signalServer(t *testing.T, receipt string, onLand func(*Server, Frame)) *signalLink {
	t.Helper()
	dir, err := os.MkdirTemp("", "seen-link-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	var server *Server
	path := testLinkPath(t, filepath.Join(dir, "host-link.sock"))
	server, err = Listen(context.Background(), path, func(_ context.Context, f Frame) Frame {
		if f.Type == "hello" {
			return Frame{Type: "welcome", Protocol: 1}
		}
		if onLand != nil {
			onLand(server, f)
		}
		result := Frame{Type: "land_result", RequestID: f.RequestID, ReceiptState: receipt}
		if receipt == "refused" {
			result.Reason = "no"
		}
		return result
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { server.Close() })
	c, err := dialTestLink(t, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(3 * time.Second))
	l := &signalLink{server: server, enc: json.NewEncoder(c), reader: bufio.NewReader(c)}
	l.enc.Encode(Frame{Type: "hello", Protocol: 1, MemberID: "mem_worker", LaunchNonce: strings.Repeat("a", 64)})
	if line, err := l.reader.ReadString('\n'); err != nil || !strings.Contains(line, "welcome") {
		t.Fatal(line, err)
	}
	return l
}
func (l *signalLink) land(id string) {
	l.enc.Encode(Frame{Type: "land", RequestID: id, BatchID: "bat_test", Priority: "normal", Prompt: "Hello"})
}
func (l *signalLink) next(t *testing.T) Frame {
	t.Helper()
	line, err := l.reader.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	var f Frame
	if err = json.Unmarshal([]byte(line), &f); err != nil {
		t.Fatal(line, err)
	}
	return f
}
func (l *signalLink) quiet(t *testing.T) {
	t.Helper()
	// A barrier: the next land's result must come with no frame before it.
	l.land("22222222-2222-4222-8222-222222222222")
	if f := l.next(t); f.Type != "land_result" || f.RequestID != "22222222-2222-4222-8222-222222222222" {
		t.Fatalf("unexpected frame before the barrier's result: %+v", f)
	}
}

func TestStartedFrameFollowsTheLandingsResultEvenWhenSignalledFirst(t *testing.T) {
	l := signalServer(t, "queued", func(s *Server, f Frame) { s.Started("mem_worker", f.RequestID) })
	l.land(signalRequest)
	if f := l.next(t); f.Type != "land_result" || f.ReceiptState != "queued" {
		t.Fatalf("first frame %+v", f)
	}
	if f := l.next(t); f.Type != "land_started" || f.RequestID != signalRequest || f.Reason != "" {
		t.Fatalf("second frame %+v", f)
	}
}

// The first verdict signalled before land_result is written is the one sent;
// a later signal for the same request never replaces it.
func TestFirstVerdictHeldBeforeTheResultIsTheOneSent(t *testing.T) {
	l := signalServer(t, "queued", func(s *Server, f Frame) {
		s.Dropped("mem_worker", f.RequestID, "first")
		s.Started("mem_worker", f.RequestID)
	})
	l.land(signalRequest)
	if f := l.next(t); f.Type != "land_result" || f.ReceiptState != "queued" {
		t.Fatalf("first frame %+v", f)
	}
	if f := l.next(t); f.Type != "land_dropped" || f.RequestID != signalRequest || f.Reason != "first" {
		t.Fatalf("second frame %+v", f)
	}
	l.quiet(t)
}

func TestDroppedFrameCarriesTheReasonAndComesOnce(t *testing.T) {
	l := signalServer(t, "queued", nil)
	l.land(signalRequest)
	if f := l.next(t); f.Type != "land_result" {
		t.Fatalf("%+v", f)
	}
	l.server.Dropped("mem_worker", signalRequest, "Claude Code needs you.")
	l.server.Dropped("mem_worker", signalRequest, "again")
	l.server.Started("mem_worker", signalRequest)
	if f := l.next(t); f.Type != "land_dropped" || f.RequestID != signalRequest || f.Reason != "Claude Code needs you." {
		t.Fatalf("%+v", f)
	}
	l.quiet(t)
}

func TestNoFrameForARefusedUnknownOrOtherMembersLanding(t *testing.T) {
	refused := signalServer(t, "refused", func(s *Server, f Frame) { s.Started("mem_worker", f.RequestID) })
	refused.land(signalRequest)
	if f := refused.next(t); f.Type != "land_result" || f.ReceiptState != "refused" {
		t.Fatalf("%+v", f)
	}
	refused.server.Started("mem_worker", signalRequest)
	refused.quiet(t)

	queued := signalServer(t, "queued", nil)
	queued.server.Started("mem_worker", signalRequest)                        // never landed
	queued.server.Dropped("mem_other", signalRequest, "Claude Code stopped.") // not connected
	queued.land(signalRequest)
	if f := queued.next(t); f.Type != "land_result" {
		t.Fatalf("%+v", f)
	}
	queued.server.Started("mem_other", signalRequest) // another member
	queued.quiet(t)
}
