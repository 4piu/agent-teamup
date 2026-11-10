package codex

import (
	"bufio"
	"context"
	"errors"
	"io"
	"time"
)

// messageTransport preserves one complete App Server JSON-RPC envelope per
// message. The stable stdio profile uses JSONL; the attachable profile can add
// WebSocket framing without changing controller request/response semantics.
type messageTransport interface {
	ReadMessage() ([]byte, error)
	WriteMessage(context.Context, []byte) error
	Close() error
}

type lineTransport struct {
	reader *bufio.Reader
	writer io.WriteCloser
	// Writes are serialized by the controller. A partial JSONL frame cannot
	// be followed by another request without corrupting its framing.
	writeErr error
}

func newLineTransport(reader io.Reader, writer io.WriteCloser) *lineTransport {
	return &lineTransport{reader: bufio.NewReader(reader), writer: writer}
}

func (transport *lineTransport) ReadMessage() ([]byte, error) {
	if transport == nil || transport.reader == nil {
		return nil, errors.New("stdio transport has no reader")
	}
	line, err := transport.reader.ReadBytes('\n')
	if err != nil {
		return nil, err
	}
	return line[:len(line)-1], nil
}

func (transport *lineTransport) WriteMessage(ctx context.Context, message []byte) error {
	if transport == nil || transport.writer == nil {
		return errors.New("stdio transport has no writer")
	}
	if transport.writeErr != nil {
		return transport.writeErr
	}
	if len(message) == 0 {
		return errors.New("invalid stdio message size")
	}
	framed := make([]byte, len(message)+1)
	copy(framed, message)
	framed[len(message)] = '\n'
	count, err := writeNativeContext(ctx, transport.writer, framed)
	if err == nil && count != len(framed) {
		err = io.ErrShortWrite
	}
	if count > 0 && count < len(framed) && err != nil {
		transport.writeErr = err
	}
	return err
}

func (transport *lineTransport) Close() error {
	if transport == nil || transport.writer == nil {
		return nil
	}
	return transport.writer.Close()
}

// writeNativeContext performs the actual write synchronously. Cancellation only
// advances its I/O deadline: no writer goroutine can outlive the caller and
// send a timed-out request later. Deadline callbacks finish before the shared
// writer is released, so they cannot expire the next request's write.
func writeNativeContext(ctx context.Context, writer io.Writer, frame []byte) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if ctx.Done() == nil {
		return writer.Write(frame)
	}
	deadlines, ok := writer.(interface{ SetWriteDeadline(time.Time) error })
	if !ok {
		return 0, errors.New("native writer does not support write deadlines")
	}
	deadline, _ := ctx.Deadline()
	if err := deadlines.SetWriteDeadline(deadline); err != nil {
		return 0, err
	}
	cancelled := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { _ = deadlines.SetWriteDeadline(time.Now()); close(cancelled) })
	defer func() {
		if !stop() {
			<-cancelled
		}
		_ = deadlines.SetWriteDeadline(time.Time{})
	}()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	n, err := writer.Write(frame)
	if err != nil && ctx.Err() != nil {
		return n, ctx.Err()
	}
	return n, err
}
