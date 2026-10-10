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
	if len(frame.Payload) > maximumPayloadBytes && !frame.hasNativeInput() {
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
	if len(data)+1 > maximumFrameBytes && !frame.hasNativeInput() {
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

func (frame bridgeFrame) hasNativeInput() bool {
	if frame.Kind != "response" || frame.Error != nil {
		return false
	}
	var value struct {
		Input *struct {
			Generation      string `json:"generation"`
			InputID         string `json:"input_id"`
			Prompt          string `json:"prompt"`
			NativeMessageID string `json:"native_message_id"`
			Delivery        string `json:"delivery"`
			Operation       string `json:"operation"`
		} `json:"input"`
	}
	return decodePayload(frame.Payload, &value) == nil && value.Input != nil && value.Input.InputID != "" && value.Input.Generation != "" && value.Input.Prompt != "" && validNativeMessageID(value.Input.NativeMessageID)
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
	InputTransport() connectorchat.InputTransport
	SessionGeneration() uint64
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
	managed, err := connectorchat.ManagedContextFromEnvironment(profile.SubjectNamespace, subject)
	if err != nil {
		return nil, err
	}
	return localroom.New(parent, localroom.Options{
		ManagedContext: managed,
		// A managed worker's startup attachment is not a use: its manager
		// runs inside the running server.
		PassiveStartup: managed != nil,
		Profile:        profile,
		ExpectedRoomID: expectedRoomID,
		Subject:        subject, NativeSupport: connectorchat.NativeSupport{Queue: true, Steer: true, Interrupt: true},
		InitialStatus: localroom.AgentStatus{Status: "unknown"},
	})
}

type claimedDelivery struct {
	Input           connectorchat.DeliveryInput
	Prompt          string
	NativeMessageID string
	Operation       string
	Session         uint64
	StartKey        string
	Start           connectorchat.StartInputRequest
	Transport       connectorchat.InputTransport
	Attempts        int
}

type nativeOutcome struct {
	state           string
	code            string
	summary         string
	nativeMessageID string
	interrupted     bool
	hasInterrupted  bool
	// unconfirmed marks an exact steer receipt whose native promotion was
	// never observed before the plugin's deadline.
	unconfirmed bool
}

type bridgeState struct {
	mu            sync.Mutex
	claimMu       sync.Mutex
	generation    string
	active        *claimedDelivery
	effectStarted bool
	terminal      *nativeOutcome
	assertion     *nativeFinishInput
	completed     map[string]nativeFinishInput
	activity      string
	// settled records native calls whose finish arrived and validated: the
	// plugin's serial loop sends finish only after the prompt settled.
	settled map[string]bool
}

func newBridgeState() *bridgeState {
	return &bridgeState{generation: uuid.NewString(), completed: map[string]nativeFinishInput{}, activity: "unknown", settled: map[string]bool{}}
}

// nativePending reports a native call that began and has not finished.
func (state *bridgeState) nativePending() bool {
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.effectStarted && state.active != nil && !state.settled[state.active.Input.ID]
}

func (state *bridgeState) settledInput(inputID string) bool {
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.settled[inputID]
}

func nativeMessageID(deliveryID string) string {
	digest := sha256.Sum256([]byte(deliveryID))
	return fmt.Sprintf("msg_teamup_%x", digest[:16])
}

func (state *bridgeState) claim(ctx context.Context, room persistentRoom) (map[string]any, error) {
	state.claimMu.Lock()
	defer state.claimMu.Unlock()
	state.mu.Lock()
	if state.active != nil && state.active.Session != room.SessionGeneration() {
		if state.effectStarted && !state.settled[state.active.Input.ID] {
			// The logical session was replaced while a native call is
			// unsettled: keep it captured and offer nothing new until its
			// finish arrives.
			state.mu.Unlock()
			return map[string]any{"input": nil}, nil
		}
		state.active, state.terminal, state.assertion, state.effectStarted = nil, nil, nil, false
	}
	active, terminal, effectStarted := state.active, state.terminal, state.effectStarted
	state.mu.Unlock()
	if terminal != nil {
		return map[string]any{"input": nil}, state.recordTerminal(ctx, room, active, *terminal)
	}
	if effectStarted {
		return map[string]any{"input": nil}, nil
	}
	if active == nil {
		pending, err := room.PendingDeliveries(ctx, room.Attachment().MemberID, deliveryPageSize)
		if err != nil || len(pending) == 0 {
			return map[string]any{"input": nil}, err
		}
		start := connectorchat.StartInputRequest{Kind: "live", DeliveryID: pending[0].ID, ExpectedRevision: pending[0].Revision}
		state.mu.Lock()
		if state.activity == "busy" {
			for _, candidate := range pending {
				if candidate.Priority == "priority" {
					start = connectorchat.StartInputRequest{Kind: "live", DeliveryID: candidate.ID, ExpectedRevision: candidate.Revision}
					break
				}
			}
		}
		active = &claimedDelivery{Session: room.SessionGeneration(), StartKey: "opencode-input-" + uuid.NewString(), Start: start, Transport: room.InputTransport()}
		state.active = active
		state.mu.Unlock()
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if active.Input.ID == "" {
		active.Attempts++
		started, err := active.Transport.StartInput(ctx, active.StartKey, active.Start)
		var rejected connectorchat.ResponseError
		if errors.As(err, &rejected) && active.Start.Kind == "live" && (rejected.APIErrorCode() == "input_not_ready" || rejected.APIErrorCode() == "revision_conflict" || rejected.APIErrorCode() == "delivery_already_started") {
			active.Start = connectorchat.StartInputRequest{Kind: "backlog"}
			active.StartKey = "opencode-backlog-" + uuid.NewString()
			active.Attempts = 1
			started, err = active.Transport.StartInput(ctx, active.StartKey, active.Start)
		}
		if err != nil {
			var rejection connectorchat.ResponseError
			if errors.As(err, &rejection) && connectorchat.InputStartDefinitelyRejected(rejection.APIErrorCode()) {
				state.active = nil
				if rejection.APIErrorCode() == "input_not_ready" || rejection.APIErrorCode() == "revision_conflict" {
					return map[string]any{"input": nil}, nil
				}
			}
			return nil, err
		}
		if started.Input == nil || started.Input.State == "finished" {
			state.active = nil
			return map[string]any{"input": nil}, nil
		}
		active.Input = *started.Input
		if started.IdempotencyReplayed && active.Attempts == 1 {
			state.effectStarted = true
			return nil, errors.New("OpenCode invocation ledger was lost; retire the logical session rather than repeat native input")
		}
	}
	if active.Prompt == "" {
		messages, err := connectorchat.ReadInputMessages(ctx, active.Transport, active.Input)
		if err != nil {
			var rejection connectorchat.ResponseError
			if errors.As(err, &rejection) && rejection.APIErrorCode() == "input_consumed" {
				state.active = nil
			}
			return nil, err
		}
		active.Prompt, err = connectorchat.RenderDeliveryInput(active.Input, messages)
		if err != nil {
			return nil, err
		}
		active.NativeMessageID = nativeMessageID(active.Input.ID)
		active.Operation = "queue"
		if active.Input.Kind == "live" && active.Input.Priority == "priority" && state.activity == "busy" {
			active.Operation = "steer"
		}
	}
	return map[string]any{"input": mapDelivery(state.generation, active)}, nil
}

func mapDelivery(generation string, claimed *claimedDelivery) map[string]any {
	delivery, operation := "queue", "queue"
	if claimed.Operation == "steer" {
		delivery = "steer"
		operation = "steer"
	}
	if claimed.Operation == "interrupt_and_steer" {
		delivery = "steer"
		operation = "interrupt_and_steer"
	}
	return map[string]any{
		"generation": generation, "input_id": claimed.Input.ID, "prompt": claimed.Prompt,
		"native_message_id": claimed.NativeMessageID, "delivery": delivery, "operation": operation,
	}
}

func (state *bridgeState) beginEffect(room persistentRoom, generation, deliveryID string) error {
	state.mu.Lock()
	defer state.mu.Unlock()
	if generation != state.generation || state.active == nil || state.active.Input.ID != deliveryID || state.active.Session != room.SessionGeneration() {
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
	InputID         string `json:"input_id"`
	Outcome         string `json:"outcome"`
	NativeMessageID string `json:"native_message_id,omitempty"`
	Delivery        string `json:"delivery,omitempty"`
	Interrupted     *bool  `json:"interrupted,omitempty"`
}

func (state *bridgeState) finish(ctx context.Context, room persistentRoom, input nativeFinishInput) error {
	state.mu.Lock()
	if prior, ok := state.completed[input.InputID]; ok {
		state.mu.Unlock()
		if !sameNativeFinish(prior, input) {
			return errors.New("OpenCode native input already has a different completion assertion")
		}
		return nil
	}
	// A finish is validated against the captured invocation, not the current
	// lease: a call started before an in-place session replacement still
	// settles here.
	if input.Generation != state.generation || state.active == nil || state.active.Input.ID != input.InputID {
		state.mu.Unlock()
		return errors.New("stale OpenCode delivery generation")
	}
	claimed, effectStarted := state.active, state.effectStarted
	staleLease := claimed.Session != room.SessionGeneration()
	state.mu.Unlock()
	expectedDelivery := "queue"
	if claimed.Operation != "queue" {
		expectedDelivery = "steer"
	}
	expectsInterrupted := claimed.Operation == "interrupt_and_steer"
	var outcome nativeOutcome
	switch input.Outcome {
	case "succeeded":
		if !effectStarted || input.NativeMessageID != claimed.NativeMessageID || input.Delivery != expectedDelivery ||
			!validNativeMessageID(input.NativeMessageID) || (input.Interrupted != nil) != expectsInterrupted {
			return errors.New("OpenCode success receipt does not match the active delivery")
		}
		code, summary := "native_queue_admitted", "OpenCode durably admitted one queued message for the bound native session."
		if claimed.Operation == "steer" {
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
	case "steer_unconfirmed":
		// OpenCode returned the exact steering receipt (and interrupt
		// receipt, for a composite), but never reported promoting the
		// message before the plugin's deadline. The receipt stays as
		// correlation; promotion and consumption remain unknown.
		if !effectStarted || claimed.Operation == "queue" || input.NativeMessageID != claimed.NativeMessageID ||
			input.Delivery != "steer" || !validNativeMessageID(input.NativeMessageID) || (input.Interrupted != nil) != expectsInterrupted {
			return errors.New("OpenCode unconfirmed steer does not match the active delivery")
		}
		outcome = nativeOutcome{state: "outcome_unknown", code: "native_steer_unconfirmed", summary: "OpenCode accepted the exact steering message but did not confirm promoting it before the deadline; it may still be promoted later.", nativeMessageID: input.NativeMessageID, unconfirmed: true}
		if input.Interrupted != nil {
			outcome.interrupted, outcome.hasInterrupted = *input.Interrupted, true
			if *input.Interrupted {
				outcome.summary = "OpenCode applied the interrupt, but did not confirm promoting the exact steering message before the deadline; it may still be promoted later."
			} else {
				outcome.summary = "OpenCode reported no active task to interrupt, and did not confirm promoting the exact steering message before the deadline; it may still be promoted later."
			}
		}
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
	assertion := input
	if input.Interrupted != nil {
		value := *input.Interrupted
		assertion.Interrupted = &value
	}
	state.assertion = &assertion
	state.settled[claimed.Input.ID] = true // before core proof, which may fail
	state.mu.Unlock()
	err := state.recordTerminal(ctx, room, claimed, outcome)
	if err != nil && staleLease {
		// Its proof belonged to the replaced lease. Release the capture so
		// fresh input can flow; core resolves the old input as unknown.
		state.mu.Lock()
		if state.active == claimed {
			state.active, state.effectStarted, state.terminal, state.assertion = nil, false, nil, nil
		}
		state.mu.Unlock()
		return errors.Join(errStaleProof, err)
	}
	return err
}

// bridgeShutdownTimeout bounds a BYOC bridge's whole shutdown.
var bridgeShutdownTimeout = bridgeRequestTimeout

var errStaleProof = errors.New("OpenCode native proof belongs to a replaced session")

func (state *bridgeState) recordTerminal(ctx context.Context, room persistentRoom, claimed *claimedDelivery, outcome nativeOutcome) error {
	proof := connectorchat.FinishInputRequest{ExpectedRevision: claimed.Input.Revision, Outcome: outcome.state, Boundary: "no_input_effect", Reason: &connectorchat.Reason{Code: outcome.code, Summary: outcome.summary}}
	if outcome.unconfirmed {
		// A proved interruption stays applied; the new message's promotion
		// is what remains unknown.
		proof.Boundary = "unknown"
		proof.NativeCorrelation = &outcome.nativeMessageID
		proof.PriorityResult = &connectorchat.PriorityResult{Action: "steer", Outcome: "unknown"}
		if outcome.hasInterrupted && outcome.interrupted {
			proof.PriorityResult = &connectorchat.PriorityResult{Action: "interrupt", Outcome: "applied"}
		}
	} else if outcome.nativeMessageID != "" {
		proof.Reason = nil
		proof.NativeCorrelation = &outcome.nativeMessageID
		proof.Boundary = "native_queue"
		if claimed.Operation == "steer" {
			proof.Boundary = "steered"
			proof.PriorityResult = &connectorchat.PriorityResult{Action: "steer", Outcome: "applied"}
		} else if claimed.Operation == "interrupt_and_steer" {
			if outcome.interrupted {
				proof.Boundary = "interrupted_and_accepted"
				proof.PriorityResult = &connectorchat.PriorityResult{Action: "interrupt", Outcome: "applied"}
			} else {
				proof.Boundary = "steered"
				proof.PriorityResult = &connectorchat.PriorityResult{Action: "steer", Outcome: "applied", Reason: &connectorchat.Reason{Code: "native_no_task_to_interrupt", Summary: "OpenCode promoted the exact steering message, but reported no active task was interrupted."}}
			}
		}
	} else if outcome.state == "outcome_unknown" {
		proof.Boundary = "unknown"
	}
	if claimed.Input.Priority == "priority" && proof.PriorityResult == nil {
		proof.PriorityResult = &connectorchat.PriorityResult{Action: "none", Outcome: "not_attempted", Reason: &connectorchat.Reason{Code: "priority_queued", Summary: "The input was queued without interrupting or steering an active task."}}
		if claimed.Operation != "queue" {
			action, result := "steer", "not_applied"
			if claimed.Operation == "interrupt_and_steer" {
				action = "interrupt"
			}
			if outcome.state == "outcome_unknown" {
				result = "unknown"
			}
			proof.PriorityResult = &connectorchat.PriorityResult{Action: action, Outcome: result, Reason: proof.Reason}
		}
	}
	result, err := claimed.Transport.FinishInput(ctx, claimed.Input.ID, proof)
	if err == nil && (result.Input.ID != claimed.Input.ID || result.Input.State != "finished" || result.Input.Receipt == nil) {
		err = errors.New("OpenCode native input completion acknowledgement is incomplete")
	}
	var rejection connectorchat.ResponseError
	consumed := errors.As(err, &rejection) && (rejection.APIErrorCode() == "input_consumed" || rejection.APIErrorCode() == "stale_session" || rejection.APIErrorCode() == "member_dismissed")
	if err == nil || consumed {
		state.mu.Lock()
		if err == nil && state.assertion != nil {
			state.completed[claimed.Input.ID] = *state.assertion
		}
		if state.active != nil && state.active.Input.ID == claimed.Input.ID {
			state.active, state.effectStarted, state.terminal = nil, false, nil
			state.assertion = nil
		}
		state.mu.Unlock()
	}
	return err
}

func sameNativeFinish(a, b nativeFinishInput) bool {
	return a.Generation == b.Generation && a.InputID == b.InputID && a.Outcome == b.Outcome && a.NativeMessageID == b.NativeMessageID && a.Delivery == b.Delivery && (a.Interrupted == nil) == (b.Interrupted == nil) && (a.Interrupted == nil || *a.Interrupted == *b.Interrupted)
}

func (state *bridgeState) settle(room persistentRoom) {
	state.mu.Lock()
	claimed, effectStarted, terminal := state.active, state.effectStarted, state.terminal
	state.mu.Unlock()
	if claimed == nil || claimed.Input.ID == "" {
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
	hello, _, err := acceptHello(ctx, decoder, requireRoomPin)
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
		case "request":
			handlers.Add(1)
			go func(request bridgeFrame) {
				defer handlers.Done()
				response := encodeBridgeResult(request, func() (any, error) { return owner.dispatch(bridgeCtx, request.Method, request.Payload) })
				if err := encoder.encode(response); err != nil {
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
	hello, _, err := acceptHello(ctx, decoder, requireRoomPin)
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

	state := newBridgeState()
	defer state.settle(room)
	var handlers sync.WaitGroup
	defer func() { cancelBridge(); handlers.Wait() }()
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
				if err := encoder.encode(handleBridgeRequest(bridgeCtx, room, state, request)); err != nil {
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

func handleBridgeRequest(ctx context.Context, room persistentRoom, state *bridgeState, frame bridgeFrame) bridgeFrame {
	return encodeBridgeResult(frame, func() (any, error) {
		return dispatchBridgeRequest(ctx, room, state, frame.Method, frame.Payload)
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
	if len(payload) > maximumPayloadBytes && !response.hasNativeInput() {
		response.Payload = nil
		response.Error = &bridgeError{Code: "response_too_large", Message: "Teamup response is too large; narrow or paginate the request"}
		return response
	}
	response.Payload = payload
	return response
}

func dispatchBridgeRequest(ctx context.Context, room persistentRoom, state *bridgeState, method string, payload json.RawMessage) (any, error) {
	requestCtx, cancel := context.WithCancel(ctx)
	if method != "chat.send" {
		cancel()
		requestCtx, cancel = context.WithTimeout(ctx, bridgeRequestTimeout)
	}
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
			"member_id":       attachment.MemberID,
			"authority_epoch": attachment.AuthorityEpoch,
			"native_subject":  attachment.NativeSubject,
		}, nil
	case "chat.onboard":
		if err := requireEmptyPayload(payload); err != nil {
			return nil, err
		}
		// Onboarding runs from the SessionStart hook: background work.
		if err := room.EnsureConnected(connectorchat.Passive(requestCtx)); err != nil {
			return nil, err
		}
		return map[string]any{"attached": true, "hint": managedOnboardHint, "attachment": room.AcknowledgeInitialInstructions()}, nil
	case "chat.instruction_updates":
		if err := requireEmptyPayload(payload); err != nil {
			return nil, err
		}
		return map[string]any{"changed": len(room.TakeInstructionUpdates()) > 0}, nil
	case "chat.send_budget":
		if err := requireEmptyPayload(payload); err != nil {
			return nil, err
		}
		snapshot, err := room.Snapshot(requestCtx)
		if err != nil {
			return nil, err
		}
		budget, ok := snapshot["send_wait_timeout_ms"]
		if !ok {
			return nil, errors.New("Teamup send wait timeout is unavailable")
		}
		return map[string]any{"send_wait_timeout_ms": budget}, nil
	case "delivery.claim":
		if err := requireEmptyPayload(payload); err != nil {
			return nil, err
		}
		// The plugin's delivery poll is background work.
		return state.claim(connectorchat.Passive(requestCtx), room)
	case "delivery.effect_started":
		var input struct {
			Generation string `json:"generation"`
			InputID    string `json:"input_id"`
		}
		if err := decodePayload(payload, &input); err != nil {
			return nil, err
		}
		if err := state.beginEffect(room, input.Generation, input.InputID); err != nil {
			return nil, err
		}
		return map[string]any{"accepted": true}, nil
	case "delivery.finish":
		var input nativeFinishInput
		if err := decodePayload(payload, &input); err != nil {
			return nil, err
		}
		if err := state.finish(connectorchat.Passive(requestCtx), room, input); err != nil {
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
		if input.Kind != "working" && input.Kind != "idle" && input.Kind != "waiting" && input.Kind != "unknown" {
			return nil, errors.New("invalid OpenCode session signal")
		}
		status := localroom.AgentStatus{Status: "unknown"}
		now := time.Now().UTC()
		if input.Kind == "working" {
			status.Status, status.ObservedAt = "busy", &now
		}
		if input.Kind == "idle" {
			status.Status, status.ObservedAt = "idle", &now
		}
		if err := room.UpdateStatus(requestCtx, status); err != nil {
			return nil, err
		}
		state.mu.Lock()
		state.activity = status.Status
		state.mu.Unlock()
		return map[string]any{"recorded": true}, nil
	}
	if strings.HasPrefix(method, "chat.") {
		toolMethod := strings.TrimPrefix(method, "chat.")
		if !connectorchat.ValidOneCallMethod(toolMethod) {
			return nil, connectorchat.ErrUnsupportedToolMethod
		}
		return connectorchat.ExecuteTool(requestCtx, room, toolMethod, payload)
	}
	return nil, connectorchat.ErrUnsupportedToolMethod
}

func requireEmptyPayload(payload json.RawMessage) error {
	var input struct{}
	return decodePayload(payload, &input)
}
