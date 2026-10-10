package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/google/uuid"
	"sync"
	"time"
)

const (
	deliveryPollInterval = 250 * time.Millisecond
	maximumDeliveryPage  = 100
)

type NativeOutcome struct {
	State   string
	Code    string
	Summary string
	Result  map[string]any
}
type DeliveryStore interface {
	PendingDeliveries(context.Context, string, int) ([]connectorchat.DeliveryDocument, error)
	InputTransport() connectorchat.InputTransport
}
type NativeDriver interface {
	Execute(context.Context, string, string) (DriverResponse, error)
}
type DeliveryPump struct {
	mu                sync.Mutex
	room              Room
	store             DeliveryStore
	driver            NativeDriver
	route             string
	outcome           func(DriverResponse, error) NativeOutcome
	owner             connectorchat.InputOwner
	lastSignature     string
	deferredReadiness string
	deferredSize      bool
	nativeReadiness   string
	nativeDeliveryIDs []string
	deferredIDs       map[string]bool
	generation        uint64
}

func NewDeliveryPump(room Room, store DeliveryStore, driver NativeDriver) (*DeliveryPump, error) {
	return newDeliveryPump(room, store, driver, QueueMethodID, driverOutcome)
}
func NewCompatibilityDeliveryPump(room Room, store DeliveryStore, driver NativeDriver) (*DeliveryPump, error) {
	return newDeliveryPump(room, store, driver, CompatibilityMethodID, compatibilityDriverOutcome)
}
func NewSessionMessageDeliveryPump(room Room, store DeliveryStore, driver NativeDriver) (*DeliveryPump, error) {
	return newDeliveryPump(room, store, driver, SessionMessageMethodID, sessionMessageDriverOutcome)
}
func newDeliveryPump(room Room, store DeliveryStore, driver NativeDriver, route string, classify func(DriverResponse, error) NativeOutcome) (*DeliveryPump, error) {
	if room == nil || store == nil || driver == nil {
		return nil, errors.New("Claude room, input store and native driver required")
	}
	return &DeliveryPump{room: room, store: store, driver: driver, route: route, outcome: classify}, nil
}
func (pump *DeliveryPump) Run(ctx context.Context) {
	// The delivery pump is background work: it never starts the server.
	ctx = connectorchat.Passive(ctx)
	ticker := time.NewTicker(deliveryPollInterval)
	defer ticker.Stop()
	for {
		_ = pump.ExecutePending(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
func (pump *DeliveryPump) ExecutePending(ctx context.Context) error {
	pump.mu.Lock()
	defer pump.mu.Unlock()
	memberID := pump.room.Attachment().MemberID
	if memberID == "" {
		return errors.New("Claude room has no attached member")
	}
	if source, ok := pump.room.(interface{ SessionGeneration() uint64 }); ok {
		generation := source.SessionGeneration()
		if generation != pump.generation {
			pump.owner = connectorchat.InputOwner{}
			pump.lastSignature = ""
			pump.generation = generation
			pump.deferredReadiness = ""
		}
	}
	transport := pump.store.InputTransport()
	if key, start, pending := pump.owner.PendingOperation(); pending {
		result, err := pump.owner.Execute(ctx, transport, key, start, pump.executeNative)
		pump.recordDeferred(result)
		return err
	}
	pending, err := pump.store.PendingDeliveries(ctx, memberID, maximumDeliveryPage)
	if err != nil {
		return err
	}
	if len(pending) == 0 {
		pump.lastSignature = ""
		return nil
	}
	snapshot, err := pump.room.Snapshot(ctx)
	if err != nil {
		return err
	}
	status := "unknown"
	paused := false
	if members, ok := snapshot["members"].([]any); ok {
		for _, value := range members {
			if member, ok := value.(map[string]any); ok && member["id"] == memberID {
				status, _ = member["status"].(string)
				paused, _ = member["delivery_paused"].(bool)
			}
		}
	}
	ids := make([]string, len(pending))
	hasDeferred := false
	for index, delivery := range pending {
		ids[index] = delivery.ID
		if pump.deferredIDs[delivery.ID] {
			hasDeferred = true
		}
	}
	if !hasDeferred {
		pump.deferredReadiness = ""
		pump.deferredIDs = nil
	}
	signatureBytes, _ := json.Marshal([]any{ids, status, paused, pump.generation})
	signature := string(signatureBytes)
	readinessBytes, _ := json.Marshal([]any{status, paused, pump.generation})
	readiness := string(readinessBytes)
	if pump.deferredReadiness == readiness && !pump.deferredSize {
		return nil
	}
	if signature == pump.lastSignature {
		return nil
	}
	pump.lastSignature = signature
	if paused || status == "offline" || status == "unavailable" || (pump.route == CompatibilityMethodID && status != "idle") {
		return nil
	}
	start := connectorchat.StartInputRequest{Kind: "backlog"}
	// Only a fresh priority input may retain its priority action semantics.
	// Retained backlog is always one ordinary native input.
	if status == "busy" {
		for _, delivery := range pending {
			if delivery.Priority == "priority" && delivery.Reason == nil {
				start = connectorchat.StartInputRequest{Kind: "live", DeliveryID: delivery.ID, ExpectedRevision: delivery.Revision}
				break
			}
		}
	}
	pump.nativeReadiness = readiness
	result, executeErr := pump.owner.Execute(ctx, transport, "claude_input_"+uuid.NewString(), start, pump.executeNative)
	err = executeErr
	pump.recordDeferred(result)
	return err
}

func (pump *DeliveryPump) recordDeferred(result connectorchat.FinishedInput) {
	if result.Input.Receipt != nil && result.Input.Receipt.Outcome == "deferred" {
		// A heartbeat or unrelated arrival is not evidence that a rejected route
		// became ready. A proved size limitation may be retried after queue edits.
		pump.deferredReadiness = pump.nativeReadiness
		pump.deferredIDs = make(map[string]bool, len(pump.nativeDeliveryIDs))
		for _, id := range pump.nativeDeliveryIDs {
			pump.deferredIDs[id] = true
		}
		pump.deferredSize = result.Input.Receipt.Reason != nil && result.Input.Receipt.Reason.Code == "backlog_too_large"
	} else if result.Input.Receipt != nil {
		pump.deferredReadiness = ""
		pump.deferredSize = false
		pump.deferredIDs = nil
	}
}
func (pump *DeliveryPump) executeNative(ctx context.Context, input connectorchat.DeliveryInput, messages []connectorchat.InputMessage) connectorchat.FinishInputRequest {
	pump.nativeDeliveryIDs = make([]string, len(messages))
	for index, message := range messages {
		pump.nativeDeliveryIDs[index] = message.DeliveryID
	}
	text, err := connectorchat.RenderDeliveryInput(input, messages)
	if err != nil {
		return connectorchat.FinishInputRequest{Outcome: "failed", Boundary: "no_input_effect", Reason: &connectorchat.Reason{Code: "invalid_message", Summary: "The full Teamup input could not be rendered; no native input occurred."}}
	}
	response, driverErr := pump.driver.Execute(ctx, input.ID, text)
	result := pump.outcome(response, driverErr)
	if driverErr == nil && (response.Version != driverProtocolVersion || response.InputID != input.ID || response.NativeSessionID != pump.room.Attachment().NativeSubject) {
		result = NativeOutcome{State: "outcome_unknown", Code: "native_identity_mismatch", Summary: "The native receipt did not identify this exact input and conversation."}
	}
	proof := connectorchat.FinishInputRequest{Outcome: result.State}
	switch result.State {
	case "succeeded":
		if pump.route == QueueMethodID {
			proof.Boundary = "native_queue"
			correlation := response.CommandUUID
			proof.NativeCorrelation = &correlation
		} else {
			proof.Boundary = "accepted"
			if pump.route == SessionMessageMethodID {
				// This surface accepts into Claude's per-session inbox. The exact
				// root prompt hook proves acceptance, not a Start-capable route.
				proof.Boundary = "native_queue"
			}
			correlation := input.ID
			proof.NativeCorrelation = &correlation
		}
	case "failed":
		proof.Outcome = "deferred"
		proof.Boundary = "no_input_effect"
		proof.Reason = &connectorchat.Reason{Code: result.Code, Summary: result.Summary}
	case "outcome_unknown":
		proof.Boundary = "unknown"
		proof.Reason = &connectorchat.Reason{Code: result.Code, Summary: result.Summary}
	default:
		proof.Outcome = "outcome_unknown"
		proof.Boundary = "unknown"
		proof.Reason = &connectorchat.Reason{Code: "invalid_native_receipt", Summary: fmt.Sprintf("Claude returned an invalid input outcome %q.", result.State)}
	}
	if input.Kind == "live" && input.Priority == "priority" {
		proof.PriorityResult = &connectorchat.PriorityResult{Action: "none", Outcome: "not_attempted", Reason: &connectorchat.Reason{Code: "priority_not_supported", Summary: "This Claude surface has no proven steering or interruption route; ordinary input handling was used."}}
	}
	return proof
}
func compatibilityDriverOutcome(response DriverResponse, err error) NativeOutcome {
	if err != nil {
		var failure *DriverError
		if errors.As(err, &failure) && failure.DefiniteNoEffect {
			return NativeOutcome{State: "failed", Code: "terminal_not_executed", Summary: "The bound Claude tmux pane was unavailable before terminal input began."}
		}
		return NativeOutcome{State: "outcome_unknown", Code: "terminal_result_unknown", Summary: "Terminal input may have reached Claude, but its exact UserPromptSubmit hook receipt was not observed."}
	}
	if response.Version == driverProtocolVersion && response.Outcome == "succeeded" && response.InputID != "" &&
		response.NativeSessionID != "" && response.CommandUUID == "" && response.ReceiptState == "user_prompt_submit" && response.Code == "" && response.Summary == "" {
		return NativeOutcome{State: "succeeded", Code: "compatibility_prompt_observed", Summary: "Claude observed the exact terminal-submitted Teamup prompt on the bound native session.", Result: map[string]any{
			"observed_input_id": response.InputID,
			"native_session_id": response.NativeSessionID,
		}}
	}
	return NativeOutcome{State: "outcome_unknown", Code: "terminal_result_unknown", Summary: "The Claude compatibility driver returned an invalid receipt after terminal input began."}
}

func sessionMessageDriverOutcome(response DriverResponse, err error) NativeOutcome {
	if err != nil {
		var failure *DriverError
		if errors.As(err, &failure) && failure.DefiniteNoEffect {
			return NativeOutcome{State: "failed", Code: "native_message_not_executed", Summary: "The bound Claude session inbox was unavailable before the native message write began."}
		}
		return NativeOutcome{State: "outcome_unknown", Code: "native_message_result_unknown", Summary: "Claude may have accepted the native session message, but its exact UserPromptSubmit hook receipt was not observed."}
	}
	if response.Version == driverProtocolVersion && response.Outcome == "succeeded" && response.InputID != "" &&
		response.NativeSessionID != "" && response.CommandUUID == "" && response.ReceiptState == "user_prompt_submit" && response.Code == "" && response.Summary == "" {
		return NativeOutcome{State: "succeeded", Code: "native_session_message_observed", Summary: "Claude's bound native session observed the exact Teamup message from its per-session inbox.", Result: map[string]any{
			"observed_input_id": response.InputID,
			"native_session_id": response.NativeSessionID,
		}}
	}
	return NativeOutcome{State: "outcome_unknown", Code: "native_message_result_unknown", Summary: "The Claude native session-message driver returned an invalid receipt after the socket write began."}
}

func driverOutcome(response DriverResponse, err error) NativeOutcome {
	if err != nil {
		var failure *DriverError
		if errors.As(err, &failure) && failure.DefiniteNoEffect {
			return NativeOutcome{State: "failed", Code: "native_not_executed", Summary: "The Claude controller was unavailable before any native delivery effect."}
		}
		return NativeOutcome{State: "outcome_unknown", Code: "native_result_unknown", Summary: "Claude may have accepted the delivery, but its exact queued receipt was not available."}
	}
	switch response.Outcome {
	case "succeeded":
		if response.CommandUUID == "" || response.NativeSessionID == "" || response.ReceiptState != "queued" || response.Code != "" || response.Summary != "" {
			return NativeOutcome{State: "outcome_unknown", Code: "native_result_unknown", Summary: "The Claude driver returned an invalid success receipt after native execution."}
		}
		return NativeOutcome{State: "succeeded", Code: "native_queue_accepted", Summary: "Claude accepted one queued message for the bound native session.", Result: map[string]any{
			"queued_command_uuid": response.CommandUUID,
			"native_session_id":   response.NativeSessionID,
		}}
	case "failed":
		if response.Code != "" && response.Summary != "" && response.ReceiptState == "" {
			return NativeOutcome{State: "failed", Code: response.Code, Summary: response.Summary}
		}
	case "outcome_unknown":
		if response.Code != "" && response.Summary != "" && response.ReceiptState == "" {
			return NativeOutcome{State: "outcome_unknown", Code: response.Code, Summary: response.Summary}
		}
	}
	return NativeOutcome{State: "outcome_unknown", Code: "native_result_unknown", Summary: "The Claude driver returned an invalid terminal response after native execution."}
}
