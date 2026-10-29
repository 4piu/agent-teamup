package opencode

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
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/settings"
)

const (
	QueueWakeRouteID = "opencode/queue-wake"
	SteerWakeRouteID = "opencode/steer-wake"

	bridgeProtocolVersion = 1
	// The bridge carries whole model-facing results, so its frames are sized
	// from the largest configurable result, not a separate fixed limit.
	maximumFrameBytes    = settings.MaxToolResultBytesCeiling + 64<<10
	maximumPayloadBytes  = settings.MaxToolResultBytesCeiling + 48<<10
	bridgeRequestTimeout = 10 * time.Second
)

var (
	errFrameTooLarge  = errors.New("OpenCode bridge frame exceeds the size limit")
	errTruncatedFrame = errors.New("OpenCode bridge frame is missing its newline terminator")
	frameIDPattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
	methodPattern     = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,127}$`)
	codePattern       = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
)

type bridgeFrame struct {
	Version int             `json:"version"`
	Kind    string          `json:"kind"`
	ID      string          `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
	Error   *bridgeError    `json:"error,omitempty"`
}

type bridgeError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type bridgeHello struct {
	SessionID       string                      `json:"session_id"`
	ProjectRoot     string                      `json:"project_root"`
	PluginPID       int                         `json:"plugin_pid"`
	ExpectedRoomID  string                      `json:"expected_room_id"`
	PinnedMember    *connectorchat.PinnedMember `json:"pinned_member,omitempty"`
	ChildGeneration uint64                      `json:"child_generation"`
}

func (frame bridgeFrame) validate() error {
	if frame.Version != bridgeProtocolVersion {
		return fmt.Errorf("unsupported OpenCode bridge protocol version %d", frame.Version)
	}
	if len(frame.Payload) > maximumPayloadBytes {
		return errFrameTooLarge
	}
	if len(frame.Payload) > 0 && !json.Valid(frame.Payload) {
		return errors.New("OpenCode bridge payload is not valid JSON")
	}
	switch frame.Kind {
	case "hello":
		if frame.ID != "" || frame.Method != "" || frame.Error != nil || len(frame.Payload) == 0 {
			return errors.New("invalid OpenCode bridge hello frame")
		}
		var hello bridgeHello
		if err := decodePayload(frame.Payload, &hello); err != nil {
			return fmt.Errorf("decode OpenCode bridge hello: %w", err)
		}
		return hello.validate()
	case "request":
		if !frameIDPattern.MatchString(frame.ID) || !methodPattern.MatchString(frame.Method) || frame.Error != nil {
			return errors.New("invalid OpenCode bridge request frame")
		}
	case "response":
		if !frameIDPattern.MatchString(frame.ID) || frame.Method != "" || (len(frame.Payload) == 0) == (frame.Error == nil) {
			return errors.New("invalid OpenCode bridge response frame")
		}
		if frame.Error != nil && (!codePattern.MatchString(frame.Error.Code) || frame.Error.Message == "" ||
			strings.TrimSpace(frame.Error.Message) != frame.Error.Message || len(frame.Error.Message) > 512) {
			return errors.New("invalid OpenCode bridge response error")
		}
	case "event":
		if frame.ID != "" || !methodPattern.MatchString(frame.Method) || frame.Error != nil {
			return errors.New("invalid OpenCode bridge event frame")
		}
	case "goodbye":
		if frame.ID != "" || frame.Method != "" || frame.Error != nil || len(frame.Payload) != 0 {
			return errors.New("invalid OpenCode bridge goodbye frame")
		}
	default:
		return errors.New("invalid OpenCode bridge frame kind")
	}
	return nil
}

