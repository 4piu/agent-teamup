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

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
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

	receipt, err := driver.control.Submit(ctx, request.CommandUUID, request.Text)
	response := classify(request, receipt, err)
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
