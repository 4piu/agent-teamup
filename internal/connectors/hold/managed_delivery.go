package hold

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/identity"
)

const managedPollInterval = 250 * time.Millisecond

// Only failures before encode is called prove this attempt wrote nothing.
var errNativeNotWritten = errors.New("native input was not written")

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
	ResultEnvelope  *resultEnvelope             `json:"result_envelope,omitempty"`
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
	return stream.executeReserved(ctx, inputID, text, methodID, 0)
}
func (stream *managedStream) executeReserved(ctx context.Context, inputID, text, methodID string, reserved uint64) (managedFrame, error) {
	if err := ctx.Err(); err != nil {
		return managedFrame{}, fmt.Errorf("%w: %w", errNativeNotWritten, err)
	}
	stream.mu.Lock()
	if err := ctx.Err(); err != nil {
		stream.mu.Unlock()
		return managedFrame{}, fmt.Errorf("%w: %w", errNativeNotWritten, err)
	}
	if reserved != 0 && stream.nextID+1 != reserved {
		stream.mu.Unlock()
		return managedFrame{}, fmt.Errorf("%w: native request identity changed before handover", errNativeNotWritten)
	}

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

// waitSettled waits until no retained native call is outstanding: across
// attachments, one call at a time.
func (stream *managedStream) waitSettled(ctx context.Context) error {
	ticker := time.NewTicker(managedPollInterval)
	defer ticker.Stop()
	for stream.busy() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
	return nil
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

// validNativeReceipt accepts exactly the receipt shapes a method's response
// kind defines; an unknown kind accepts either success shape.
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

// managedWakeStore is the shared room/actor boundary. Hold no longer reads
// mailbox wakes or owns a delivery decision loop.
type managedWakeStore interface {
	connectorchat.OwnMemberReader
	StartDelivery(localroom.DeliveryPort) error
	DeliveryChanged()
	IsCurrentSession(uint64) bool
	UpdateStatus(context.Context, localroom.AgentStatus) error
}

type managedWakePump struct {
	store                      managedWakeStore
	stream                     *managedStream
	methods                    map[string]ManagedMethod
	displayName                string
	mu                         sync.Mutex
	activity                   string
	plannedBatch, plannedInput string
	plannedNumber              uint64
	plannedMethod              ManagedMethod
	routeID                    string
}

func newManagedWakePump(store managedWakeStore, stream *managedStream, methods map[string]ManagedMethod, displayName, activity string) *managedWakePump {
	return &managedWakePump{routeID: localroom.NewRouteID("managed-wake"), store: store, stream: stream, methods: methods, displayName: displayName, activity: activity}
}
func (pump *managedWakePump) observeStatus(ctx context.Context, frame managedFrame) error {
	status := localroom.AgentStatus{Status: frame.Status, ObservedAt: frame.ObservedAt}
	if frame.Code != "" || frame.Summary != "" {
		status.Reason = &connectorchat.Reason{Code: frame.Code, Summary: frame.Summary}
	}
	if err := pump.store.UpdateStatus(ctx, status); err != nil {
		return err
	}
	pump.mu.Lock()
	pump.activity = frame.Status
	pump.mu.Unlock()
	pump.store.DeliveryChanged()
	return nil
}
func (pump *managedWakePump) start() bool {
	if err := pump.store.StartDelivery(pump); err != nil {
		fmt.Fprintln(os.Stderr, "Teamup delivery:", err)
		return false
	}
	return true
}
func (pump *managedWakePump) run(ctx context.Context) {
	if !pump.start() {
		return
	}
	<-ctx.Done()
}

// managedLandCapacity is the managed link's frame limit, the largest request
// the worker-side hold can pass on.
const managedLandCapacity = 524288

func (pump *managedWakePump) Name() string                     { return pump.displayName }
func (pump *managedWakePump) RouteID() string                  { return pump.routeID }
func (pump *managedWakePump) ReplayMode() localroom.ReplayMode { return localroom.ReplayNewID }
func (pump *managedWakePump) Capacity() int64                  { return managedLandCapacity }
func (pump *managedWakePump) State() localroom.DeliveryAppState {
	pump.mu.Lock()
	defer pump.mu.Unlock()
	steer, ok := pump.methods["steer"]
	return localroom.DeliveryAppState{Busy: pump.activity != "idle", CanSteer: pump.activity == "busy" && ok && steer.ResponseKind == "terminal_prompt"}
}
func (pump *managedWakePump) methodLocked() (ManagedMethod, error) {
	if pump.activity == "busy" {
		if m, ok := pump.methods["steer"]; ok && m.ResponseKind == "terminal_prompt" {
			return m, nil
		}
	}
	if pump.activity == "idle" {
		if m, ok := pump.methods["start"]; ok {
			return m, nil
		}
	}
	if m, ok := pump.methods["queue"]; ok {
		return m, nil
	}
	return ManagedMethod{}, errors.New("no native method for the current app state")
}
func (pump *managedWakePump) reserve(prompt connectorchat.Prompt) (managedFrame, error) {
	pump.mu.Lock()
	defer pump.mu.Unlock()
	if pump.plannedBatch != prompt.BatchID {
		method, err := pump.methodLocked()
		if err != nil {
			return managedFrame{}, err
		}
		input, err := identity.Generate("inp")
		if err != nil {
			return managedFrame{}, err
		}
		pump.stream.mu.Lock()
		number := pump.stream.nextID + 1
		pump.stream.mu.Unlock()
		pump.plannedBatch = prompt.BatchID
		pump.plannedInput = input
		pump.plannedNumber = number
		pump.plannedMethod = method
	}
	return managedFrame{Kind: "delivery_request", ID: pump.plannedNumber, Method: pump.plannedMethod.MethodID, InputID: pump.plannedInput, Text: prompt.Text}, nil
}
func (pump *managedWakePump) EncodedSize(prompt connectorchat.Prompt) int {
	frame, err := pump.reserve(prompt)
	if err != nil {
		return -1
	}
	var body bytes.Buffer
	encoder := json.NewEncoder(&body)
	encoder.SetEscapeHTML(false)
	if encoder.Encode(frame) != nil {
		return -1
	}
	return body.Len()
}
func (pump *managedWakePump) Submit(ctx context.Context, prompt connectorchat.Prompt, urgent bool) localroom.DeliveryResult {
	if err := pump.stream.waitSettled(ctx); err != nil {
		return localroom.DeliveryResult{Outcome: localroom.DeliveryRefused, Err: err}
	}
	if connectorchat.MailPaused(pump.store) {
		return localroom.DeliveryResult{Outcome: localroom.DeliveryRefused, Err: errors.New("mail is paused")}
	}
	frame, err := pump.reserve(prompt)
	if err != nil {
		return localroom.DeliveryResult{Outcome: localroom.DeliveryRefused, Err: err}
	}
	pump.mu.Lock()
	method, currentErr := pump.methodLocked()
	planned := pump.plannedMethod
	pump.mu.Unlock()
	if currentErr != nil || method.MethodID != planned.MethodID {
		return localroom.DeliveryResult{Outcome: localroom.DeliveryRefused, Err: errors.New("native state changed before handover")}
	}
	if state := pump.State(); state.Busy && (!urgent || !state.CanSteer) {
		return localroom.DeliveryResult{Outcome: localroom.DeliveryRefused, Err: errors.New("native turn is busy")}
	}
	response, err := pump.stream.executeReserved(ctx, frame.InputID, frame.Text, frame.Method, frame.ID)
	if errors.Is(err, errNativeNotWritten) {
		return localroom.DeliveryResult{Outcome: localroom.DeliveryRefused, Err: err}
	}
	if err != nil || response.InputID != frame.InputID || !validNativeReceipt(response, planned.ResponseKind) {
		return localroom.DeliveryResult{Outcome: localroom.DeliveryUncertain, Err: err}
	}
	switch response.Outcome {
	case "succeeded":
		return localroom.DeliveryResult{Outcome: localroom.DeliveryAccepted}
	case "failed":
		return localroom.DeliveryResult{Outcome: localroom.DeliveryRefused, Err: fmt.Errorf("%s: %s", response.Code, response.Summary)}
	default:
		return localroom.DeliveryResult{Outcome: localroom.DeliveryUncertain, Err: fmt.Errorf("%s: %s", response.Code, response.Summary)}
	}
}
func (pump *managedWakePump) Lookup(context.Context, connectorchat.LandingBatch) localroom.DeliveryResult {
	// This shared frame protocol supplies no native history query. The actor
	// follows the frozen uncertain-handover path; app-specific checks are ports.
	return localroom.DeliveryResult{Outcome: localroom.DeliveryUncertain}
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
