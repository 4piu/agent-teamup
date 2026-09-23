package copilot

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

const (
	PromptMethodID       = "copilot/execute-prompt"
	managedPollInterval  = 250 * time.Millisecond
	managedDeliveryLimit = 100
)

var errManagedDeliveryMismatch = errors.New("managed Copilot delivery response ID mismatch")

type managedFrame struct {
	Kind          string          `json:"kind"`
	ID            uint64          `json:"id,omitempty"`
	Method        string          `json:"method,omitempty"`
	Input         json.RawMessage `json:"input,omitempty"`
	Result        json.RawMessage `json:"result,omitempty"`
	Error         string          `json:"error,omitempty"`
	DeliveryID    string          `json:"delivery_id,omitempty"`
	Text          string          `json:"text,omitempty"`
	Outcome       string          `json:"outcome,omitempty"`
	Code          string          `json:"code,omitempty"`
	Summary       string          `json:"summary,omitempty"`
	StopReason    string          `json:"stop_reason,omitempty"`
	MemberID      string          `json:"member_id,omitempty"`
	NativeSubject string          `json:"native_subject,omitempty"`
}

type managedStream struct {
	mu      sync.Mutex
	encode  func(managedFrame) error
	nextID  uint64
	pending map[uint64]chan managedFrame
}

func (stream *managedStream) write(frame managedFrame) error {
	stream.mu.Lock()
	defer stream.mu.Unlock()
	return stream.encode(frame)
}

func (stream *managedStream) execute(ctx context.Context, deliveryID, text, methodID string) (managedFrame, error) {
	stream.mu.Lock()
	stream.nextID++
	id := stream.nextID
	response := make(chan managedFrame, 1)
	stream.pending[id] = response
	err := stream.encode(managedFrame{Kind: "delivery_request", ID: id, Method: methodID, DeliveryID: deliveryID, Text: text})
	stream.mu.Unlock()
	if err != nil {
		stream.remove(id)
		return managedFrame{}, err
	}
	defer stream.remove(id)
	select {
	case result := <-response:
		return result, nil
	case <-ctx.Done():
		return managedFrame{}, ctx.Err()
	}
}

func (stream *managedStream) resolve(frame managedFrame) bool {
	stream.mu.Lock()
	response := stream.pending[frame.ID]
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
	stream.mu.Unlock()
}

type managedDeliveryStore interface {
	PendingDeliveries(context.Context, string, int) ([]connectorchat.DeliveryDocument, error)
	StartDelivery(context.Context, string, int64) (connectorchat.StartedDelivery, error)
	FinishDelivery(context.Context, connectorchat.DeliveryDocument, connectorchat.DeliveryOutcome) error
}

type managedDeliveryPump struct {
	room        connectorchat.ToolRoom
	store       managedDeliveryStore
	stream      *managedStream
	methods     map[string]ManagedMethod
	displayName string
}

func (pump *managedDeliveryPump) run(ctx context.Context) {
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
	memberID := pump.room.Attachment().MemberID
	deliveries, err := pump.store.PendingDeliveries(ctx, memberID, managedDeliveryLimit)
	if err != nil {
		return err
	}
	for _, pending := range deliveries {
		started, startErr := pump.store.StartDelivery(ctx, pending.ID, pending.Revision)
		if startErr != nil {
			return startErr
		}
		if started.Disposition != "execute" {
			continue
		}
		outcome := connectorchat.DeliveryOutcome{State: "failed", Code: "invalid_delivery", Summary: "The connector rejected an invalid " + pump.displayName + " prompt delivery before native execution."}
		method, supported := pump.methods[started.Delivery.MethodID]
		if started.Delivery.ID != pending.ID || started.Delivery.State != "executing" || started.Delivery.Revision <= pending.Revision ||
			!supported || started.Delivery.ContractVersion != 1 || !connectorchat.EmptyJSONObject(started.Delivery.Arguments) {
			if finishErr := pump.finish(ctx, started.Delivery, outcome); finishErr != nil {
				return finishErr
			}
			continue
		}
		message, renderErr := connectorchat.RenderDeliveryMessage(started.Message)
		if renderErr != nil {
			outcome.Code, outcome.Summary = "invalid_message", "The connector could not render the Teamup message; no "+pump.displayName+" native effect occurred."
		} else {
			response, driverErr := pump.stream.execute(ctx, started.Delivery.ID, message, started.Delivery.MethodID)
			if driverErr == nil && response.DeliveryID != started.Delivery.ID {
				driverErr = errManagedDeliveryMismatch
			}
			outcome = managedDriverOutcomeForMethod(response, driverErr, pump.displayName, method)
		}
		if finishErr := pump.finish(ctx, started.Delivery, outcome); finishErr != nil {
			return finishErr
		}
	}
	return nil
}