func (hello bridgeHello) validate() error {
	if hello.ChildGeneration == 0 || hello.ChildGeneration > 9007199254740991 {
		return errors.New("OpenCode child_generation must be a positive safe integer")
	}
	if hello.PinnedMember != nil {
		if err := hello.PinnedMember.Validate(); err != nil {
			return err
		}
	}
	if !sessionIDPattern.MatchString(hello.SessionID) {
		return errors.New("OpenCode session_id is invalid")
	}
	if !filepath.IsAbs(hello.ProjectRoot) || filepath.Clean(hello.ProjectRoot) != hello.ProjectRoot ||
		strings.ContainsRune(hello.ProjectRoot, 0) || len(hello.ProjectRoot) > 4096 {
		return errors.New("OpenCode project_root must be a clean absolute path")
	}
	if hello.PluginPID <= 0 {
		return errors.New("OpenCode plugin_pid must be positive")
	}
	if hello.ExpectedRoomID != "" {
		if err := identity.Validate(hello.ExpectedRoomID, "prj"); err != nil {
			return fmt.Errorf("OpenCode expected_room_id is invalid: %w", err)
		}
	}
	return nil
}

type bridgeDecoder struct{ reader *bufio.Reader }

func newBridgeDecoder(reader io.Reader) *bridgeDecoder {
	return &bridgeDecoder{reader: bufio.NewReaderSize(reader, 32<<10)}
}

func (decoder *bridgeDecoder) decode(frame *bridgeFrame) error {
	if frame == nil {
		return errors.New("OpenCode bridge frame target is nil")
	}
	line, err := decoder.readLine()
	if err != nil {
		return err
	}
	line = bytes.TrimSuffix(line, []byte{'\n'})
	if len(line) == 0 || bytes.IndexByte(line, '\r') >= 0 {
		return errors.New("invalid OpenCode bridge frame line")
	}
	var decoded bridgeFrame
	reader := json.NewDecoder(bytes.NewReader(line))
	reader.DisallowUnknownFields()
	if err := reader.Decode(&decoded); err != nil {
		return fmt.Errorf("decode OpenCode bridge frame: %w", err)
	}
	var trailing any
	if err := reader.Decode(&trailing); err != io.EOF {
		return errors.New("OpenCode bridge frame has trailing JSON data")
	}
	if err := decoded.validate(); err != nil {
		return err
	}
	*frame = decoded
	return nil
}

func (decoder *bridgeDecoder) readLine() ([]byte, error) {
	line := make([]byte, 0, 32<<10)
	for {
		chunk, err := decoder.reader.ReadSlice('\n')
		if len(line)+len(chunk) > maximumFrameBytes {
			return nil, errFrameTooLarge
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
			return nil, errTruncatedFrame
		default:
			return nil, err
		}
	}
}

type bridgeEncoder struct {
	writer io.Writer
	mu     sync.Mutex
}

func newBridgeEncoder(writer io.Writer) *bridgeEncoder { return &bridgeEncoder{writer: writer} }

func (encoder *bridgeEncoder) encode(frame bridgeFrame) error {
	if err := frame.validate(); err != nil {
		return err
	}
	data, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	if len(data)+1 > maximumFrameBytes {
		return errFrameTooLarge
	}
	data = append(data, '\n')
	encoder.mu.Lock()
	defer encoder.mu.Unlock()
	for len(data) > 0 {
		written, err := encoder.writer.Write(data)
		if err != nil {
			return err
		}
		if written <= 0 || written > len(data) {
			return io.ErrShortWrite
		}
		data = data[written:]
	}
	return nil
}

func decodePayload(raw json.RawMessage, target any) error {
	if len(raw) == 0 {
		return errors.New("OpenCode bridge payload is required")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return errors.New("OpenCode bridge payload has trailing JSON data")
	}
	return nil
}

// persistentRoom is what the bridge needs from one logical room session: the
// model-facing tools, native status, and the live mailbox wake-ups of its
// current session. The bridge keeps no input ledger and reports nothing back.
type persistentRoom interface {
	connectorchat.OwnMemberReader
	connectorchat.ToolRoom
	connectorchat.RenderedToolRoom
	connectorchat.LeavingRoom
	EnsureConnected(context.Context) error
	UpdateStatus(context.Context, localroom.AgentStatus) error
	UpdateRuntime(context.Context, connectorchat.RuntimePatch) error
	NextMailboxWake(context.Context) (connectorchat.MailboxWake, error)
	IsCurrentSession(uint64) bool
}

type persistentRoomFactory func(context.Context, string, string) (persistentRoom, error)

