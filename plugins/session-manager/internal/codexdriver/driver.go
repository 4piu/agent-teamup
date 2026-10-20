// Package codexdriver adapts one manager-owned Codex controller to
// binding-scoped native delivery requests. Transport is deliberately
// separate so the delivery state machine is testable without Teamup core or a
// live App Server.
package codexdriver

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/turnlog"
	"github.com/google/uuid"
)

const (
	ProtocolVersion   = codex.RuntimeStatusVersion
	SteerMethodID     = "codex/steer"
	StartTurnMethodID = "codex/start-turn"
	StatusMethodID    = "codex/status"
)

var (
	bindingPattern = regexp.MustCompile(`^bnd_[0-9a-f]{32}$`)
	inputPattern   = regexp.MustCompile(`^inp_[0-9abcdefghjkmnpqrstvwxyz]{26}$`)
)

// Controller is the narrow manager-owned Codex control surface needed for a
// native delivery. Reads are point-in-time observations; Codex enforces the
// start-turn busy and steer expected-turn preconditions at the effect boundary.
type Controller interface {
	Read(context.Context, string, bool) (codex.Thread, error)
	Steer(context.Context, string, string, string, string) (codex.SteerReceipt, error)
	StartTurn(context.Context, string, string, string) (codex.Turn, error)
}

// terminalWaiter is the optional end-of-turn observation of the controller.
type terminalWaiter interface {
	WaitTurnTerminal(context.Context, string, string) (codex.Turn, error)
}

type Request struct {
	Version        int    `json:"version"`
	MethodID       string `json:"method_id"`
	BindingID      string `json:"binding_id"`
	NativeThreadID string `json:"native_thread_id"`
	ExpectedTurnID string `json:"expected_turn_id,omitempty"`
	InputID        string `json:"input_id"`
	Text           string `json:"text"`
}

type Response struct {
	Runtime        *RuntimeObservation `json:"runtime,omitempty"`
	Version        int                 `json:"version"`
	InputID        string              `json:"input_id,omitempty"`
	NativeThreadID string              `json:"native_thread_id,omitempty"`
	ActiveTurnID   string              `json:"active_turn_id,omitempty"`
	// FailedTurnID identifies the last failed turn of a thread whose status is "failed"; Code then carries that
	// turn's failure kind. Both can be empty when Codex reported no turn or no kind.
	FailedTurnID   string                 `json:"failed_turn_id,omitempty"`
	Outcome        string                 `json:"outcome"`
	Code           string                 `json:"code,omitempty"`
	Summary        string                 `json:"summary,omitempty"`
	ReceiptState   string                 `json:"receipt_state,omitempty"`
	Status         string                 `json:"status,omitempty"`
	ObservedAt     string                 `json:"observed_at,omitempty"`
	ManagedContext *teamup.ManagedContext `json:"managed_context,omitempty"`
}

type execution struct {
	fingerprint [sha256.Size]byte
	request     Request
	done        chan struct{}
	response    Response
}

// Driver is scoped to one durable worker binding. Its Controller is a deferred
// manager-owned control that is bound exactly once to the native thread after
// thread/start; canonical thread identity is carried on every request and the
// controller rejects any identity other than that later binding. An identical
// replay observes the first terminal response and never invokes the native
// controller twice.
type Driver struct {
	bindingID string
	control   Controller

	mu         sync.Mutex
	executions map[string]*execution

	recorder turnlog.Recorder
	lifetime context.Context
}

// SetRecorder makes the driver write one turn record per native submission.
// Lifetime bounds the goroutines that wait for each turn's native end.
func (driver *Driver) SetRecorder(recorder turnlog.Recorder, lifetime context.Context) {
	driver.mu.Lock()
	driver.recorder, driver.lifetime = recorder, lifetime
	driver.mu.Unlock()
}

func New(bindingID string, control Controller) (*Driver, error) {
	if !bindingPattern.MatchString(bindingID) || control == nil {
		return nil, errors.New("exact binding and deferred Codex controller are required")
	}
	return &Driver{
		bindingID:  bindingID,
		control:    control,
		executions: make(map[string]*execution),
	}, nil
}

