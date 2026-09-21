package copilot

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/google/uuid"
)

const (
	AdapterID        = "teamup.copilot"
	AdapterVersion   = "1"
	SubjectNamespace = "copilot/session-v1"
	EnqueueMethodID  = "copilot/enqueue-message"

	BridgeProtocolVersion = 1
	MaxBridgeFrameBytes   = 256 << 10
	MaxBridgePayloadBytes = 240 << 10
)

var (
	ErrFrameTooLarge  = errors.New("Copilot bridge frame exceeds the size limit")
	ErrTruncatedFrame = errors.New("Copilot bridge frame is missing its newline terminator")
	frameIDPattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
	methodPattern     = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,127}$`)
	codePattern       = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
)

// Frame is one versioned newline-delimited message on the private
// Copilot-extension/Teamup bridge. Payload schemas remain method-specific.
type Frame struct {
	Version int             `json:"version"`
	Kind    string          `json:"kind"`
	ID      string          `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
	Error   *FrameError     `json:"error,omitempty"`
}

type FrameError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Hello is supplied by the harness-owned project extension. SessionID comes
// from joinSession(), never from a model tool argument. InvocationSessionID is
// retained for the C2 root/subagent authorization gate and may be absent until
// that exact-version gate selects a trusted signal.
type Hello struct {
	SessionID           string `json:"session_id"`
	InvocationSessionID string `json:"invocation_session_id,omitempty"`
	ProjectRoot         string `json:"project_root"`
	ExtensionPID        int    `json:"extension_pid"`
}

func NewFrame(kind string) Frame {
	return Frame{Version: BridgeProtocolVersion, Kind: kind}
}

func (frame Frame) Validate() error {
	if frame.Version != BridgeProtocolVersion {
		return fmt.Errorf("unsupported Copilot bridge protocol version %d", frame.Version)
	}
	if len(frame.Payload) > MaxBridgePayloadBytes {
		return ErrFrameTooLarge
	}
	if len(frame.Payload) > 0 && !json.Valid(frame.Payload) {
		return errors.New("Copilot bridge payload is not valid JSON")
	}

	switch frame.Kind {
	case "hello":
		if frame.ID != "" || frame.Method != "" || frame.Error != nil || len(frame.Payload) == 0 {
			return errors.New("invalid Copilot bridge hello frame")
		}
		var hello Hello
		if err := DecodePayload(frame.Payload, &hello); err != nil {
			return fmt.Errorf("decode Copilot bridge hello: %w", err)
		}
		return hello.Validate()
	case "request":
		if !frameIDPattern.MatchString(frame.ID) || !methodPattern.MatchString(frame.Method) || frame.Error != nil {
			return errors.New("invalid Copilot bridge request frame")
		}
	case "response":
		if !frameIDPattern.MatchString(frame.ID) || frame.Method != "" {
			return errors.New("invalid Copilot bridge response frame")
		}
		if (len(frame.Payload) == 0) == (frame.Error == nil) {
			return errors.New("Copilot bridge response must contain exactly one of payload or error")
		}
		if frame.Error != nil {
			if !codePattern.MatchString(frame.Error.Code) || frame.Error.Message == "" ||
				strings.TrimSpace(frame.Error.Message) != frame.Error.Message || len(frame.Error.Message) > 512 {
				return errors.New("invalid Copilot bridge response error")
			}
		}
	case "event":
		if frame.ID != "" || !methodPattern.MatchString(frame.Method) || frame.Error != nil {
			return errors.New("invalid Copilot bridge event frame")
		}
	case "goodbye":
		if frame.ID != "" || frame.Method != "" || frame.Error != nil || len(frame.Payload) != 0 {
			return errors.New("invalid Copilot bridge goodbye frame")
		}
	default:
		return errors.New("invalid Copilot bridge frame kind")
	}
	return nil
}

func (hello Hello) Validate() error {
	canonical, err := canonicalSessionID(hello.SessionID)
	if err != nil || canonical != hello.SessionID {
		return errors.New("Copilot session_id must be a canonical UUID")
	}
	if hello.InvocationSessionID != "" {
		invocation, invocationErr := canonicalSessionID(hello.InvocationSessionID)
		if invocationErr != nil || invocation != hello.InvocationSessionID {
			return errors.New("Copilot invocation_session_id must be a canonical UUID when present")
		}
		if invocation != canonical {
			return errors.New("Copilot invocation_session_id does not match the foreground session")
		}
	}
	if !filepath.IsAbs(hello.ProjectRoot) || filepath.Clean(hello.ProjectRoot) != hello.ProjectRoot ||
		strings.ContainsRune(hello.ProjectRoot, 0) || len(hello.ProjectRoot) > 4096 {
		return errors.New("Copilot project_root must be a clean absolute path")
	}
	if hello.ExtensionPID <= 0 {
		return errors.New("Copilot extension_pid must be positive")
	}
	return nil
}

func canonicalSessionID(value string) (string, error) {
	parsed, err := uuid.Parse(value)
	if err != nil {
		return "", err
	}
	return parsed.String(), nil
}

// Decoder reads one bounded JSON object per newline. A partial final frame is
// rejected rather than guessed complete, because the peer may have died after
// a native effect and before transmitting its receipt.
type Decoder struct {
	reader *bufio.Reader
}