func newPersistentRoom(parent context.Context, subject, expectedRoomID string) (persistentRoom, error) {
	return persistentRoomWithProfile(parent, subject, expectedRoomID, connectorchat.Profile{
		AdapterID: AdapterID, AdapterVersion: AdapterVersion, SubjectNamespace: SubjectNamespace,
		DisplayPrefix: "OpenCode", Description: "OpenCode persistent project-plugin conversation",
	})
}

func newManagedPersistentRoom(parent context.Context, subject, _ string) (persistentRoom, error) {
	return persistentRoomWithProfile(parent, subject, "", managedBootstrapProfile())
}

func managedBootstrapProfile() connectorchat.Profile {
	return connectorchat.Profile{
		AdapterID: "opencode-service", AdapterVersion: AdapterVersion, SubjectNamespace: SubjectNamespace,
		DisplayPrefix: "OpenCode", Description: "Managed OpenCode conversation",
	}
}

func persistentRoomWithProfile(parent context.Context, subject, expectedRoomID string, profile connectorchat.Profile) (persistentRoom, error) {
	managed, err := connectorchat.ManagedContextFromEnvironment(profile.SubjectNamespace, subject)
	if err != nil {
		return nil, err
	}
	if managed != nil {
		parent = connectorchat.Passive(parent)
	}
	return localroom.New(parent, localroom.Options{
		ManagedContext: managed,
		// A managed worker's startup attachment is not a use: its manager
		// runs inside the running server.
		Profile:        profile,
		ExpectedRoomID: expectedRoomID,
		Subject:        subject, NativeSupport: connectorchat.NativeSupport{Queue: true, Steer: true},
		InitialStatus: localroom.AgentStatus{Status: "unknown"},
	})
}

// bridgeShutdownTimeout bounds a BYOC bridge's whole shutdown.
var bridgeShutdownTimeout = bridgeRequestTimeout

// RunBridge binds one OpenCode project-plugin root session to one persistent
// Teamup room session. Project and native identity are supplied by the trusted
// plugin hello, never by a model-facing tool argument.
func RunBridge(ctx context.Context, input io.Reader, output io.Writer) error {
	if os.Getenv("TEAMUP_OPENCODE_MANAGED") == "1" {
		// The project plugin and bridge inherit this managed-mode flag only
		// from a manager-owned OpenCode controller. BYOC remains on its own
		// adapter policy.
		return runBridge(ctx, input, output, newManagedPersistentRoom, false)
	}
	return runBYOCBridge(ctx, input, output, true, func(parent context.Context, hello bridgeHello) *byocOwner {
		return newBYOCOwner(parent, hello.SessionID, func(setup, lifetime context.Context) (ownedRoom, error) {
			return newBYOCRoom(setup, lifetime, hello.SessionID, hello.ExpectedRoomID)
		}, func(ctx context.Context, key string) (localroom.JoinResult, error) {
			return localroom.Enroll(ctx, byocOptions(hello.SessionID, hello.ExpectedRoomID), key)
		})
	})
}

// acceptHello reads and verifies the plugin hello: the bound project root, the
// launching plugin process and, when required, the installed room pin.
func acceptHello(ctx context.Context, decoder *bridgeDecoder, requireRoomPin bool) (bridgeHello, string, error) {
	var first bridgeFrame
	if err := decoder.decode(&first); err != nil {
		if ctx.Err() != nil {
			return bridgeHello{}, "", ctx.Err()
		}
		if errors.Is(err, io.EOF) {
			return bridgeHello{}, "", errors.New("OpenCode bridge closed before hello")
		}
		return bridgeHello{}, "", err
	}
	if first.Kind != "hello" {
		return bridgeHello{}, "", errors.New("OpenCode bridge first frame must be hello")
	}
	var hello bridgeHello
	if err := decodePayload(first.Payload, &hello); err != nil {
		return bridgeHello{}, "", err
	}
	workingRoot, err := canonicalDirectory(".")
	if err != nil {
		return bridgeHello{}, "", fmt.Errorf("resolve OpenCode bridge working directory: %w", err)
	}
	helloRoot, err := canonicalDirectory(hello.ProjectRoot)
	if err != nil || helloRoot != workingRoot {
		return bridgeHello{}, "", errors.New("OpenCode bridge project root does not match its working directory")
	}
	if hello.PluginPID != os.Getppid() {
		return bridgeHello{}, "", errors.New("OpenCode bridge launcher does not match the plugin process")
	}
	if requireRoomPin {
		if err := identity.Validate(hello.ExpectedRoomID, "prj"); err != nil {
			return bridgeHello{}, "", fmt.Errorf("OpenCode plugin has no valid expected Teamup room ID; reinstall the connector: %w", err)
		}
		intentCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		err := verifyOpenCodeRoomIntent(intentCtx, workingRoot, hello.ExpectedRoomID)
		cancel()
		if err != nil {
			return bridgeHello{}, "", err
		}
	}
	return hello, workingRoot, nil
}

