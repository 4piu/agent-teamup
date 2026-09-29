package opencode

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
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
	"github.com/google/uuid"
)

const (
	QueueMethodID          = "opencode/queue-message"
	SteerMethodID          = "opencode/steer-message"
	InterruptSteerMethodID = "opencode/interrupt-and-steer"

	bridgeProtocolVersion = 1
	maximumFrameBytes     = 256 << 10
	maximumPayloadBytes   = 240 << 10
	bridgeRequestTimeout  = 10 * time.Second
	deliveryPageSize      = 100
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
	SessionID      string `json:"session_id"`
	ProjectRoot    string `json:"project_root"`
	PluginPID      int    `json:"plugin_pid"`
	ExpectedRoomID string `json:"expected_room_id"`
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

type persistentRoom interface {
	connectorchat.ToolRoom
	EnsureConnected(context.Context) error
	PendingDeliveries(context.Context, string, int) ([]connectorchat.DeliveryDocument, error)
	StartDelivery(context.Context, string, int64) (connectorchat.StartedDelivery, error)
	FinishDelivery(context.Context, connectorchat.DeliveryDocument, connectorchat.DeliveryOutcome) error
	UpdateStatus(context.Context, localroom.AgentStatus) error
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
	return localroom.New(parent, localroom.Options{
		Profile:        profile,
		ExpectedRoomID: expectedRoomID,
		Subject:        subject, Methods: openCodeMethods(),
		AvailabilityState: "available", WorkState: "unknown",
	})
}

func openCodeMethods() []localroom.MethodAdvertisement {
	empty := map[string]any{"type": "object", "additionalProperties": false}
	result := func(delivery string, interrupted bool) map[string]any {
		required := []string{"native_message_id", "delivery"}
		properties := map[string]any{
			"native_message_id": map[string]any{"type": "string", "minLength": 1, "maxLength": 256},
			"delivery":          map[string]any{"type": "string", "enum": []string{delivery}},
		}
		if interrupted {
			required = append(required, "interrupted")
			properties["interrupted"] = map[string]any{"type": "boolean"}
		}
		return map[string]any{
			"type": "object", "additionalProperties": false, "required": required, "properties": properties,
		}
	}
	return []localroom.MethodAdvertisement{
		{MethodID: QueueMethodID, ContractVersion: 1, DisplayLabel: "Queue message", MaximumArgumentsBytes: 2,
			ArgumentsSchema: empty, ResultSchema: result("queue", false),
			SuccessBoundary: "OpenCode durably admitted the exact message to the bound session queue."},
		{MethodID: SteerMethodID, ContractVersion: 1, DisplayLabel: "Steer active session", MaximumArgumentsBytes: 2,
			ArgumentsSchema: empty, ResultSchema: result("steer", false),
			SuccessBoundary: "OpenCode promoted the exact message as steering input for the bound session."},
		{MethodID: InterruptSteerMethodID, ContractVersion: 1, DisplayLabel: "Interrupt and steer", MaximumArgumentsBytes: 2,
			ArgumentsSchema: empty, ResultSchema: result("steer", true),
			SuccessBoundary: "OpenCode admitted the exact steering message, requested interrupt-and-resume, and promoted that message into the bound session; the result reports whether an active execution was interrupted."},
	}
}

type claimedDelivery struct {
	Delivery        connectorchat.DeliveryDocument
	Prompt          string
	NativeMessageID string
}

type nativeOutcome struct {
	state           string
	code            string
	summary         string
	nativeMessageID string
	interrupted     bool
	hasInterrupted  bool
}

type bridgeState struct {
	mu            sync.Mutex
	generation    string
	active        *claimedDelivery
	effectStarted bool
	terminal      *nativeOutcome
}

func newBridgeState() *bridgeState { return &bridgeState{generation: uuid.NewString()} }

func nativeMessageID(deliveryID string) string {
	digest := sha256.Sum256([]byte(deliveryID))
	return fmt.Sprintf("msg_teamup_%x", digest[:16])
}

func (state *bridgeState) claim(ctx context.Context, room persistentRoom) (map[string]any, error) {
	state.mu.Lock()
	if state.active != nil {
		active, terminal := state.active, state.terminal
		state.mu.Unlock()
		if terminal != nil {
			if err := state.recordTerminal(ctx, room, active, *terminal); err != nil {
				return nil, err
			}
			return map[string]any{"delivery": nil}, nil
		}
		return map[string]any{"delivery": mapDelivery(state.generation, active)}, nil
	}
	state.mu.Unlock()

	memberID := room.Attachment().MemberID
	pending, err := room.PendingDeliveries(ctx, memberID, deliveryPageSize)
	if err != nil || len(pending) == 0 {
		return map[string]any{"delivery": nil}, err
	}
	for _, candidate := range pending {
		started, startErr := room.StartDelivery(ctx, candidate.ID, candidate.Revision)
		if startErr != nil {
			return nil, startErr
		}
		if started.Disposition != "execute" {
			continue
		}
		claimed := &claimedDelivery{Delivery: started.Delivery, NativeMessageID: nativeMessageID(started.Delivery.ID)}
		state.mu.Lock()
		state.active, state.effectStarted, state.terminal = claimed, false, nil
		state.mu.Unlock()
		if started.Delivery.ID != candidate.ID || started.Delivery.State != "executing" ||
			started.Delivery.Revision <= candidate.Revision || started.Delivery.ContractVersion != 1 ||
			(started.Delivery.MethodID != QueueMethodID && started.Delivery.MethodID != SteerMethodID &&
				started.Delivery.MethodID != InterruptSteerMethodID) ||
			!connectorchat.EmptyJSONObject(started.Delivery.Arguments) {
			outcome := nativeOutcome{state: "failed", code: "invalid_delivery", summary: "The connector rejected an invalid OpenCode delivery before native execution."}
			state.mu.Lock()
			state.terminal = &outcome
			state.mu.Unlock()
			_ = state.recordTerminal(ctx, room, claimed, outcome)
			return nil, errors.New("invalid committed OpenCode delivery start")
		}
		prompt, renderErr := connectorchat.RenderDeliveryMessage(started.Message)
		if renderErr != nil {
			outcome := nativeOutcome{state: "failed", code: "invalid_message", summary: "The connector could not render the Teamup message; no OpenCode native effect occurred."}
			state.mu.Lock()
			state.terminal = &outcome
			state.mu.Unlock()
			_ = state.recordTerminal(ctx, room, claimed, outcome)
			return nil, renderErr
		}
		claimed.Prompt = prompt
		return map[string]any{"delivery": mapDelivery(state.generation, claimed)}, nil
	}
	return map[string]any{"delivery": nil}, nil
}

func mapDelivery(generation string, claimed *claimedDelivery) map[string]any {
	delivery, operation := "queue", "queue"
	if claimed.Delivery.MethodID == SteerMethodID {
		delivery = "steer"
		operation = "steer"
	}
	if claimed.Delivery.MethodID == InterruptSteerMethodID {
		delivery = "steer"
		operation = "interrupt_and_steer"
	}
	return map[string]any{
		"generation": generation, "delivery_id": claimed.Delivery.ID, "prompt": claimed.Prompt,
		"native_message_id": claimed.NativeMessageID, "delivery": delivery, "operation": operation,
	}
}

func (state *bridgeState) beginEffect(generation, deliveryID string) error {
	state.mu.Lock()
	defer state.mu.Unlock()
	if generation != state.generation || state.active == nil || state.active.Delivery.ID != deliveryID {
		return errors.New("stale OpenCode delivery generation")
	}
	if state.effectStarted {
		return errors.New("OpenCode native effect was already started")
	}
	state.effectStarted = true
	return nil
}

type nativeFinishInput struct {
	Generation      string `json:"generation"`
	DeliveryID      string `json:"delivery_id"`
	Outcome         string `json:"outcome"`
	NativeMessageID string `json:"native_message_id,omitempty"`
	Delivery        string `json:"delivery,omitempty"`
	Interrupted     *bool  `json:"interrupted,omitempty"`
}

func (state *bridgeState) finish(ctx context.Context, room persistentRoom, input nativeFinishInput) error {
	state.mu.Lock()
	if input.Generation != state.generation || state.active == nil || state.active.Delivery.ID != input.DeliveryID {
		state.mu.Unlock()
		return errors.New("stale OpenCode delivery generation")
	}
	claimed, effectStarted := state.active, state.effectStarted
	state.mu.Unlock()
	expectedDelivery := "queue"
	if claimed.Delivery.MethodID == SteerMethodID || claimed.Delivery.MethodID == InterruptSteerMethodID {
		expectedDelivery = "steer"
	}
	expectsInterrupted := claimed.Delivery.MethodID == InterruptSteerMethodID
	var outcome nativeOutcome
	switch input.Outcome {
	case "succeeded":
		if !effectStarted || input.NativeMessageID != claimed.NativeMessageID || input.Delivery != expectedDelivery ||
			!validNativeMessageID(input.NativeMessageID) || (input.Interrupted != nil) != expectsInterrupted {
			return errors.New("OpenCode success receipt does not match the active delivery")
		}
		code, summary := "native_queue_admitted", "OpenCode durably admitted one queued message for the bound native session."
		if claimed.Delivery.MethodID == SteerMethodID {
			code, summary = "native_steer_delivered", "OpenCode promoted one steering message into the bound native session."
		}
		if expectsInterrupted {
			code, summary = "native_interrupt_steer_delivered", "OpenCode admitted one steering message, requested interrupt-and-resume, and promoted the exact message into the bound native session."
		}
		outcome = nativeOutcome{state: "succeeded", code: code, summary: summary, nativeMessageID: input.NativeMessageID}
		if input.Interrupted != nil {
			outcome.interrupted, outcome.hasInterrupted = *input.Interrupted, true
		}
	case "failed":
		if effectStarted || input.NativeMessageID != "" || input.Delivery != "" || input.Interrupted != nil {
			return errors.New("OpenCode definite failure is unavailable after native effect start")
		}
		outcome = nativeOutcome{state: "failed", code: "native_not_started", summary: "The OpenCode prompt operation was not invoked; no native effect occurred."}
	case "outcome_unknown":
		if !effectStarted || input.NativeMessageID != "" || input.Delivery != "" || input.Interrupted != nil {
			return errors.New("OpenCode unknown outcome requires a started effect without a receipt")
		}
		outcome = nativeOutcome{state: "outcome_unknown", code: "native_result_unknown", summary: "The OpenCode prompt operation began without the required exact receipt; native acceptance may have occurred."}
	default:
		return errors.New("invalid OpenCode native delivery outcome")
	}
	state.mu.Lock()
	if state.terminal != nil && *state.terminal != outcome {
		state.mu.Unlock()
		return errors.New("OpenCode delivery already has a different terminal receipt")
	}
	if state.terminal == nil {
		state.terminal = &outcome
	}
	state.mu.Unlock()
	return state.recordTerminal(ctx, room, claimed, outcome)
}

func (state *bridgeState) recordTerminal(ctx context.Context, room persistentRoom, claimed *claimedDelivery, outcome nativeOutcome) error {
	result := map[string]any(nil)
	if outcome.nativeMessageID != "" {
		delivery := "queue"
		if claimed.Delivery.MethodID == SteerMethodID || claimed.Delivery.MethodID == InterruptSteerMethodID {
			delivery = "steer"
		}
		result = map[string]any{"native_message_id": outcome.nativeMessageID, "delivery": delivery}
		if outcome.hasInterrupted {
			result["interrupted"] = outcome.interrupted
		}
	}
	err := room.FinishDelivery(ctx, claimed.Delivery, connectorchat.DeliveryOutcome{
		State: outcome.state, Code: outcome.code, Summary: outcome.summary, Result: result,
	})
	if err == nil {
		state.mu.Lock()
		if state.active != nil && state.active.Delivery.ID == claimed.Delivery.ID {
			state.active, state.effectStarted, state.terminal = nil, false, nil
		}
		state.mu.Unlock()
	}
	return err
}

func (state *bridgeState) settle(room persistentRoom) {
	state.mu.Lock()
	claimed, effectStarted, terminal := state.active, state.effectStarted, state.terminal
	state.mu.Unlock()
	if claimed == nil {
		return
	}
	outcome := nativeOutcome{state: "failed", code: "native_not_started", summary: "The OpenCode connector stopped before the native prompt operation began."}
	if terminal != nil {
		outcome = *terminal
	} else if effectStarted {
		outcome = nativeOutcome{state: "outcome_unknown", code: "native_result_unknown", summary: "The OpenCode connector stopped after the native effect boundary; admission may have occurred."}
	}
	ctx, cancel := context.WithTimeout(context.Background(), bridgeRequestTimeout)
	defer cancel()
	_ = state.recordTerminal(ctx, room, claimed, outcome)
}

func validNativeMessageID(value string) bool {
	return strings.HasPrefix(value, "msg_") && len(value) <= 256 && strings.TrimSpace(value) == value && !strings.ContainsAny(value, " \t\r\n")
}

// RunBridge binds one OpenCode project-plugin root session to one persistent
// Teamup room session. Project and native identity are supplied by the trusted
// plugin hello, never by a model-facing tool argument.
func RunBridge(ctx context.Context, input io.Reader, output io.Writer) error {
	if os.Getenv("TEAMUP_OPENCODE_MANAGER_TOKEN") != "" {
		// The project plugin and bridge inherit this launch-scoped token only
		// from a manager-owned OpenCode controller. BYOC remains on its own
		// adapter policy; the token itself is verified by the plugin's private
		// manager attachment RPC, never sent to Teamup core.
		return runBridge(ctx, input, output, newManagedPersistentRoom, false)
	}
	return runBridge(ctx, input, output, newPersistentRoom, true)
}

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
	var first bridgeFrame
	if err := decoder.decode(&first); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, io.EOF) {
			return errors.New("OpenCode bridge closed before hello")
		}
		return err
	}
	if first.Kind != "hello" {
		return errors.New("OpenCode bridge first frame must be hello")
	}
	var hello bridgeHello
	if err := decodePayload(first.Payload, &hello); err != nil {
		return err
	}
	workingRoot, err := canonicalDirectory(".")
	if err != nil {
		return fmt.Errorf("resolve OpenCode bridge working directory: %w", err)
	}
	helloRoot, err := canonicalDirectory(hello.ProjectRoot)
	if err != nil || helloRoot != workingRoot {
		return errors.New("OpenCode bridge project root does not match its working directory")
	}
	if hello.PluginPID != os.Getppid() {
		return errors.New("OpenCode bridge launcher does not match the plugin process")
	}
	if requireRoomPin {
		if err := identity.Validate(hello.ExpectedRoomID, "prj"); err != nil {
			return fmt.Errorf("OpenCode plugin has no valid expected Teamup room ID; reinstall the connector: %w", err)
		}
		if err := verifyOpenCodeRoomIntent(ctx, workingRoot, hello.ExpectedRoomID); err != nil {
			return err
		}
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
	ready, _ := json.Marshal(map[string]any{
		"adapter_id": AdapterID, "adapter_version": AdapterVersion,
		"native_subject": hello.SessionID, "chat_enabled": true,
	})
	if err := encoder.encode(bridgeFrame{Version: bridgeProtocolVersion, Kind: "event", Method: "bridge.ready", Payload: ready}); err != nil {
		return err
	}

	state := newBridgeState()
	defer state.settle(room)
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
			if err := encoder.encode(handleBridgeRequest(ctx, room, state, frame)); err != nil {
				return err
			}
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

func handleBridgeRequest(ctx context.Context, room persistentRoom, state *bridgeState, frame bridgeFrame) bridgeFrame {
	response := bridgeFrame{Version: bridgeProtocolVersion, Kind: "response", ID: frame.ID}
	result, err := dispatchBridgeRequest(ctx, room, state, frame.Method, frame.Payload)
	if err != nil {
		message := strings.TrimSpace(err.Error())
		if len(message) > 512 {
			message = message[:512]
		}
		response.Error = &bridgeError{Code: "request_failed", Message: message}
		return response
	}
	payload, err := json.Marshal(result)
	if err != nil {
		response.Error = &bridgeError{Code: "internal_error", Message: "encode OpenCode bridge response"}
		return response
	}
	if len(payload) > maximumPayloadBytes {
		response.Error = &bridgeError{Code: "response_too_large", Message: "Teamup response is too large; narrow or paginate the request"}
		return response
	}
	response.Payload = payload
	return response
}

func dispatchBridgeRequest(ctx context.Context, room persistentRoom, state *bridgeState, method string, payload json.RawMessage) (any, error) {
	requestCtx, cancel := context.WithTimeout(ctx, bridgeRequestTimeout)
	defer cancel()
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
		return map[string]any{
			"member_id":      attachment.MemberID,
			"native_subject": attachment.NativeSubject,
		}, nil
	case "chat.onboard":
		if err := requireEmptyPayload(payload); err != nil {
			return nil, err
		}
		if err := room.EnsureConnected(requestCtx); err != nil {
			return nil, err
		}
		return room.AcknowledgeInitialInstructions(), nil
	case "chat.instruction_updates":
		if err := requireEmptyPayload(payload); err != nil {
			return nil, err
		}
		return map[string]any{"changed": len(room.TakeInstructionUpdates()) > 0}, nil
	case "delivery.claim":
		if err := requireEmptyPayload(payload); err != nil {
			return nil, err
		}
		return state.claim(requestCtx, room)
	case "delivery.effect_started":
		var input struct {
			Generation string `json:"generation"`
			DeliveryID string `json:"delivery_id"`
		}
		if err := decodePayload(payload, &input); err != nil {
			return nil, err
		}
		if err := state.beginEffect(input.Generation, input.DeliveryID); err != nil {
			return nil, err
		}
		return map[string]any{"accepted": true}, nil
	case "delivery.finish":
		var input nativeFinishInput
		if err := decodePayload(payload, &input); err != nil {
			return nil, err
		}
		if err := state.finish(requestCtx, room, input); err != nil {
			return nil, err
		}
		return map[string]any{"recorded": true}, nil
	case "session.signal":
		var input struct {
			Kind string `json:"kind"`
		}
		if err := decodePayload(payload, &input); err != nil {
			return nil, err
		}
		status := localroom.AgentStatus{AvailabilityState: "available", WorkState: input.Kind}
		if input.Kind == "unknown" {
			status.AvailabilityState, status.WorkState = "unknown", "unknown"
		}
		if input.Kind != "working" && input.Kind != "idle" && input.Kind != "waiting" && input.Kind != "unknown" {
			return nil, errors.New("invalid OpenCode session signal")
		}
		if err := room.UpdateStatus(requestCtx, status); err != nil {
			return nil, err
		}
		return map[string]any{"recorded": true}, nil
	}
	if strings.HasPrefix(method, "chat.") {
		toolMethod := strings.TrimPrefix(method, "chat.")
		if !connectorchat.ValidOneCallMethod(toolMethod) {
			return nil, errors.New("unsupported OpenCode bridge method")
		}
		result, err := connectorchat.ExecuteTool(requestCtx, room, toolMethod, payload)
		if err == nil && toolMethod == "status" {
			result["delivery_methods"] = openCodeMethods()
		}
		return result, err
	}
	return nil, errors.New("unsupported OpenCode bridge method")
}

func requireEmptyPayload(payload json.RawMessage) error {
	var input struct{}
	return decodePayload(payload, &input)
}
