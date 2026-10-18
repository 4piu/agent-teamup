// Package claudedriver adapts one manager-owned Claude stream controller to
// binding-scoped native delivery requests. Transport is deliberately separate:
// the driver state machine is testable without Teamup core or a live harness.
package claudedriver

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"regexp"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/turnlog"
	"github.com/google/uuid"
)

const (
	ProtocolVersion = 1
	MethodID        = "claude/queue-message"
	// MethodStatus reads the controller's current activity for room status.
	MethodStatus  = "status"
	commandDomain = "https://agent-teamup.local/claude-delivery-command/v1"
)

var (
	bindingPattern = regexp.MustCompile(`^bnd_[0-9a-f]{32}$`)
	sessionPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	inputPattern   = regexp.MustCompile(`^inp_[0-9abcdefghjkmnpqrstvwxyz]{26}$`)
	commandNS      = uuid.NewSHA1(uuid.NameSpaceURL, []byte(commandDomain))
)

type Controller interface {
	Submit(context.Context, string, string) (claude.Receipt, error)
	Activity() string
	// Runtime is what the native stream reported, for room status.
	Runtime() claude.Runtime
}

// resultWaiter is the optional per-command observation of the controller:
// when a queued command starts and its terminal result and lifecycle.
type resultWaiter interface {
	WaitStarted(context.Context, string) (claude.Receipt, error)
	WaitResult(context.Context, string) (claude.Result, error)
}

type Request struct {
	Method          string `json:"method,omitempty"`
	Version         int    `json:"version"`
	BindingID       string `json:"binding_id"`
	NativeSessionID string `json:"native_session_id"`
	InputID         string `json:"input_id"`
	CommandUUID     string `json:"command_uuid"`
	Text            string `json:"text"`
}

type Response struct {
	Version         int                    `json:"version"`
	InputID         string                 `json:"input_id,omitempty"`
	CommandUUID     string                 `json:"command_uuid,omitempty"`
	NativeSessionID string                 `json:"native_session_id,omitempty"`
	Outcome         string                 `json:"outcome"`
	Code            string                 `json:"code,omitempty"`
	Summary         string                 `json:"summary,omitempty"`
	ReceiptState    string                 `json:"receipt_state,omitempty"`
	ManagedContext  *teamup.ManagedContext `json:"managed_context,omitempty"`
	Status          string                 `json:"status,omitempty"`
	ObservedAt      string                 `json:"observed_at,omitempty"`
	// Runtime is set only on a status response.
	Runtime *Runtime `json:"runtime,omitempty"`
}

type execution struct {
	fingerprint [sha256.Size]byte
	done        chan struct{}
	response    Response
}

// Driver is scoped to one durable worker binding and one exact native Claude
// session. A repeated identical delivery observes the first terminal response;
// it never calls the native controller twice.
type Driver struct {
	bindingID string
	sessionID string
	control   Controller

	mu         sync.Mutex
	executions map[string]*execution

	recorder turnlog.Recorder
	lifetime context.Context
}

// SetRecorder makes the driver write one turn record per native submission.
// Lifetime bounds the consumer that waits for each command's native result.
func (driver *Driver) SetRecorder(recorder turnlog.Recorder, lifetime context.Context) {
	driver.mu.Lock()
	driver.recorder, driver.lifetime = recorder, lifetime
	driver.mu.Unlock()
}

func New(bindingID, sessionID string, control Controller) (*Driver, error) {
	if !bindingPattern.MatchString(bindingID) || !canonicalUUID(sessionID) || control == nil {
		return nil, errors.New("exact binding, native session, and Claude controller are required")
	}
	return &Driver{
		bindingID:  bindingID,
		sessionID:  sessionID,
		control:    control,
		executions: make(map[string]*execution),
	}, nil
}

// CommandUUID deterministically maps one native session and immutable core
// delivery ID to the UUID passed to Claude. The domain-separated UUIDv5 keeps
// reconnects from creating a second native command identity.
func CommandUUID(sessionID, inputID string) (string, error) {
	if !canonicalUUID(sessionID) || !validInputID(inputID) {
		return "", errors.New("canonical Claude session and Teamup delivery are required")
	}
	return uuid.NewSHA1(commandNS, []byte(sessionID+"\x00"+inputID)).String(), nil
}