func encodeReady(encoder *bridgeEncoder, sessionID string) error {
	ready, _ := json.Marshal(map[string]any{
		"adapter_id": AdapterID, "adapter_version": AdapterVersion,
		"native_subject": sessionID, "chat_enabled": true,
	})
	return encoder.encode(bridgeFrame{Version: bridgeProtocolVersion, Kind: "event", Method: "bridge.ready", Payload: ready})
}

// runBYOCBridge reports ready before any core session; attachment, join and
// delivery all go through one owner bound to the hello's session.
func runBYOCBridge(ctx context.Context, input io.Reader, output io.Writer, requireRoomPin bool, newOwner func(context.Context, bridgeHello) *byocOwner) (resultErr error) {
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
	decoder, encoder := newBridgeDecoder(input), newBridgeEncoder(output)
	hello, projectRoot, err := acceptHello(ctx, decoder, requireRoomPin)
	if err != nil {
		return err
	}
	bridgeCtx, cancelBridge := context.WithCancel(ctx)
	defer cancelBridge()
	pins, err := connectorchat.NewPinOwner(hello.PinnedMember)
	if err != nil {
		return err
	}
	bridgeCtx = connectorchat.WithPinOwner(bridgeCtx, pins)
	owner := newOwner(bridgeCtx, hello)
	owner.projectRoot = projectRoot
	owner.onLand = func(land mailLandEvent) error {
		err := encoder.encode(landFrame(land))
		if err != nil {
			cancelBridge()
			if closer, ok := input.(io.Closer); ok {
				_ = closer.Close()
			}
		}
		return err
	}
	owner.onPin = func(pin connectorchat.PinnedMember, fresh bool) error {
		payload, err := json.Marshal(map[string]any{"child_generation": hello.ChildGeneration, "pinned_member": pin, "fresh_join": fresh})
		if err != nil {
			return err
		}
		return encoder.encode(bridgeFrame{Version: bridgeProtocolVersion, Kind: "event", Method: "bridge.membership", Payload: payload})
	}
	var handlers sync.WaitGroup
	// One bounded shutdown owns cancellation, fencing and drain: requests are
	// cancelled, the owner fences and closes its rooms, and any request still
	// running past the bound is reported rather than waited for.
	defer func() {
		cancelBridge()
		closeCtx, cancel := context.WithTimeout(context.Background(), bridgeShutdownTimeout)
		defer cancel()
		err := owner.Close(closeCtx)
		finished := make(chan struct{})
		go func() { handlers.Wait(); close(finished) }()
		select {
		case <-finished: // completion first: a spent budget is no failure here
		default:
			select {
			case <-finished:
			case <-closeCtx.Done():
				err = errors.Join(err, fmt.Errorf("OpenCode bridge requests did not finish: %w", closeCtx.Err()))
			}
		}
		resultErr = errors.Join(resultErr, err)
	}()
	if err := encodeReady(encoder, hello.SessionID); err != nil {
		return err
	}
	owner.start()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		var frame bridgeFrame
		err := decoder.decode(&frame)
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
				return fmt.Errorf("unexpected OpenCode bridge event %s", frame.Method)
			}
			if err := owner.landResult(frame.Payload); err != nil {
				return err
			}
		case "request":
			handlers.Add(1)
			go func(request bridgeFrame) {
				defer handlers.Done()
				if err := writePolicyResponse(bridgeCtx, request, owner.dispatch, encoder.encode); err != nil {
					cancelBridge()
					if closer, ok := input.(io.Closer); ok {
						_ = closer.Close()
					}
				}
			}(frame)
		default:
			return fmt.Errorf("unexpected OpenCode bridge %s frame", frame.Kind)
		}
	}
}

