package copilot

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/google/uuid"
)

const (
	PromptMethodID       = "copilot/execute-prompt"
	managedPollInterval  = 250 * time.Millisecond
	managedDeliveryLimit = 100
)

var errManagedDeliveryMismatch = errors.New("managed native input response ID mismatch")

type managedFrame struct {
	Kind            string                      `json:"kind"`
	ID              uint64                      `json:"id,omitempty"`
	Method          string                      `json:"method,omitempty"`
	Input           json.RawMessage             `json:"input,omitempty"`
	Result          json.RawMessage             `json:"result,omitempty"`
	Error           string                      `json:"error,omitempty"`
	InputID         string                      `json:"input_id,omitempty"`
	Text            string                      `json:"text,omitempty"`
	Outcome         string                      `json:"outcome,omitempty"`
	Code            string                      `json:"code,omitempty"`
	Summary         string                      `json:"summary,omitempty"`
	StopReason      string                      `json:"stop_reason,omitempty"`
	MemberID        string                      `json:"member_id,omitempty"`
	NativeSubject   string                      `json:"native_subject,omitempty"`
	PinnedMember    *connectorchat.PinnedMember `json:"pinned_member,omitempty"`
	ChildGeneration uint64                      `json:"child_generation,omitempty"`
	FreshJoin       bool                        `json:"fresh_join,omitempty"`
	Status          string                      `json:"status,omitempty"`
	ObservedAt      *time.Time                  `json:"observed_at,omitempty"`
}

type managedStream struct {
	mu      sync.Mutex
	encode  func(managedFrame) error
	nextID  uint64
	pending map[uint64]chan managedFrame
	// retained is BYOC-only (nil for managed): each request's input ID, kept
	// until its matching response arrives even after its caller gave up, so
	// an unsettled native call keeps blocking the next one.
	retained map[uint64]string
	// retainedKind and kinds (methodID to ResponseKind) let a retained call
	// validate its receipt's shape before settling; BYOC-only.
	retainedKind map[uint64]string
	kinds        map[string]string
}

func (stream *managedStream) write(frame managedFrame) error {
	stream.mu.Lock()
	defer stream.mu.Unlock()
	return stream.encode(frame)
}

func (stream *managedStream) execute(ctx context.Context, inputID, text, methodID string) (managedFrame, error) {
	stream.mu.Lock()
	stream.nextID++
	id := stream.nextID
	response := make(chan managedFrame, 1)
	stream.pending[id] = response
	if stream.retained != nil {
		stream.retained[id] = inputID
		if stream.retainedKind == nil {
			stream.retainedKind = map[uint64]string{}
		}
		stream.retainedKind[id] = stream.kinds[methodID]
	}
	err := stream.encode(managedFrame{Kind: "delivery_request", ID: id, Method: methodID, InputID: inputID, Text: text})
	stream.mu.Unlock()
	if err != nil {
		if stream.retained == nil {
			stream.remove(id)
		}
		// A retained write error is uncertain: the request may have been
		// delivered, so the call stays outstanding until a valid receipt.
		return managedFrame{}, err
	}
	if stream.retained == nil {
		defer stream.remove(id)
	}
	select {
	case result := <-response:
		return result, nil
	case <-ctx.Done():
		return managedFrame{}, ctx.Err()
	}
}

// busy reports a retained native call still awaiting its receipt.
func (stream *managedStream) busy() bool {
	stream.mu.Lock()
	defer stream.mu.Unlock()
	return len(stream.retained) > 0
}

func (stream *managedStream) resolve(frame managedFrame) bool {
	stream.mu.Lock()
	response := stream.pending[frame.ID]
	if stream.retained != nil {
		// Only a matching, well-formed receipt settles a retained call.
		if want, ok := stream.retained[frame.ID]; !ok || frame.InputID != want || !validNativeReceipt(frame, stream.retainedKind[frame.ID]) {
			stream.mu.Unlock()
			return false
		}
		delete(stream.pending, frame.ID)
		delete(stream.retained, frame.ID)
		delete(stream.retainedKind, frame.ID)
	}
	stream.mu.Unlock()
	if response == nil {
		return false
	}
	select {
	case response <- frame:
		return true
	default:
		return false
	}
}
func (stream *managedStream) remove(id uint64) {
	stream.mu.Lock()
	delete(stream.pending, id)
	delete(stream.retained, id)
	delete(stream.retainedKind, id)
	stream.mu.Unlock()
}

// validNativeReceipt accepts exactly the receipt shapes that
// managedDriverOutcomeForMethod recognizes for a method's response kind; an
// unknown kind accepts either success shape.
func validNativeReceipt(frame managedFrame, kind string) bool {
	switch frame.Outcome {
	case "succeeded":
		terminal := frame.StopReason != "" && frame.Code == "" && frame.Summary == ""
		queued := frame.StopReason == "" && frame.Code == "native_message_queued" && frame.Summary == ""
		switch kind {
		case "terminal_prompt":
			return terminal
		case "queued":
			return queued
		default:
			return terminal || queued
		}
	case "failed", "outcome_unknown":
		return frame.Code != "" && frame.Summary != "" && frame.StopReason == ""
	default:
		return false
	}
}

