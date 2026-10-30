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
	"unicode/utf8"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

const (
	AdapterID        = "teamup.copilot"
	AdapterVersion   = "1"
	SubjectNamespace = "copilot"
	EnqueueRouteID   = "copilot/enqueue"

	BridgeProtocolVersion = 2
	// The bridge carries whole model-facing results, so its frames are sized
	// from the largest configurable result, not a separate fixed limit.
	MaxBridgeFrameBytes   = settings.MaxToolResultBytesCeiling + 64<<10
	MaxBridgePayloadBytes = settings.MaxToolResultBytesCeiling + 48<<10
)

var (
	errOutdatedExtension      = errors.New("The Teamup extension for Copilot is out of date. Run `teamup-core connector copilot install` in this project again.")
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
		return errOutdatedExtension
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

// Encoder serializes whole frames. A failed/abandoned write permanently
// fences the stream: a partial JSON line must never precede another frame.
type Encoder struct {
	writer    io.Writer
	gate      chan struct{}
	failed    error // protected by gate
	onFailure func(error)
}

func NewEncoder(writer io.Writer) *Encoder {
	return &Encoder{writer: writer, gate: make(chan struct{}, 1)}
}

func (encoder *Encoder) Encode(frame Frame) error {
	return encoder.EncodeContext(context.Background(), frame)
}

func (encoder *Encoder) EncodeContext(ctx context.Context, frame Frame) error {
	if err := ctx.Err(); err != nil {
		return err
	}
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
	select {
	case encoder.gate <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-encoder.gate }()
	// Check again after acquisition: a canceled waiter must never write later.
	if err := ctx.Err(); err != nil {
		return err
	}
	if encoder.failed != nil {
		return encoder.failed
	}
	if ctx.Done() != nil {
		writer, ok := encoder.writer.(interface{ SetWriteDeadline(time.Time) error })
		if !ok {
			return errors.New("Copilot bridge writer does not support cancellation")
		}
		deadline, _ := ctx.Deadline()
		if err := writer.SetWriteDeadline(deadline); err != nil {
			return err
		}
		interrupted := make(chan struct{})
		stop := context.AfterFunc(ctx, func() {
			_ = writer.SetWriteDeadline(time.Now())
			close(interrupted)
		})
		defer func() {
			// Join the interrupt before releasing the gate/resetting its deadline.
			// Otherwise a late callback could interrupt the next frame's write.
			if !stop() {
				<-interrupted
			}
			_ = writer.SetWriteDeadline(time.Time{})
		}()
	}
	for len(encoded) > 0 {
		written, err := encoder.writer.Write(encoded)
		if err == nil && (written <= 0 || written > len(encoded)) {
			err = io.ErrShortWrite
		}
		if err != nil {
			encoder.failed = fmt.Errorf("write Copilot bridge frame: %w", err)
			if encoder.onFailure != nil {
				encoder.onFailure(encoder.failed)
			}
			if closer, ok := encoder.writer.(io.Closer); ok {
				_ = closer.Close()
			}
			return encoder.failed
		}
		encoded = encoded[written:]
	}
	return nil
}

func (encoder *Encoder) land(land landPayload) error {
	payload, err := json.Marshal(land)
	if err != nil {
		return err
	}
	return encoder.EncodeContext(land.ctx, Frame{Version: BridgeProtocolVersion, Kind: "event", Method: "mail.land", Payload: payload})
}

// The inherited stdout File is normally in blocking mode and is not in Go's
// poller. Duplicate it into a pollable, nonblocking File before the first
// bridge write, so cancellation deadlines interrupt an actual OS pipe Write.
func bridgeOutput(output io.Writer) (io.Writer, func(), error) {
	file, ok := output.(*os.File)
	if !ok {
		return output, func() {}, nil
	}
	raw, err := file.SyscallConn()
	if err != nil {
		return nil, nil, err
	}
	var fd int
	var dupErr error
	if err = raw.Control(func(original uintptr) {
		fd, dupErr = unix.FcntlInt(original, unix.F_DUPFD_CLOEXEC, 0)
	}); err != nil {
		return nil, nil, err
	}
	if dupErr != nil {
		return nil, nil, dupErr
	}
	if err = unix.SetNonblock(fd, true); err != nil {
		_ = unix.Close(fd)
		return nil, nil, err
	}
	pollable := os.NewFile(uintptr(fd), file.Name())
	if err = pollable.SetWriteDeadline(time.Time{}); err != nil {
		_ = pollable.Close()
		return nil, nil, err
	}
	return pollable, func() { _ = pollable.Close() }, nil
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

	decoder := NewDecoder(input)
	var first Frame
	if err := decoder.Decode(&first); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, io.EOF) {
			return errors.New("Copilot bridge closed before hello")
		}
		if errors.Is(err, errOutdatedExtension) {
			(&localroom.Room{}).LogDiagnostic(err.Error())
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
	output, closeOutput, err := bridgeOutput(output)
	if err != nil {
		return err
	}
	defer closeOutput()
	encoder := NewEncoder(output)
	// A writer can fail after the decoder sees EOF, or as shutdown cancels
	// an admitted response. Retain the first error until requests and the
	// delivery actor have drained; closing input must not turn it into success.
	writeFailure := make(chan error, 1)
	defer func() {
		select {
		case err := <-writeFailure:
			if !errors.Is(resultErr, err) {
				resultErr = errors.Join(resultErr, err)
			}
		default:
		}
	}()
	failWrite := func(err error) {
		// The CLI treats caller cancellation as a clean exit. Cancellation of an
		// admitted response during our own EOF shutdown is an output failure,
		// not caller cancellation, and must not inherit that classification.
		if errors.Is(err, context.Canceled) && ctx.Err() == nil {
			err = fmt.Errorf("write Copilot bridge frame: %v", err)
		}
		select {
		case writeFailure <- err:
		default:
		}
		cancelBridge()
		if closer, ok := input.(io.Closer); ok {
			_ = closer.Close()
		}
	}
	encoder.onFailure = failWrite
	encode := func(frame Frame) error { return encoder.EncodeContext(bridgeCtx, frame) }
	owner.onLand = encoder.land
	owner.onPin = func(pin connectorchat.PinnedMember, fresh bool) error {
		payload, err := json.Marshal(map[string]any{"child_generation": hello.ChildGeneration, "pinned_member": pin, "fresh_join": fresh})
		if err != nil {
			return err
		}
		return encode(Frame{Version: BridgeProtocolVersion, Kind: "event", Method: "bridge.membership", Payload: payload})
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
	if err := encode(Frame{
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
		case "event":
			if frame.Method != "mail.land_result" {
				return fmt.Errorf("unexpected Copilot bridge event %s", frame.Method)
			}
			result, err := decodeLandResult(frame.Payload)
			if err != nil {
				return err
			}
			owner.observeLand(result)
		case "request":
			requests.Add(1)
			go func(frame Frame) {
				defer requests.Done()
				if err := writePolicyResponse(bridgeCtx, frame, owner.dispatch, encode); err != nil {
					failWrite(err)
				}
			}(frame)
		default:
			return fmt.Errorf("unexpected Copilot bridge %s frame", frame.Kind)
		}
	}
}

func encodeBridgeResult(frame Frame, dispatch func(context.Context, string, json.RawMessage) (any, error), ctx context.Context) Frame {
	response := Frame{Version: BridgeProtocolVersion, Kind: "response", ID: frame.ID}
	result, err := dispatch(ctx, frame.Method, frame.Payload)
	if err != nil {
		message := strings.TrimSpace(err.Error())
		if len(message) > 512 {
			end := 512
			for end > 0 && !utf8.RuneStart(message[end]) {
				end--
			}
			message = strings.TrimSpace(message[:end])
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
	if tool := strings.TrimPrefix(method, "chat."); strings.HasPrefix(method, "chat.") && connectorchat.RoomAdminTool(tool) {
		return connectorchat.ExecuteRoomAdmin(ctx, room, tool, payload)
	}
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
		// Identity only: channels page through room_snapshot, and pending
		// instructions accompany the result through the decoration.
		value, err := room.refreshAndAttachment(requestCtx)
		return map[string]any{"attached": err == nil, "connected": err == nil,
			"attachment": map[string]any{"member_id": value.MemberID, "authority_epoch": value.AuthorityEpoch}}, err
	case "chat.inbox", "chat.message", "chat.acknowledge", "chat.history", "chat.snapshot", "chat.instructions",
		"chat.react_add", "chat.react_remove", "chat.reactions",
		"chat." + connectorchat.ToolQuestionBatchSubmit, "chat." + connectorchat.ToolQuestionBatchWithdraw, "chat." + connectorchat.ToolQuestionBatches:
		rendered, err := room.mailboxTool(requestCtx, renderedBridgeMethods[method], payload)
		if err != nil {
			return nil, err
		}
		return rendered.Text, nil
	case "chat.send":
		var input sendInput
		if err := DecodePayload(payload, &input); err != nil {
			return nil, err
		}
		return room.send(requestCtx, input)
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