func NewDecoder(reader io.Reader) *Decoder {
	return &Decoder{reader: bufio.NewReaderSize(reader, 32<<10)}
}

func (decoder *Decoder) Decode(frame *Frame) error {
	if frame == nil {
		return errors.New("Copilot bridge frame target is nil")
	}
	line, err := decoder.readLine()
	if errors.Is(err, io.EOF) {
		return io.EOF
	}
	if err != nil {
		return err
	}
	line = bytes.TrimSuffix(line, []byte{'\n'})
	if len(line) == 0 || bytes.IndexByte(line, '\r') >= 0 {
		return errors.New("invalid Copilot bridge frame line")
	}

	var decoded Frame
	jsonDecoder := json.NewDecoder(bytes.NewReader(line))
	jsonDecoder.DisallowUnknownFields()
	if err := jsonDecoder.Decode(&decoded); err != nil {
		return fmt.Errorf("decode Copilot bridge frame: %w", err)
	}
	var trailing any
	if err := jsonDecoder.Decode(&trailing); err != io.EOF {
		return errors.New("Copilot bridge frame has trailing JSON data")
	}
	if err := decoded.Validate(); err != nil {
		return err
	}
	*frame = decoded
	return nil
}

func (decoder *Decoder) readLine() ([]byte, error) {
	line := make([]byte, 0, 32<<10)
	for {
		chunk, err := decoder.reader.ReadSlice('\n')
		if len(line)+len(chunk) > MaxBridgeFrameBytes {
			return nil, ErrFrameTooLarge
		}
		line = append(line, chunk...)
		switch {
		case err == nil:
			return line, nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF) && len(line) == 0:
			return nil, io.EOF
		case errors.Is(err, io.EOF):
			return nil, ErrTruncatedFrame
		default:
			return nil, err
		}
	}
}

// Encoder serializes complete frames under one lock so concurrent bridge
// requests cannot interleave bytes on stdout.
type Encoder struct {
	writer io.Writer
	mu     sync.Mutex
}

func NewEncoder(writer io.Writer) *Encoder {
	return &Encoder{writer: writer}
}

func (encoder *Encoder) Encode(frame Frame) error {
	if err := frame.Validate(); err != nil {
		return err
	}
	encoded, err := json.Marshal(frame)
	if err != nil {
		return fmt.Errorf("encode Copilot bridge frame: %w", err)
	}
	if len(encoded)+1 > MaxBridgeFrameBytes {
		return ErrFrameTooLarge
	}
	encoded = append(encoded, '\n')
	encoder.mu.Lock()
	defer encoder.mu.Unlock()
	for len(encoded) > 0 {
		written, err := encoder.writer.Write(encoded)
		if err != nil {
			return fmt.Errorf("write Copilot bridge frame: %w", err)
		}
		if written <= 0 || written > len(encoded) {
			return io.ErrShortWrite
		}
		encoded = encoded[written:]
	}
	return nil
}

func DecodePayload(raw json.RawMessage, target any) error {
	if len(raw) == 0 {
		return errors.New("Copilot bridge payload is required")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return errors.New("Copilot bridge payload has trailing JSON data")
	}
	return nil
}

// RunBridge implements the C1 transport/lifecycle slice. It proves the
// harness-owned hello and bounded duplex request framing without attaching a
// Teamup member or advertising model-facing chat tools; those remain gated on
// the C2 invocation and instruction-onboarding evidence.
func RunBridge(ctx context.Context, input io.Reader, output io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	stopClose := make(chan struct{})
	if closer, ok := input.(io.Closer); ok {
		go func() {
			select {
			case <-ctx.Done():
				_ = closer.Close()
			case <-stopClose:
			}
		}()
	}
	defer close(stopClose)

	decoder, encoder := NewDecoder(input), NewEncoder(output)
	var first Frame
	if err := decoder.Decode(&first); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, io.EOF) {
			return errors.New("Copilot bridge closed before hello")
		}
		return err
	}
	if first.Kind != "hello" {
		return errors.New("Copilot bridge first frame must be hello")
	}
	var hello Hello
	if err := DecodePayload(first.Payload, &hello); err != nil {
		return fmt.Errorf("decode Copilot bridge hello: %w", err)
	}
	ready, _ := json.Marshal(map[string]any{
		"adapter_id": AdapterID, "adapter_version": AdapterVersion,
		"native_subject": hello.SessionID, "chat_enabled": false,
	})
	if err := encoder.Encode(Frame{
		Version: BridgeProtocolVersion, Kind: "event", Method: "bridge.ready", Payload: ready,
	}); err != nil {
		return err
	}

	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		var frame Frame
		err := decoder.Decode(&frame)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		switch frame.Kind {
		case "goodbye":
			return nil
		case "request":
			response := Frame{Version: BridgeProtocolVersion, Kind: "response", ID: frame.ID}
			if frame.Method == "bridge.ping" {
				response.Payload = json.RawMessage(`{"ok":true,"chat_enabled":false}`)
			} else {
				response.Error = &FrameError{
					Code: "not_ready", Message: "Copilot Teamup chat is disabled until the C2 authorization gates pass",
				}
			}
			if err := encoder.Encode(response); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unexpected Copilot bridge %s frame", frame.Kind)
		}
	}
}