// runBridge serves a managed OpenCode session: its manager owns the room
// attachment, so there is no join, pin or replacement here.
func runBridge(ctx context.Context, input io.Reader, output io.Writer, factory persistentRoomFactory, requireRoomPin bool) error {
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

	decoder, encoder := newBridgeDecoder(input), newBridgeEncoder(output)
	hello, projectRoot, err := acceptHello(ctx, decoder, requireRoomPin)
	if err != nil {
		return err
	}
	if hello.PinnedMember != nil {
		return errors.New("managed OpenCode bridge cannot carry a BYOC membership pin")
	}
	bridgeCtx, cancelBridge := context.WithCancel(ctx)
	defer cancelBridge()
	room, err := factory(bridgeCtx, hello.SessionID, hello.ExpectedRoomID)
	if err != nil {
		return fmt.Errorf("attach OpenCode Teamup room: %w", err)
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), bridgeRequestTimeout)
		defer cancel()
		_ = room.Close(closeCtx)
	}()
	if err := encodeReady(encoder, hello.SessionID); err != nil {
		return err
	}

	bridge := &managedBridge{room: room, projectRoot: projectRoot}
	var handlers sync.WaitGroup
	defer func() { cancelBridge(); handlers.Wait() }()
	handlers.Add(1)
	go func() {
		defer handlers.Done()
		runMailboxWakes(connectorchat.Passive(bridgeCtx), room, func(wake mailboxWakeEvent) {
			if err := encodeWake(encoder, wake); err != nil {
				cancelBridge()
				if closer, ok := input.(io.Closer); ok {
					_ = closer.Close()
				}
			}
		})
	}()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		var frame bridgeFrame
		err := decoder.decode(&frame)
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
			handlers.Add(1)
			go func(request bridgeFrame) {
				defer handlers.Done()
				if err := writePolicyResponse(bridgeCtx, request, bridge.dispatch, encoder.encode); err != nil {
					cancelBridge()
					if closer, ok := input.(io.Closer); ok {
						_ = closer.Close()
					}
				}
			}(frame)
		default:
			return fmt.Errorf("unexpected OpenCode bridge %s frame", frame.Kind)
		}
	}
}

func verifyOpenCodeRoomIntent(ctx context.Context, workingRoot, expectedRoomID string) error {
	selected, err := project.Discover(ctx, workingRoot)
	if err != nil {
		return fmt.Errorf("discover OpenCode Teamup room: %w", err)
	}
	if selected.Binding.ProjectID != expectedRoomID {
		return fmt.Errorf("OpenCode connector belongs to Teamup room %s, but this directory resolves to %s; reinstall the connector here", expectedRoomID, selected.Binding.ProjectID)
	}
	return nil
}

func canonicalDirectory(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return "", errors.New("path is not an existing directory")
	}
	return filepath.Clean(resolved), nil
}

func handleBridgeRequest(ctx context.Context, bridge *managedBridge, frame bridgeFrame) bridgeFrame {
	return encodeBridgeResult(frame, func() (any, error) {
		return bridge.dispatch(ctx, frame.Method, frame.Payload)
	})
}

func encodeBridgeResult(frame bridgeFrame, dispatch func() (any, error)) bridgeFrame {
	response := bridgeFrame{Version: bridgeProtocolVersion, Kind: "response", ID: frame.ID}
	result, err := dispatch()
	if err != nil {
		message := strings.TrimSpace(err.Error())
		if len(message) > 512 {
			message = message[:512]
		}
		code := "request_failed"
		if errors.Is(err, connectorchat.ErrUnsupportedToolMethod) {
			code = "unsupported_method"
		}
		response.Error = &bridgeError{Code: code, Message: message}
		return response
	}
	payload, err := json.Marshal(result)
	if err != nil {
		response.Error = &bridgeError{Code: "internal_error", Message: "encode OpenCode bridge response"}
		return response
	}
	response.Payload = payload
	if len(payload) > maximumPayloadBytes {
		response.Payload = nil
		response.Error = &bridgeError{Code: "response_too_large", Message: "Teamup response is too large; narrow or paginate the request"}
		return response
	}
	response.Payload = payload
	return response
}