func (driver *Driver) Execute(ctx context.Context, request Request) Response {
	if err := driver.validate(request); err != nil {
		return failure(request, "invalid_request", "the private Claude delivery request was rejected before native execution")
	}
	fingerprint := requestFingerprint(request)

	driver.mu.Lock()
	if existing := driver.executions[request.InputID]; existing != nil {
		if existing.fingerprint != fingerprint {
			driver.mu.Unlock()
			return failure(request, "delivery_conflict", "the delivery ID was already bound to different immutable input")
		}
		done := existing.done
		driver.mu.Unlock()
		select {
		case <-done:
			driver.mu.Lock()
			response := existing.response
			driver.mu.Unlock()
			return response
		case <-ctx.Done():
			return unknown(request, "driver_wait_interrupted", "the original native delivery is still resolving")
		}
	}
	entry := &execution{fingerprint: fingerprint, done: make(chan struct{})}
	driver.executions[request.InputID] = entry
	driver.mu.Unlock()

	driver.mu.Lock()
	recorder, lifetime := driver.recorder, driver.lifetime
	driver.mu.Unlock()
	turnID := driver.recordSubmission(ctx, recorder, request)
	receipt, err := driver.control.Submit(ctx, request.CommandUUID, request.Text)
	response := classify(request, receipt, err)
	driver.recordAnswer(ctx, recorder, lifetime, turnID, request, response)
	stage := "driver_admitted"
	switch response.Outcome {
	case "failed":
		stage = "driver_refused"
	case "outcome_unknown":
		stage = "driver_uncertain"
	}
	claude.EmitWakeTrace(claude.WakeTrace{Component: "claude-driver", Stage: stage, NativeThread: driver.sessionID, Outcome: response.Outcome + ":" + response.Code})

	driver.mu.Lock()
	entry.response = response
	close(entry.done)
	driver.mu.Unlock()
	return response
}

// recordSubmission writes the turn record before the native call, so a crash
// leaves a submission to reconcile. Recording never changes the delivery.
func (driver *Driver) recordSubmission(ctx context.Context, recorder turnlog.Recorder, request Request) string {
	if recorder == nil {
		return ""
	}
	digest, size := turnlog.Digest(request.Text)
	turnID, err := recorder.Submit(ctx, turnlog.Submission{
		BindingID: driver.bindingID, NativeSessionID: request.NativeSessionID, Trigger: turnlog.TriggerWake,
		NativeInputID: request.InputID, NativeKey: request.CommandUUID, TextSHA256: digest, TextBytes: size,
	})
	if err != nil {
		return ""
	}
	return turnID
}

func (driver *Driver) recordAnswer(ctx context.Context, recorder turnlog.Recorder, lifetime context.Context, turnID string, request Request, response Response) {
	if recorder == nil || turnID == "" {
		return
	}
	persist := context.WithoutCancel(ctx)
	switch response.Outcome {
	case "succeeded":
		_ = recorder.Admit(persist, turnID, "", time.Time{})
		driver.consumeResult(lifetime, recorder, turnID, request.CommandUUID)
	case "failed":
		_ = recorder.Reject(persist, turnID, response.Code)
	default:
		_ = recorder.Uncertain(persist, turnID, response.Code+": "+response.Summary)
	}
}

// consumeResult follows one admitted command to its terminal result and
// lifecycle (the stream's steady-state result consumer). A command Claude
// opened itself is never submitted here and is not recorded. A transport that
// ends first is a lost connection; a lifetime that ends first records
// nothing, so the restart reconciliation decides.
func (driver *Driver) consumeResult(lifetime context.Context, recorder turnlog.Recorder, turnID, commandUUID string) {
	waiter, ok := driver.control.(resultWaiter)
	if !ok || lifetime == nil {
		return
	}
	go func() {
		persist := context.WithoutCancel(lifetime)
		// The start is watched beside the result: a command cancelled while
		// still queued never starts, but it still has a result.
		watchCtx, stopWatching := context.WithCancel(lifetime)
		defer stopWatching()
		go func() {
			if _, err := waiter.WaitStarted(watchCtx, commandUUID); err == nil {
				_ = recorder.Admit(persist, turnID, "", time.Now())
			}
		}()
		result, err := waiter.WaitResult(lifetime, commandUUID)
		if err != nil {
			if native, ok := claude.AsControllerError(err); ok && native.Kind == claude.ErrorTransport {
				_ = recorder.End(persist, turnID, turnlog.Terminal{Disposition: turnlog.ConnectionLost, Error: native.Message, At: time.Now()})
			}
			return
		}
		disposition, native := turnlog.FromClaude(result.Subtype, result.TerminalReason, result.IsError, result.LifecycleState)
		_ = recorder.End(persist, turnID, turnlog.Terminal{Disposition: disposition, NativeTerminal: native, At: time.Now()})
	}()
}

func (driver *Driver) validate(request Request) error {
	if request.Method != "" || request.Version != ProtocolVersion || request.BindingID != driver.bindingID || request.NativeSessionID != driver.sessionID ||
		!validInputID(request.InputID) || !canonicalUUID(request.CommandUUID) || len(request.Text) == 0 {
		return errors.New("invalid driver request")
	}
	want, err := CommandUUID(request.NativeSessionID, request.InputID)
	if err != nil || request.CommandUUID != want {
		return errors.New("command UUID does not match immutable delivery")
	}
	return nil
}