type managedDeliveryStore interface {
	PendingDeliveries(context.Context, string, int) ([]connectorchat.DeliveryDocument, error)
	InputTransport() connectorchat.InputTransport
	UpdateStatus(context.Context, localroom.AgentStatus) error
	SessionGeneration() uint64
}

type managedDeliveryPump struct {
	room               connectorchat.ToolRoom
	store              managedDeliveryStore
	stream             *managedStream
	methods            map[string]ManagedMethod // Trusted native action, never a sender selector.
	displayName        string
	owner              connectorchat.InputOwner
	mu                 sync.Mutex
	activity           string
	generation         uint64
	deferredGeneration uint64
	blocked            bool
	sessionGeneration  uint64
}

func (pump *managedDeliveryPump) observeStatus(ctx context.Context, frame managedFrame) error {
	status := localroom.AgentStatus{Status: frame.Status, ObservedAt: frame.ObservedAt}
	if frame.Code != "" || frame.Summary != "" {
		status.Reason = &connectorchat.Reason{Code: frame.Code, Summary: frame.Summary}
	}
	if err := pump.store.UpdateStatus(ctx, status); err != nil {
		return err
	}
	pump.mu.Lock()
	if pump.activity != frame.Status {
		pump.generation++
	}
	pump.activity = frame.Status
	pump.mu.Unlock()
	return nil
}