// managedBridge presents instruction changes for the one managed room. The
// room's own pending list is captured into presentation, which every result
// decorates and consumes exactly as far as it presented.
type managedBridge struct {
	room        persistentRoom
	projectRoot string

	mu           sync.Mutex
	presentation instructionPresentation
	nativeIdle   bool
}

// identityReply is the bridge.identity payload. The OpenCode plugin accepts exactly this shape (AT: managed attach);
// the contract test in this package runs the real plugin against it.
func identityReply(memberID string, authorityEpoch int64, nativeSubject string) map[string]any {
	return map[string]any{"member_id": memberID, "authority_epoch": authorityEpoch, "native_subject": nativeSubject}
}

func (bridge *managedBridge) dispatch(ctx context.Context, method string, payload json.RawMessage) (any, error) {
	requestCtx, cancel := context.WithTimeout(ctx, bridgeRequestTimeout)
	defer cancel()
	room := bridge.room
	switch method {
	case "bridge.ping":
		if err := requireEmptyPayload(payload); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "chat_enabled": true}, nil
	case "bridge.identity":
		if err := requireEmptyPayload(payload); err != nil {
			return nil, err
		}
		attachment := room.Attachment()
		if attachment.MemberID == "" || attachment.NativeSubject == "" {
			return nil, errors.New("OpenCode Teamup attachment identity is unavailable")
		}
		return identityReply(attachment.MemberID, attachment.AuthorityEpoch, attachment.NativeSubject), nil
	case "chat.onboard":
		if err := requireEmptyPayload(payload); err != nil {
			return nil, err
		}
		// Onboarding runs from the prompt hook: background work. It presents
		// identity only and consumes no instruction change.
		if err := room.EnsureConnected(connectorchat.Passive(requestCtx)); err != nil {
			return nil, err
		}
		bridge.mu.Lock()
		bridge.presentation.capture(room)
		attachment := room.Attachment()
		defer bridge.mu.Unlock()
		if err := bridge.presentation.roomPolicy.capture(room); err != nil {
			return nil, err
		}
		value := map[string]any{"attached": true, "hint": managedOnboardHint, "attachment": map[string]any{
			"member_id": attachment.MemberID, "authority_epoch": attachment.AuthorityEpoch}}
		selected := bridge.presentation.roomPolicy.pending.Clone()
		if selected != nil {
			if err := joinRoomPolicy(value, &selected.Instructions); err != nil {
				return nil, err
			}
		}
		if err := presentBridgeOutput(ctx, value); err != nil {
			return nil, err
		}
		bridge.presentation.roomPolicy.consume(room, selected)
		return value, nil
	case "chat.instruction_updates":
		if err := requireEmptyPayload(payload); err != nil {
			return nil, err
		}
		bridge.mu.Lock()
		defer bridge.mu.Unlock()
		bridge.presentation.capture(room)
		return map[string]any{"changed": bridge.presentation.takeChanged()}, nil
	case "session.signal":
		status, err := decodeSignal(payload)
		if err != nil {
			return nil, err
		}
		bridge.mu.Lock()
		bridge.nativeIdle = false
		bridge.mu.Unlock()
		if err := room.UpdateStatus(connectorchat.Passive(requestCtx), status); err != nil {
			return nil, err
		}
		bridge.mu.Lock()
		bridge.nativeIdle = status.Status == "idle"
		bridge.mu.Unlock()
		return map[string]any{"recorded": true}, nil
	case "session.runtime":
		patch, err := decodeRuntime(payload)
		if err != nil {
			return nil, err
		}
		if !patch.Empty() {
			if err := room.UpdateRuntime(connectorchat.Passive(requestCtx), patch); err != nil {
				return nil, err
			}
		}
		return map[string]any{"recorded": true}, nil
	}
	tool, ok := cutChatMethod(method)
	if !ok {
		return nil, connectorchat.ErrUnsupportedToolMethod
	}
	if err := validateModelTool(tool, payload); err != nil {
		return nil, err
	}
	base, presentation, err := executeModelTool(requestCtx, room, bridge.projectRoot, tool, payload, nil)
	if err != nil {
		return nil, err
	}
	// Selection and consumption share one critical section; decoration is
	// pure measurement, so concurrent results never present one change twice.
	bridge.mu.Lock()
	bridge.presentation.capture(room)
	if err := bridge.presentation.roomPolicy.capture(room); err != nil {
		bridge.mu.Unlock()
		return nil, err
	}
	result := base
	if !base.RoomPolicyRead {
		var withPolicy connectorchat.RenderedMailbox
		withPolicy, err = connectorchat.DecorateRoomInstructions(base, bridge.presentation.roomPolicy.pending, presentation)
		if err == nil {
			result, err = connectorchat.DecorateMailboxInstructions(withPolicy, bridge.presentation.pendingList(), presentation)
		}
		if err == nil {
			result, err = connectorchat.DecorateBuildNotice(result, room, presentation)
		}
	}

	if err != nil {
		bridge.mu.Unlock()
		return nil, err
	}
	if err := presentBridgeOutput(ctx, result.Text); err != nil {
		bridge.mu.Unlock()
		return nil, err
	}
	bridge.presentation.roomPolicy.consume(room, result.PresentedRoomInstructions)
	connectorchat.ConsumePresentedBuildNotice(room, result.PresentedBuildNotice)
	bridge.presentation.consumePresented(result.PresentedInstructions)
	bridge.mu.Unlock()
	connectorchat.ReportMailboxSeen(requestCtx, room, result)
	return result.Text, nil
}