func managedDriverOutcome(response managedFrame, err error) connectorchat.DeliveryOutcome {
	return managedDriverOutcomeFor(response, err, "Copilot")
}

func managedDriverOutcomeFor(response managedFrame, err error, displayName string) connectorchat.DeliveryOutcome {
	return managedDriverOutcomeForMethod(response, err, displayName, ManagedMethod{ResponseKind: "terminal_prompt"})
}

func managedDriverOutcomeForMethod(response managedFrame, err error, displayName string, method ManagedMethod) connectorchat.DeliveryOutcome {
	if err != nil {
		return connectorchat.DeliveryOutcome{State: "outcome_unknown", Code: "native_result_unknown", Summary: displayName + " may have accepted the prompt, but its terminal result was not observed."}
	}
	switch response.Outcome {
	case "succeeded":
		if method.ResponseKind == "terminal_prompt" && response.StopReason != "" && response.Code == "" && response.Summary == "" {
			return connectorchat.DeliveryOutcome{State: "succeeded", Code: "native_prompt_terminal", Summary: displayName + " completed the bound ACP prompt.", Result: map[string]any{"stop_reason": response.StopReason}}
		}
		if method.ResponseKind == "queued" && response.StopReason == "" && response.Code == "native_message_queued" && response.Summary == "" {
			return connectorchat.DeliveryOutcome{State: "succeeded", Code: response.Code, Summary: method.SuccessBoundary, Result: map[string]any{"method_id": method.MethodID}}
		}
	case "failed", "outcome_unknown":
		if response.Code != "" && response.Summary != "" && response.StopReason == "" {
			return connectorchat.DeliveryOutcome{State: response.Outcome, Code: response.Code, Summary: response.Summary}
		}
	}
	return connectorchat.DeliveryOutcome{State: "outcome_unknown", Code: "native_result_unknown", Summary: "The " + displayName + " driver returned an invalid terminal response."}
}

func (pump *managedDeliveryPump) finish(parent context.Context, delivery connectorchat.DeliveryDocument, outcome connectorchat.DeliveryOutcome) error {
	ctx := parent
	if parent.Err() != nil {
		ctx = context.Background()
	}
	finishCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return pump.store.FinishDelivery(finishCtx, delivery, outcome)
}

func copilotManagedMethod() []localroom.MethodAdvertisement {
	return managedPromptMethod(PromptMethodID, "Copilot")
}

func managedPromptMethod(methodID, displayName string) []localroom.MethodAdvertisement {
	methods, _, _ := managedMethodAdvertisements([]ManagedMethod{{
		MethodID: methodID, DisplayLabel: "Execute ACP prompt",
		SuccessBoundary: displayName + " returned a terminal result for the exact ACP prompt.", ResponseKind: "terminal_prompt",
	}})
	return methods
}

func managedMethodAdvertisements(methods []ManagedMethod) ([]localroom.MethodAdvertisement, map[string]ManagedMethod, error) {
	if len(methods) == 0 || len(methods) > 8 {
		return nil, nil, errors.New("managed delivery methods must contain 1 to 8 entries")
	}
	advertisements := make([]localroom.MethodAdvertisement, 0, len(methods))
	index := make(map[string]ManagedMethod, len(methods))
	for _, method := range methods {
		if method.MethodID == "" || method.DisplayLabel == "" || method.SuccessBoundary == "" || (method.ResponseKind != "terminal_prompt" && method.ResponseKind != "queued") || index[method.MethodID].MethodID != "" {
			return nil, nil, errors.New("managed delivery method is invalid")
		}
		index[method.MethodID] = method
		resultSchema := map[string]any{
			"type": "object", "additionalProperties": false, "required": []string{"stop_reason"},
			"properties": map[string]any{"stop_reason": map[string]any{"type": "string"}},
		}
		if method.ResponseKind == "queued" {
			resultSchema = map[string]any{
				"type": "object", "additionalProperties": false, "required": []string{"method_id"},
				"properties": map[string]any{"method_id": map[string]any{"const": method.MethodID}},
			}
		}
		advertisements = append(advertisements, localroom.MethodAdvertisement{
			MethodID: method.MethodID, ContractVersion: 1, DisplayLabel: method.DisplayLabel, MaximumArgumentsBytes: 2,
			ArgumentsSchema: map[string]any{"type": "object", "additionalProperties": false},
			ResultSchema:    resultSchema,
			SuccessBoundary: method.SuccessBoundary,
		})
	}
	return advertisements, index, nil
}
