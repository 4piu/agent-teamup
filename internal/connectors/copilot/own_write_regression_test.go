//go:build !windows

package copilot

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"golang.org/x/sys/unix"
)

// This case uses the actual encoder and OS pipe. Only the receipt duration is
// shortened; prompt size remains a legal production landing.
func f1Port(encoder *Encoder, entered chan struct{}) *ownDeliveryPort {
	return newOwnDeliveryPort(func(land landPayload) error {
		if entered != nil {
			close(entered)
		}
		return encoder.land(land)
	})
}

func TestOwnBlockedWriteTimeout(t *testing.T)      { testOwnBlockedWrite(t, false) }
func TestOwnBlockedWriteCancellation(t *testing.T) { testOwnBlockedWrite(t, true) }
func testOwnBlockedWrite(t *testing.T, cancellation bool) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	encoder := NewEncoder(writer)
	entered := make(chan struct{})
	port := f1Port(encoder, entered)
	port.receiptTimeout = 30 * time.Millisecond
	if cancellation {
		port.receiptTimeout = time.Hour
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan localroom.DeliveryResult, 1)
	go func() {
		done <- port.Submit(ctx, connectorchat.Prompt{BatchID: "bat_blocked", Text: strings.Repeat("x", 196000)}, false)
	}()
	<-entered
	if cancellation {
		// Give the real pipe time to fill before canceling an in-progress Write.
		time.Sleep(30 * time.Millisecond)
		cancel()
	}
	select {
	case got := <-done:
		if got.Outcome != localroom.DeliveryUncertain {
			t.Fatalf("outcome=%+v", got)
		}
	case <-time.After(500 * time.Millisecond):
		reader.Close()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("fixture did not drain")
		}
		t.Fatal("blocked write ignored receipt timeout/cancellation")
	}
	// An incomplete frame makes this stream unusable. Never append another
	// frame or leave the original Write alive to finish after Submit returns.
	next := make(chan error, 1)
	go func() {
		next <- encoder.Encode(Frame{Version: BridgeProtocolVersion, Kind: "event", Method: "test.next", Payload: json.RawMessage(`{}`)})
	}()
	select {
	case err := <-next:
		if err == nil {
			t.Fatal("encoder reused after abandoned frame")
		}
	case <-time.After(500 * time.Millisecond):
		reader.Close()
		<-next
		t.Fatal("next encoder acquisition blocked after abandoned write")
	}
	writer.Close()
	data, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "test.next") || strings.Contains(string(data), "\n") {
		t.Fatalf("abandoned/next frame completed: %d bytes", len(data))
	}
	var frame Frame
	if err := NewDecoder(strings.NewReader(string(data))).Decode(&frame); !errors.Is(err, ErrTruncatedFrame) {
		t.Fatalf("partial frame accepted: %v", err)
	}
}

// A queued canceled submission must leave the active whole frame intact and
// must not materialize after the active encoder releases its gate.
func TestOwnQueuedWriteTimeout(t *testing.T)      { testOwnQueuedWrite(t, false) }
func TestOwnQueuedWriteCancellation(t *testing.T) { testOwnQueuedWrite(t, true) }

type f1StartedWriter struct {
	*os.File
	entered chan struct{}
	once    sync.Once
}

func (w *f1StartedWriter) Write(b []byte) (int, error) {
	w.once.Do(func() { close(w.entered) })
	return w.File.Write(b)
}

func testOwnQueuedWrite(t *testing.T, cancellation bool) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	entered := make(chan struct{})
	encoder := NewEncoder(&f1StartedWriter{File: writer, entered: entered})
	activeCtx, stopActive := context.WithTimeout(context.Background(), 3*time.Second)
	defer stopActive()
	active := make(chan error, 1)
	go func() {
		active <- encoder.EncodeContext(activeCtx, Frame{Version: BridgeProtocolVersion, Kind: "event", Method: "test.active", Payload: json.RawMessage(`"` + strings.Repeat("x", 196000) + `"`)})
	}()
	<-entered
	queued := make(chan struct{})
	port := f1Port(encoder, queued)
	port.receiptTimeout = 30 * time.Millisecond
	if cancellation {
		port.receiptTimeout = time.Hour
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan localroom.DeliveryResult, 1)
	go func() {
		done <- port.Submit(ctx, connectorchat.Prompt{BatchID: "bat_queued", Text: "queued must not appear"}, false)
	}()
	<-queued
	if cancellation {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}
	select {
	case got := <-done:
		if got.Outcome != localroom.DeliveryUncertain {
			t.Fatalf("queued=%+v", got)
		}
	case <-time.After(500 * time.Millisecond):
		reader.Close()
		<-active
		<-done
		t.Fatal("queued encoder acquisition ignored cancellation")
	}
	// Drain the valid active frame only after the queued operation has returned.
	read := make(chan []byte, 1)
	go func() { b, _ := io.ReadAll(reader); read <- b }()
	if err := <-active; err != nil {
		t.Fatal(err)
	}
	if err := encoder.Encode(Frame{Version: BridgeProtocolVersion, Kind: "event", Method: "test.next", Payload: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	writer.Close()
	data := <-read
	decoder := NewDecoder(strings.NewReader(string(data)))
	for _, method := range []string{"test.active", "test.next"} {
		var frame Frame
		if err := decoder.Decode(&frame); err != nil || frame.Method != method {
			t.Fatalf("wanted %s: %+v %v", method, frame, err)
		}
	}
	var extra Frame
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		t.Fatalf("late queued frame: %+v %v", extra, err)
	}
}

// Stdout inherited by a Go process is a blocking, non-pollable os.File.
// Verify the production preparation makes that exact class of pipe abortable.
func TestOwnInheritedPipeWriteTimeout(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	fd, err := unix.Dup(int(writer.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	inherited := os.NewFile(uintptr(fd), "inherited-stdout")
	defer inherited.Close()
	if err := inherited.SetWriteDeadline(time.Now().Add(time.Second)); !errors.Is(err, os.ErrNoDeadline) {
		t.Fatalf("fixture must be non-pollable: %v", err)
	}
	output, closeOutput, err := bridgeOutput(inherited)
	if err != nil {
		t.Fatal(err)
	}
	defer closeOutput()
	encoder := NewEncoder(output)
	failed := make(chan struct{})
	encoder.onFailure = func(error) { close(failed) }
	port := f1Port(encoder, nil)
	port.receiptTimeout = 30 * time.Millisecond
	done := make(chan localroom.DeliveryResult, 1)
	go func() {
		done <- port.Submit(context.Background(), connectorchat.Prompt{BatchID: "bat_inherited", Text: strings.Repeat("x", 196000)}, false)
	}()
	select {
	case got := <-done:
		if got.Outcome != localroom.DeliveryUncertain {
			t.Fatalf("inherited=%+v", got)
		}
	case <-time.After(500 * time.Millisecond):
		reader.Close()
		<-done
		t.Fatal("inherited stdout write ignored timeout")
	}
	select {
	case <-failed:
	default:
		t.Fatal("failed stream did not close its bridge lifetime")
	}
	inherited.Close()
	writer.Close()
	data, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) == 0 || strings.Contains(string(data), "\n") {
		t.Fatalf("expected abandoned partial frame, got %d bytes", len(data))
	}
}