// decodeSignal maps a native session signal to the published status. Only a
// native observation implies busy or idle; attachment alone implies nothing.
func decodeSignal(payload json.RawMessage) (localroom.AgentStatus, error) {
	var input struct {
		Kind string `json:"kind"`
	}
	if err := decodePayload(payload, &input); err != nil {
		return localroom.AgentStatus{}, err
	}
	status := localroom.AgentStatus{Status: "unknown"}
	now := time.Now().UTC()
	switch input.Kind {
	case "working":
		status.Status, status.ObservedAt = "busy", &now
	case "idle":
		status.Status, status.ObservedAt = "idle", &now
	case "waiting", "unknown":
	default:
		return localroom.AgentStatus{}, errors.New("invalid OpenCode session signal")
	}
	return status, nil
}

// runtimeSource names the OpenCode session read as the source of each item.
const runtimeSource = "opencode.session"

// decodeRuntime maps the plugin's read of the exact native session to a
// runtime patch. All four keys are required; a value the session lacked is
// null and its item is left out, never sent as zero.
func decodeRuntime(payload json.RawMessage) (connectorchat.RuntimePatch, error) {
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(payload, &keys); err != nil || len(keys) != 4 {
		return connectorchat.RuntimePatch{}, errors.New("invalid OpenCode session runtime")
	}
	for _, key := range []string{"observed_at", "model_id", "variant", "cost_usd"} {
		if _, present := keys[key]; !present {
			return connectorchat.RuntimePatch{}, errors.New("invalid OpenCode session runtime")
		}
	}
	var input struct {
		ObservedAt *time.Time `json:"observed_at"`
		ModelID    *string    `json:"model_id"`
		Variant    *string    `json:"variant"`
		CostUSD    *float64   `json:"cost_usd"`
	}
	if err := decodePayload(payload, &input); err != nil || input.ObservedAt == nil {
		return connectorchat.RuntimePatch{}, errors.New("invalid OpenCode session runtime")
	}
	at := input.ObservedAt.UTC()
	var patch connectorchat.RuntimePatch
	if input.ModelID != nil {
		patch.Model = &connectorchat.RuntimeModel{ID: *input.ModelID, Effort: input.Variant, ObservedAt: at, Source: runtimeSource}
	}
	if input.CostUSD != nil {
		patch.SessionCost = &connectorchat.RuntimeSessionCost{USD: *input.CostUSD, ObservedAt: at, Source: runtimeSource}
	}
	if err := patch.Validate(); err != nil {
		return connectorchat.RuntimePatch{}, fmt.Errorf("invalid OpenCode session runtime: %w", err)
	}
	return patch, nil
}

func requireEmptyPayload(payload json.RawMessage) error {
	var input struct{}
	return decodePayload(payload, &input)
}