func classify(request Request, receipt claude.Receipt, err error) Response {
	if err != nil {
		if native, ok := claude.AsControllerError(err); ok && native.DefiniteNoEffect {
			return failure(request, "native_not_executed", "Claude rejected the delivery before native execution")
		}
		return unknown(request, "native_outcome_unknown", "Claude may have accepted the delivery but its exact queued receipt was not observed")
	}
	if receipt.MessageID != request.CommandUUID || receipt.SessionID != request.NativeSessionID || receipt.State != "queued" {
		return unknown(request, "invalid_native_receipt", "Claude returned a receipt that did not match the requested delivery")
	}
	return Response{
		Version: ProtocolVersion, InputID: request.InputID, CommandUUID: request.CommandUUID,
		NativeSessionID: request.NativeSessionID, Outcome: "succeeded", ReceiptState: "queued",
	}
}

func failure(request Request, code, summary string) Response {
	return Response{Version: ProtocolVersion, InputID: request.InputID, CommandUUID: request.CommandUUID,
		NativeSessionID: request.NativeSessionID, Outcome: "failed", Code: code, Summary: summary}
}

func unknown(request Request, code, summary string) Response {
	return Response{Version: ProtocolVersion, InputID: request.InputID, CommandUUID: request.CommandUUID,
		NativeSessionID: request.NativeSessionID, Outcome: "outcome_unknown", Code: code, Summary: summary}
}

func requestFingerprint(request Request) [sha256.Size]byte {
	encoded, _ := json.Marshal(request)
	return sha256.Sum256(encoded)
}

func canonicalUUID(value string) bool {
	parsed, err := uuid.Parse(value)
	return err == nil && parsed.String() == value
}

func validInputID(value string) bool {
	if !inputPattern.MatchString(value) {
		return false
	}
	// Teamup's 128-bit Crockford encoding has three zero padding bits, so only
	// these final symbols are canonical.
	last := value[len(value)-1]
	return last == '0' || last == '4' || last == '8' || last == 'c' || last == 'g' || last == 'm' || last == 'r' || last == 'w'
}

// RuntimeSource names the managed Claude stream as the source of every item.
const RuntimeSource = "claude.stream"

// Runtime is the status response's runtime: the plugin's own copy of the
// core runtime item shapes (the session manager cannot import core), held
// to the same JSON by a golden file in both modules.
type Runtime struct {
	Harness     *RuntimeHarness     `json:"harness,omitempty"`
	Model       *RuntimeModel       `json:"model,omitempty"`
	Context     *RuntimeContext     `json:"context,omitempty"`
	SessionCost *RuntimeSessionCost `json:"session_cost,omitempty"`
}

type RuntimeHarness struct {
	ID         string    `json:"id"`
	Version    *string   `json:"version"`
	ObservedAt time.Time `json:"observed_at"`
	Source     string    `json:"source"`
}

type RuntimeModel struct {
	ID         string    `json:"id"`
	Effort     *string   `json:"effort"`
	ObservedAt time.Time `json:"observed_at"`
	Source     string    `json:"source"`
}

type RuntimeContext struct {
	UsedTokens   int64     `json:"used_tokens"`
	WindowTokens *int64    `json:"window_tokens"`
	ObservedAt   time.Time `json:"observed_at"`
	Source       string    `json:"source"`
}

type RuntimeSessionCost struct {
	USD        float64   `json:"usd"`
	ObservedAt time.Time `json:"observed_at"`
	Source     string    `json:"source"`
}

// RuntimeFrom is the stream's own observation in wire form, nil when it
// reported nothing. The model carries no effort: the stream does not
// report one, and the launch profile is never published as observed.
func RuntimeFrom(observed claude.Runtime) *Runtime {
	var runtime Runtime
	if item := observed.Harness; item != nil {
		version := item.Value
		runtime.Harness = &RuntimeHarness{ID: "claude", Version: &version, ObservedAt: item.ObservedAt, Source: RuntimeSource}
	}
	if item := observed.Model; item != nil {
		runtime.Model = &RuntimeModel{ID: item.Value, ObservedAt: item.ObservedAt, Source: RuntimeSource}
	}
	if item := observed.Context; item != nil {
		// The item is as new as its newest part: the used sample, or the
		// window a later result joined to that same sample.
		at := item.UsedAt
		var window *int64
		if item.WindowTokens != nil {
			value := *item.WindowTokens
			window = &value
			if item.WindowAt.After(at) {
				at = item.WindowAt
			}
		}
		runtime.Context = &RuntimeContext{UsedTokens: item.UsedTokens, WindowTokens: window, ObservedAt: at, Source: RuntimeSource}
	}
	if item := observed.Cost; item != nil {
		runtime.SessionCost = &RuntimeSessionCost{USD: item.USD, ObservedAt: item.ObservedAt, Source: RuntimeSource}
	}
	if runtime == (Runtime{}) {
		return nil
	}
	return &runtime
}