func (pump *managedDeliveryPump) run(ctx context.Context) {
	// The delivery pump is background work: it never starts the server.
	ctx = connectorchat.Passive(ctx)
	ticker := time.NewTicker(managedPollInterval)
	defer ticker.Stop()
	for {
		_ = pump.executePending(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (pump *managedDeliveryPump) executePending(ctx context.Context) error {
	generation := pump.store.SessionGeneration()
	if generation != pump.sessionGeneration {
		pump.owner = connectorchat.InputOwner{}
		pump.sessionGeneration = generation
		pump.mu.Lock()
		pump.blocked = false
		pump.mu.Unlock()
	}
	if key, start, pending := pump.owner.PendingOperation(); pending {
		result, err := pump.owner.Execute(ctx, pump.store.InputTransport(), key, start, pump.executeNative)
		if err == nil {
			pump.noteReceipt(result)
		}
		return err
	}
	pump.mu.Lock()
	blocked := pump.blocked && pump.deferredGeneration == pump.generation
	pump.mu.Unlock()
	if blocked {
		return nil
	}
	pending, err := pump.store.PendingDeliveries(ctx, pump.room.Attachment().MemberID, managedDeliveryLimit)
	if err != nil || len(pending) == 0 {
		return err
	}
	for _, candidate := range pending {
		result, err := pump.owner.Execute(ctx, pump.store.InputTransport(), "managed-live-"+candidate.ID+"-"+uuid.NewString(), connectorchat.StartInputRequest{Kind: "live", DeliveryID: candidate.ID, ExpectedRevision: candidate.Revision}, pump.executeNative)
		if err == nil && result.Input.ID != "" {
			pump.noteReceipt(result)
			return nil
		}
		var rejected connectorchat.ResponseError
		if err != nil && (!errors.As(err, &rejected) || rejected.APIErrorCode() != "input_not_ready" && rejected.APIErrorCode() != "revision_conflict") {
			return err
		}
	}
	result, err := pump.owner.Execute(ctx, pump.store.InputTransport(), "managed-backlog-"+uuid.NewString(), connectorchat.StartInputRequest{Kind: "backlog"}, pump.executeNative)
	if err == nil {
		pump.noteReceipt(result)
	}
	return err
}

func (pump *managedDeliveryPump) noteReceipt(result connectorchat.FinishedInput) {
	if result.Input.Receipt != nil && result.Input.Receipt.Outcome == "deferred" {
		pump.mu.Lock()
		pump.blocked = true
		pump.deferredGeneration = pump.generation
		pump.mu.Unlock()
	}
}

func (pump *managedDeliveryPump) executeNative(ctx context.Context, input connectorchat.DeliveryInput, messages []connectorchat.InputMessage) connectorchat.FinishInputRequest {
	text, err := connectorchat.RenderDeliveryInput(input, messages)
	if err != nil {
		return managedNoEffect("failed", "invalid_message", "The complete original Teamup input could not be rendered.")
	}
	pump.mu.Lock()
	activity := pump.activity
	pump.mu.Unlock()
	routes := []string{}
	requestedPriority := input.Kind == "live" && input.Priority == "priority"
	priority := requestedPriority && activity == "busy"
	if priority {
		routes = append(routes, "steer", "interrupt")
	}
	if activity == "idle" {
		routes = append(routes, "start")
	}
	routes = append(routes, "queue")
	var prior *connectorchat.PriorityResult
	for _, action := range routes {
		method, ok := pump.methods[action]
		if !ok {
			continue
		}
		response, err := pump.stream.execute(ctx, input.ID, text, method.MethodID)
		if err == nil && response.InputID != input.ID {
			err = errManagedDeliveryMismatch
		}
		proof := managedDriverOutcomeForMethod(response, err, pump.displayName, method)
		if action == "steer" || action == "interrupt" {
			proof.PriorityResult = &connectorchat.PriorityResult{Action: action, Outcome: "unknown", Reason: proof.Reason}
			if proof.Outcome == "succeeded" && proof.Boundary == "native_queue" && action == "steer" {
				proof.PriorityResult.Outcome = "not_applied"
				proof.PriorityResult.Reason = &connectorchat.Reason{Code: "native_priority_queued", Summary: pump.displayName + " accepted native queue preference, not receiver-context steering."}
			} else if proof.Outcome == "succeeded" {
				proof.PriorityResult.Outcome = "applied"
				if action == "steer" {
					proof.Boundary = "steered"
				} else {
					proof.Boundary = "interrupted_and_accepted"
				}
			}
			if proof.Outcome == "failed" {
				proof.PriorityResult.Outcome = "not_applied"
				prior = proof.PriorityResult
				continue
			}
		}
		if proof.PriorityResult == nil {
			proof.PriorityResult = prior
			if requestedPriority && prior == nil {
				proof.PriorityResult = &connectorchat.PriorityResult{Action: "none", Outcome: "not_attempted", Reason: &connectorchat.Reason{Code: "priority_safe_route", Summary: pump.displayName + " accepted the safe normal input route; priority handling was unavailable."}}
			}
		}
		if proof.Outcome == "failed" {
			proof.Outcome = "deferred"
		}
		return proof
	}
	proof := managedNoEffect("deferred", "native_input_not_ready", pump.displayName+" has no proven safe input route for its current activity; input remains queued.")
	proof.PriorityResult = prior
	if requestedPriority && prior == nil {
		proof.PriorityResult = &connectorchat.PriorityResult{Action: "none", Outcome: "not_attempted", Reason: proof.Reason}
	}
	return proof
}

func managedNoEffect(outcome, code, summary string) connectorchat.FinishInputRequest {
	return connectorchat.FinishInputRequest{Outcome: outcome, Boundary: "no_input_effect", Reason: &connectorchat.Reason{Code: code, Summary: summary}}
}

func managedDriverOutcome(response managedFrame, err error) connectorchat.FinishInputRequest {
	return managedDriverOutcomeForMethod(response, err, "Copilot", ManagedMethod{NativeAction: "start", ResponseKind: "terminal_prompt"})
}

func managedDriverOutcomeForMethod(response managedFrame, err error, displayName string, method ManagedMethod) connectorchat.FinishInputRequest {
	unknown := connectorchat.FinishInputRequest{Outcome: "outcome_unknown", Boundary: "unknown", Reason: &connectorchat.Reason{Code: "native_result_unknown", Summary: displayName + " may have accepted the input, but its exact receipt was not observed."}}
	if err != nil {
		return unknown
	}
	switch response.Outcome {
	case "succeeded":
		if method.ResponseKind == "terminal_prompt" && response.StopReason != "" && response.Code == "" && response.Summary == "" {
			return connectorchat.FinishInputRequest{Outcome: "succeeded", Boundary: "accepted", NativeCorrelation: &response.InputID}
		}
		if method.ResponseKind == "queued" && response.StopReason == "" && response.Code == "native_message_queued" && response.Summary == "" {
			return connectorchat.FinishInputRequest{Outcome: "succeeded", Boundary: "native_queue", NativeCorrelation: &response.InputID}
		}
	case "failed", "outcome_unknown":
		if response.Code != "" && response.Summary != "" && response.StopReason == "" {
			if response.Outcome == "failed" {
				return managedNoEffect("failed", response.Code, response.Summary)
			}
			unknown.Reason = &connectorchat.Reason{Code: response.Code, Summary: response.Summary}
			return unknown
		}
	}
	return unknown
}

func managedNativeMethods(methods []ManagedMethod) (connectorchat.NativeSupport, map[string]ManagedMethod, error) {
	support := connectorchat.NativeSupport{}
	index := map[string]ManagedMethod{}
	if len(methods) == 0 {
		return support, nil, errors.New("managed native routes required")
	}
	for _, method := range methods {
		if method.MethodID == "" || method.DisplayLabel == "" || method.SuccessBoundary == "" || method.ResponseKind != "terminal_prompt" && method.ResponseKind != "queued" || index[method.NativeAction].MethodID != "" {
			return support, nil, errors.New("invalid managed native route")
		}
		switch method.NativeAction {
		case "start":
			support.Start = true
		case "queue":
			support.Queue = true
		case "steer":
			if method.ResponseKind == "queued" {
				support.Queue = true
			} else {
				support.Steer = true
			}
		case "interrupt":
			support.Interrupt = true
		default:
			return support, nil, errors.New("managed native action must be start, queue, steer, or interrupt")
		}
		index[method.NativeAction] = method
	}
	return support, index, nil
}
