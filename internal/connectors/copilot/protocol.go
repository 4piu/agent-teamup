package copilot

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/google/uuid"
)

const (
	AdapterID        = "teamup.copilot"
	AdapterVersion   = "1"
	SubjectNamespace = "copilot"
	EnqueueMethodID  = "copilot/enqueue-message"

	BridgeProtocolVersion = 1
	MaxBridgeFrameBytes   = 256 << 10
	MaxBridgePayloadBytes = 240 << 10
)

var (
	ErrFrameTooLarge          = errors.New("Copilot bridge frame exceeds the size limit")
	ErrTruncatedFrame         = errors.New("Copilot bridge frame is missing its newline terminator")
	errBridgeResponseTooLarge = errors.New("Teamup response is too large; narrow or paginate the request")
	frameIDPattern            = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
	methodPattern             = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,127}$`)
	codePattern               = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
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
// from joinSession(), never from a model tool argument or tool-handler
// invocation identity.
type Hello struct {
	SessionID       string                      `json:"session_id"`
	ProjectRoot     string                      `json:"project_root"`
	ExtensionPID    int                         `json:"extension_pid"`
	ExpectedRoomID  string                      `json:"expected_room_id"`
	PinnedMember    *connectorchat.PinnedMember `json:"pinned_member,omitempty"`
	ChildGeneration uint64                      `json:"child_generation"`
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
	if hello.ChildGeneration == 0 || hello.ChildGeneration > 9007199254740991 {
		return errors.New("Copilot child_generation must be a positive safe integer")
	}
	if hello.PinnedMember != nil {
		if err := hello.PinnedMember.Validate(); err != nil {
			return err
		}
	}
	canonical, err := canonicalSessionID(hello.SessionID)
	if err != nil || canonical != hello.SessionID {
		return errors.New("Copilot session_id must be a canonical UUID")
	}
	if !filepath.IsAbs(hello.ProjectRoot) || filepath.Clean(hello.ProjectRoot) != hello.ProjectRoot ||
		strings.ContainsRune(hello.ProjectRoot, 0) || len(hello.ProjectRoot) > 4096 {
		return errors.New("Copilot project_root must be a clean absolute path")
	}
	if hello.ExtensionPID <= 0 {
		return errors.New("Copilot extension_pid must be positive")
	}
	if err := identity.Validate(hello.ExpectedRoomID, "prj"); err != nil {
		return fmt.Errorf("Copilot expected_room_id is invalid: %w", err)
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

type publicAttachment struct {
	MemberID       string        `json:"member_id"`
	AuthorityEpoch int64         `json:"authority_epoch"`
	ChannelIDs     []string      `json:"channel_ids"`
	Instructions   []instruction `json:"instructions"`
}

func modelAttachment(value attachment) publicAttachment {
	return publicAttachment{
		MemberID: value.MemberID, AuthorityEpoch: value.AuthorityEpoch, ChannelIDs: value.ChannelIDs, Instructions: value.Instructions,
	}
}

// RunBridge binds the SDK-owned native UUID to one Teamup agent session. The
// private bridge never accepts project or subject identity from a model-facing
// tool request.
func RunBridge(ctx context.Context, input io.Reader, output io.Writer) (resultErr error) {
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
	workingDirectory, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("resolve Copilot bridge working directory: %w", err)
	}
	workingDirectory, err = filepath.EvalSymlinks(workingDirectory)
	if err != nil {
		return fmt.Errorf("resolve Copilot bridge project root: %w", err)
	}
	helloRoot, err := filepath.EvalSymlinks(hello.ProjectRoot)
	if err != nil || filepath.Clean(helloRoot) != filepath.Clean(workingDirectory) {
		return errors.New("Copilot bridge project root does not match its working directory")
	}
	if hello.ExtensionPID != os.Getppid() {
		return errors.New("Copilot bridge launcher does not match the extension process")
	}
	bridgeCtx, cancelBridge := context.WithCancel(ctx)
	defer cancelBridge()
	intentCtx, cancelIntent := context.WithTimeout(bridgeCtx, 2*time.Second)
	err = verifyCopilotRoomIntent(intentCtx, helloRoot, hello.ExpectedRoomID)
	cancelIntent()
	if err != nil {
		return err
	}
	pins, err := connectorchat.NewPinOwner(hello.PinnedMember)
	if err != nil {
		return err
	}
	bridgeCtx = connectorchat.WithPinOwner(bridgeCtx, pins)
	owner := newBridgeOwner(bridgeCtx, hello)
	owner.onWake = func(prompt string) {
		payload, err := json.Marshal(map[string]any{"prompt": prompt})
		if err == nil {
			err = encoder.Encode(Frame{Version: BridgeProtocolVersion, Kind: "event", Method: "mailbox.wake", Payload: payload})
		}
		if err != nil {
			cancelBridge()
			if closer, ok := input.(io.Closer); ok {
				_ = closer.Close()
			}
		}
	}
	owner.onPin = func(pin connectorchat.PinnedMember, fresh bool) error {
		payload, err := json.Marshal(map[string]any{"child_generation": hello.ChildGeneration, "pinned_member": pin, "fresh_join": fresh})
		if err != nil {
			return err
		}
		return encoder.Encode(Frame{Version: BridgeProtocolVersion, Kind: "event", Method: "bridge.membership", Payload: payload})
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), roomRequestTimeout)
		defer cancel()
		resultErr = errors.Join(resultErr, owner.Close(closeCtx))
	}()
	ready, _ := json.Marshal(map[string]any{
		"adapter_id": AdapterID, "adapter_version": AdapterVersion,
		"native_subject": hello.SessionID, "chat_enabled": true,
	})
	if err := encoder.Encode(Frame{
		Version: BridgeProtocolVersion, Kind: "event", Method: "bridge.ready", Payload: ready,
	}); err != nil {
		return err
	}

	owner.start() // a passive, lookup-only attach after transport readiness; it waits while the server is down
	var requests sync.WaitGroup
	defer func() { cancelBridge(); requests.Wait() }()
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
			requests.Add(1)
			go func(frame Frame) {
				defer requests.Done()
				response := encodeBridgeResult(frame, owner.dispatch, bridgeCtx)
				if encoder.Encode(response) != nil {
					cancelBridge()
					if closer, ok := input.(io.Closer); ok {
						_ = closer.Close()
					}
				}
			}(frame)
		default:
			return fmt.Errorf("unexpected Copilot bridge %s frame", frame.Kind)
		}
	}
}

func handleBridgeRequest(ctx context.Context, room *copilotRoom, frame Frame) Frame {
	return encodeBridgeResult(frame, func(ctx context.Context, method string, payload json.RawMessage) (any, error) {
		return dispatchBridgeRequest(ctx, room, method, payload)
	}, ctx)
}

func encodeBridgeResult(frame Frame, dispatch func(context.Context, string, json.RawMessage) (any, error), ctx context.Context) Frame {
	response := Frame{Version: BridgeProtocolVersion, Kind: "response", ID: frame.ID}
	result, err := dispatch(ctx, frame.Method, frame.Payload)
	if err != nil {
		message := strings.TrimSpace(err.Error())
		if len(message) > 512 {
			message = message[:512]
		}
		code := "request_failed"
		if errors.Is(err, connectorchat.ErrUnsupportedToolMethod) {
			code = "unsupported_method"
		}
		if errors.Is(err, errBridgeResponseTooLarge) {
			code = "response_too_large"
		}
		response.Error = &FrameError{Code: code, Message: message}
		return response
	}
	payload, marshalErr := json.Marshal(result)
	if marshalErr != nil {
		response.Error = &FrameError{Code: "internal_error", Message: "encode Copilot bridge response"}
		return response
	}
	if len(payload) > MaxBridgePayloadBytes {
		response.Error = &FrameError{Code: "response_too_large", Message: "Teamup response is too large; narrow or paginate the request"}
		return response
	}
	response.Payload = payload
	return response
}

func dispatchBridgeRequest(ctx context.Context, room *copilotRoom, method string, payload json.RawMessage) (any, error) {
	result, err := dispatchBridgeOperation(ctx, room, method, payload)
	// Hook/private operations never consume context intended for a model-facing
	// response. An explicit instruction read already presents the full context.
	if err == nil {
		switch method {
		case "chat.status", "chat.snapshot", "chat.history", "chat.inbox", "chat.send", "chat.acknowledge":
			if value, ok := result.(map[string]any); ok {
				room.presentPendingInstructions(value)
			}
		}
	}
	return result, err
}

// Drain only when the decorated payload fits the existing bridge boundary.
// Optional context must not turn an already-committed operation into a failure.
func (room *copilotRoom) presentPendingInstructions(value map[string]any) {
	room.mu.Lock()
	defer room.mu.Unlock()
	room.collectInstructionUpdatesLocked()
	if len(room.pendingInstructions) == 0 {
		return
	}
	value["instruction_updates"] = append([]instruction(nil), room.pendingInstructions...)
	if err := checkBridgeResponseSize(value); err != nil {
		delete(value, "instruction_updates")
		return
	}
	room.pendingInstructions = nil
}

func checkBridgeResponseSize(value any) error {
	payload, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("encode Copilot bridge response: %w", err)
	}
	if len(payload) > MaxBridgePayloadBytes {
		return errBridgeResponseTooLarge
	}
	return nil
}

func dispatchBridgeOperation(ctx context.Context, room *copilotRoom, method string, payload json.RawMessage) (any, error) {
	requestCtx, cancel := context.WithTimeout(ctx, roomRequestTimeout)
	defer cancel()
	if passiveBridgeOperation(method) {
		requestCtx = connectorchat.Passive(requestCtx)
	}
	switch method {
	case "bridge.ping":
		if err := requireEmptyPayload(payload); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "chat_enabled": true}, nil
	case "chat.onboard":
		if err := requireEmptyPayload(payload); err != nil {
			return nil, err
		}
		value, err := room.refreshAndAttachment(requestCtx)
		return modelAttachment(value), err
	case "chat.status":
		if err := requireEmptyPayload(payload); err != nil {
			return nil, err
		}
		value, err := room.refreshAndAttachment(requestCtx)
		value.Instructions = nil // pending instructions accompany the result once
		return map[string]any{"attached": err == nil, "connected": err == nil, "attachment": modelAttachment(value)}, err
	case "chat.instructions":
		if err := requireEmptyPayload(payload); err != nil {
			return nil, err
		}
		value, err := room.presentInstructions(requestCtx)
		return modelAttachment(value), err
	case "chat.snapshot":
		if err := requireEmptyPayload(payload); err != nil {
			return nil, err
		}
		value, err := room.snapshot(requestCtx)
		return value, err
	case "chat.history":
		var input historyInput
		if err := DecodePayload(payload, &input); err != nil {
			return nil, err
		}
		value, err := room.history(requestCtx, input, false)
		return value, err
	case "chat.inbox":
		var input historyInput
		if err := DecodePayload(payload, &input); err != nil {
			return nil, err
		}
		if input.ChannelID != "" || input.SenderMemberID != "" || input.RecipientMemberID != "" || input.ReplyToMessageID != "" || input.Priority != "" {
			return nil, errors.New("inbox accepts only sequence and limit filters")
		}
		value, err := room.history(requestCtx, input, true)
		return value, err
	case "chat.instruction_updates":
		if err := requireEmptyPayload(payload); err != nil {
			return nil, err
		}
		return map[string]any{"changed": room.takeInstructionUpdate()}, nil
	case "chat.send":
		var input sendInput
		if err := DecodePayload(payload, &input); err != nil {
			return nil, err
		}
		return room.send(requestCtx, input)
	case "chat.acknowledge":
		var input struct {
			ThroughSequence int64 `json:"through_sequence"`
		}
		if err := DecodePayload(payload, &input); err != nil {
			return nil, err
		}
		return room.acknowledge(requestCtx, input.ThroughSequence)
	case "chat.leave":
		var input connectorchat.LeaveInput
		if err := DecodePayload(payload, &input); err != nil {
			return nil, err
		}
		return room.Leave(requestCtx, input)
	case "session.signal":
		var input struct {
			Kind      string `json:"kind"`
			ErrorType string `json:"error_type,omitempty"`
		}
		if err := DecodePayload(payload, &input); err != nil {
			return nil, err
		}
		if err := room.observeNativeSignal(ctx, input.Kind, input.ErrorType, time.Now().UTC()); err != nil {
			return nil, err
		}
		return map[string]any{"recorded": true}, nil
	default:
		return nil, connectorchat.ErrUnsupportedToolMethod
	}
}

func requireEmptyPayload(payload json.RawMessage) error {
	var input struct{}
	return DecodePayload(payload, &input)
}

// passiveBridgeOperation reports the extension's background operations: the
// SessionStart onboarding and session signals. They never start the server;
// a lost connection goes dormant.
func passiveBridgeOperation(method string) bool {
	switch method {
	case "chat.onboard", "session.signal":
		return true
	}
	return false
}
