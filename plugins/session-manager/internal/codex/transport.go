package codex

import (
	"bufio"
	"errors"
	"io"
)

// messageTransport preserves one complete App Server JSON-RPC envelope per
// message. The stable stdio profile uses JSONL; the attachable profile can add
// WebSocket framing without changing controller request/response semantics.
type messageTransport interface {
	ReadMessage() ([]byte, error)
	WriteMessage([]byte) error
	Close() error
}

type lineTransport struct {
	scanner *bufio.Scanner
	writer  io.WriteCloser
}

func newLineTransport(reader io.Reader, writer io.WriteCloser) *lineTransport {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), maximumLine)
	return &lineTransport{scanner: scanner, writer: writer}
}

func (transport *lineTransport) ReadMessage() ([]byte, error) {
	if transport == nil || transport.scanner == nil {
		return nil, errors.New("stdio transport has no reader")
	}
	if !transport.scanner.Scan() {
		if err := transport.scanner.Err(); err != nil {
			return nil, err
		}
		return nil, io.EOF
	}
	return append([]byte(nil), transport.scanner.Bytes()...), nil
}

func (transport *lineTransport) WriteMessage(message []byte) error {
	if transport == nil || transport.writer == nil {
		return errors.New("stdio transport has no writer")
	}
	if len(message) == 0 || len(message) > maximumLine {
		return errors.New("invalid stdio message size")
	}
	framed := make([]byte, len(message)+1)
	copy(framed, message)
	framed[len(message)] = '\n'
	_, err := transport.writer.Write(framed)
	return err
}

func (transport *lineTransport) Close() error {
	if transport == nil || transport.writer == nil {
		return nil
	}
	return transport.writer.Close()
}
