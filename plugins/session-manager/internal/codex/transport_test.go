package codex

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

type nopWriteCloser struct{ io.Writer }

func (writer nopWriteCloser) Close() error { return nil }

func TestLineTransportPreservesMessageBoundaries(t *testing.T) {
	var output bytes.Buffer
	transport := newLineTransport(strings.NewReader("{\"id\":1}\n{\"method\":\"ready\"}\n"), nopWriteCloser{Writer: &output})
	first, err := transport.ReadMessage()
	if err != nil || string(first) != `{"id":1}` {
		t.Fatalf("first message=%q err=%v", first, err)
	}
	second, err := transport.ReadMessage()
	if err != nil || string(second) != `{"method":"ready"}` {
		t.Fatalf("second message=%q err=%v", second, err)
	}
	if _, err = transport.ReadMessage(); !errors.Is(err, io.EOF) {
		t.Fatalf("terminal read=%v", err)
	}
	if err = transport.WriteMessage(context.Background(), []byte(`{"id":2,"result":{}}`)); err != nil {
		t.Fatal(err)
	}
	if output.String() != "{\"id\":2,\"result\":{}}\n" {
		t.Fatalf("framed output=%q", output.String())
	}
}

func TestLineTransportCompleteNativeContentAndEmptyWrite(t *testing.T) {
	large := strings.Repeat("x", (1<<20)+1)
	transport := newLineTransport(strings.NewReader(large+"\n"), nopWriteCloser{Writer: io.Discard})
	if received, err := transport.ReadMessage(); err != nil || string(received) != large {
		t.Fatalf("complete native observation was rejected or truncated: %v", err)
	}
	if err := transport.WriteMessage(context.Background(), nil); err == nil {
		t.Fatal("empty output was accepted")
	}
	if err := transport.WriteMessage(context.Background(), bytes.Repeat([]byte{'x'}, (1<<20)+1)); err != nil {
		t.Fatalf("complete native input was rejected by an unproved outgoing cap: %v", err)
	}
}