// ExecuteDirect is Execute for a message the manager retries under one input ID
// until the thread is idle. A busy answer is a definite no-effect and is not
// kept as the input's final answer, so the retry reaches the controller; every
// other answer is replayed as usual.
func (driver *Driver) ExecuteDirect(ctx context.Context, request Request) Response {
	key := request.InputID + "/" + request.MethodID
	driver.mu.Lock()
	if existing := driver.executions[key]; existing != nil {
		select {
		case <-existing.done:
			if existing.response.Outcome == "failed" && existing.response.Code == "native_busy" {
				delete(driver.executions, key)
			}
		default:
		}
	}
	driver.mu.Unlock()
	return driver.Execute(ctx, request)
}

func (driver *Driver) Execute(ctx context.Context, request Request) Response {
	if err := driver.validate(request); err != nil {
		return failure(request, "invalid_request", "the private Codex delivery request was rejected before native execution")
	}
	if request.MethodID == StatusMethodID {
		return driver.observeStatus(ctx, request)
	}
	fingerprint := requestFingerprint(request)
	key := request.InputID + "/" + request.MethodID

	driver.mu.Lock()
	if existing := driver.executions[key]; existing != nil {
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
	for _, existing := range driver.executions {
		if existing.request.InputID != request.InputID {
			continue
		}
		if existing.request.Text != request.Text || existing.request.NativeThreadID != request.NativeThreadID {
			driver.mu.Unlock()
			return failure(request, "input_conflict", "the input ID already names different immutable content")
		}
		select {
		case <-existing.done:
			if existing.response.Outcome != "failed" {
				driver.mu.Unlock()
				return unknown(request, "input_already_submitted", "another route for this input may already have an effect")
			}
		default:
			driver.mu.Unlock()
			return unknown(request, "input_still_resolving", "another route for this input is still resolving")
		}
	}
	entry := &execution{fingerprint: fingerprint, request: request, done: make(chan struct{})}
	driver.executions[key] = entry
	driver.mu.Unlock()

	response := driver.executeRecorded(ctx, request)
	driver.mu.Lock()
	entry.response = response
	close(entry.done)
	driver.mu.Unlock()
	return response
}

// executeRecorded writes the turn record around the native call: the record
// exists before the call, so a crash leaves a submission to reconcile, and
// the native answer settles it. Recording never changes the answer.
func (driver *Driver) executeRecorded(ctx context.Context, request Request) Response {
	driver.mu.Lock()
	recorder, lifetime := driver.recorder, driver.lifetime
	driver.mu.Unlock()
	if recorder == nil {
		return driver.execute(ctx, request)
	}
	digest, size := turnlog.Digest(request.Text)
	turnID, recordErr := recorder.Submit(ctx, turnlog.Submission{
		BindingID: driver.bindingID, NativeSessionID: request.NativeThreadID, Trigger: turnlog.TriggerWake,
		NativeInputID: request.InputID, NativeKey: request.InputID, TextSHA256: digest, TextBytes: size,
	})
	response := driver.execute(ctx, request)
	if recordErr != nil || turnID == "" {
		return response
	}
	persist := context.WithoutCancel(ctx)
	switch response.Outcome {
	case "succeeded":
		started := time.Time{}
		if response.ReceiptState == "turn_started" {
			started = time.Now()
		}
		_ = recorder.Admit(persist, turnID, response.ActiveTurnID, started)
		driver.watchTerminal(lifetime, recorder, turnID, request.NativeThreadID, response.ActiveTurnID)
	case "failed":
		_ = recorder.Reject(persist, turnID, response.Code)
	default:
		_ = recorder.Uncertain(persist, turnID, response.Code+": "+response.Summary)
	}
	return response
}

// watchTerminal waits for the native end of the turn the submission joined
// and records it. A controller whose transport ends first is a lost
// connection; a lifetime that ends first records nothing, so the restart
// reconciliation decides.
func (driver *Driver) watchTerminal(lifetime context.Context, recorder turnlog.Recorder, turnID, threadID, nativeTurnID string) {
	waiter, ok := driver.control.(terminalWaiter)
	if !ok || lifetime == nil || nativeTurnID == "" {
		return
	}
	go func() {
		turn, err := waiter.WaitTurnTerminal(lifetime, threadID, nativeTurnID)
		persist := context.WithoutCancel(lifetime)
		if err != nil {
			if native, ok := codex.AsControllerError(err); ok && native.Kind == codex.ErrorTransport {
				_ = recorder.End(persist, turnID, turnlog.Terminal{Disposition: turnlog.ConnectionLost, Error: native.Message, At: time.Now()})
			}
			return
		}
		message, kind := turn.FailureInfo()
		disposition, native := turnlog.FromCodex(turn.Status, kind)
		_ = recorder.End(persist, turnID, turnlog.Terminal{Disposition: disposition, NativeTerminal: native, Error: message, At: time.Now()})
	}()
}

func (driver *Driver) observeStatus(ctx context.Context, request Request) Response {
	response := Response{Version: ProtocolVersion, NativeThreadID: request.NativeThreadID, Outcome: "succeeded", Status: "unknown"}
	if source, ok := driver.control.(runtimeReader); ok {
		if runtime, err := source.RuntimeObservation(ctx, request.NativeThreadID); err == nil && !runtime.Empty() {
			response.Runtime = &runtime
		}
	}
	thread, err := driver.control.Read(ctx, request.NativeThreadID, true)
	if err != nil || thread.ID != request.NativeThreadID {
		return response
	}
	if thread.Status.Type == "idle" {
		response.Status = "idle"
		for _, turn := range thread.Turns {
			if turn.Status == "inProgress" {
				response.Status = "unknown"
			}
		}
	} else if activeTurnID, active := exactActiveTurn(thread, request.NativeThreadID); active {
		response.Status = "busy"
		response.ActiveTurnID = activeTurnID
	} else if thread.Status.Type == "systemError" && !hasInProgressTurn(thread) {
		// Native truth: Codex keeps systemError until a turn starts, so the thread cannot progress without action.
		// It is reported as failed with the last failed turn's kind, never as idle.
		response.Status = "failed"
		response.FailedTurnID, response.Code = lastFailedTurn(thread)
	}
	if response.Status != "unknown" {
		response.ObservedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	return response
}

func (driver *Driver) execute(ctx context.Context, request Request) Response {
	switch request.MethodID {
	case SteerMethodID:
		return driver.executeSteer(ctx, request)
	case StartTurnMethodID:
		return driver.executeStartTurn(ctx, request)
	default:
		return failure(request, "invalid_request", "unsupported Codex delivery method")
	}
}

func (driver *Driver) executeSteer(ctx context.Context, request Request) Response {
	thread, err := driver.control.Read(ctx, request.NativeThreadID, true)
	if err != nil {
		// Read is only the precondition observation. Regardless of why it
		// failed, this driver has not invoked the effectful steer boundary.
		return failure(request, "native_not_executed", "Codex state could not be read, so no steer was attempted")
	}
	turnID, ok := exactActiveTurn(thread, request.NativeThreadID)
	if !ok || (request.ExpectedTurnID != "" && turnID != request.ExpectedTurnID) {
		return failure(request, "native_not_active", "the bound Codex thread did not have exactly one active turn")
	}

	receipt, err := driver.control.Steer(ctx, request.NativeThreadID, turnID, request.InputID, request.Text)
	if err != nil {
		if native, ok := codex.AsControllerError(err); ok && native.DefiniteNoEffect {
			return failure(request, "native_not_executed", "Codex rejected the steer before native execution")
		}
		return unknown(request, "native_outcome_unknown", "Codex may have accepted the steer but its exact receipt was not observed")
	}
	if receipt.ThreadID != request.NativeThreadID || receipt.TurnID != turnID {
		return unknown(request, "invalid_native_receipt", "Codex returned a receipt that did not match the requested active turn")
	}
	return Response{
		Version: ProtocolVersion, InputID: request.InputID, NativeThreadID: request.NativeThreadID,
		ActiveTurnID: turnID, Outcome: "succeeded", ReceiptState: "steered",
	}
}

func (driver *Driver) executeStartTurn(ctx context.Context, request Request) Response {
	// This observation provides a useful pre-effect failure, not a reservation:
	// Codex's turn/start enforces the active-turn race at the native boundary.
	thread, err := driver.control.Read(ctx, request.NativeThreadID, true)
	if err != nil {
		return failure(request, "native_not_executed", "Codex state could not be read, so no turn was attempted")
	}
	if thread.ID != request.NativeThreadID {
		return failure(request, "native_not_executed", "Codex returned a different thread, so no turn was attempted")
	}
	// A thread at systemError accepts turn/start: it is how a failed worker recovers.
	if thread.Status.Type != "idle" && thread.Status.Type != "systemError" {
		return failure(request, "native_busy", "the bound Codex thread is not idle")
	}
	for _, turn := range thread.Turns {
		if turn.Status == "inProgress" {
			return failure(request, "native_busy", "the bound Codex thread has an active turn")
		}
	}
	turn, err := driver.control.StartTurn(ctx, request.NativeThreadID, request.InputID, request.Text)
	if err != nil {
		if native, ok := codex.AsControllerError(err); ok && native.DefiniteNoEffect {
			if native.Method == "turn/start" && native.Message == "thread already has an active turn" {
				return failure(request, "native_busy", "Codex rejected turn/start because a turn is active")
			}
			return failure(request, "native_not_executed", "Codex rejected turn/start before native execution")
		}
		return unknown(request, "native_outcome_unknown", "Codex may have accepted turn/start but its exact receipt was not observed")
	}
	if !canonicalUUID(turn.ID) || !validTurnStatus(turn.Status) {
		return unknown(request, "invalid_native_receipt", "Codex returned an invalid turn-start receipt")
	}
	return Response{
		Version: ProtocolVersion, InputID: request.InputID, NativeThreadID: request.NativeThreadID,
		ActiveTurnID: turn.ID, Outcome: "succeeded", ReceiptState: "turn_started",
	}
}

func validTurnStatus(status string) bool {
	switch status {
	case "inProgress", "completed", "failed", "interrupted":
		return true
	default:
		return false
	}
}

func (driver *Driver) validate(request Request) error {
	if request.MethodID == StatusMethodID && request.Version == ProtocolVersion && request.BindingID == driver.bindingID && canonicalUUID(request.NativeThreadID) && request.InputID == "" && request.Text == "" {
		return nil
	}
	if request.Version != ProtocolVersion || request.BindingID != driver.bindingID ||
		(request.MethodID != SteerMethodID && request.MethodID != StartTurnMethodID) ||
		!canonicalUUID(request.NativeThreadID) || !validInputID(request.InputID) ||
		(request.ExpectedTurnID != "" && !canonicalUUID(request.ExpectedTurnID)) ||
		len(request.Text) == 0 ||
		!utf8.ValidString(request.Text) || strings.IndexByte(request.Text, 0) >= 0 {
		return errors.New("invalid driver request")
	}
	return nil
}

func hasInProgressTurn(thread codex.Thread) bool {
	for _, turn := range thread.Turns {
		if turn.Status == "inProgress" {
			return true
		}
	}
	return false
}

// lastFailedTurn returns the ID and failure kind of the newest turn whose status is failed.
func lastFailedTurn(thread codex.Thread) (id, kind string) {
	for index := len(thread.Turns) - 1; index >= 0; index-- {
		if thread.Turns[index].Status == "failed" {
			_, kind := thread.Turns[index].FailureInfo()
			return thread.Turns[index].ID, kind
		}
	}
	return "", ""
}

func exactActiveTurn(thread codex.Thread, threadID string) (string, bool) {
	if thread.ID != threadID || thread.Status.Type != "active" {
		return "", false
	}
	active := ""
	for _, turn := range thread.Turns {
		if turn.Status != "inProgress" {
			continue
		}
		if active != "" || !canonicalUUID(turn.ID) {
			return "", false
		}
		active = turn.ID
	}
	return active, active != ""
}

func failure(request Request, code, summary string) Response {
	return Response{Version: ProtocolVersion, InputID: request.InputID,
		NativeThreadID: request.NativeThreadID, Outcome: "failed", Code: code, Summary: summary}
}

func unknown(request Request, code, summary string) Response {
	return Response{Version: ProtocolVersion, InputID: request.InputID,
		NativeThreadID: request.NativeThreadID, Outcome: "outcome_unknown", Code: code, Summary: summary}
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
	return strings.ContainsRune("048cgmrw", rune(value[len(value)-1]))
}
