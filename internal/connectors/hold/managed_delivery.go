package hold

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/identity"
)

const managedPollInterval = 250 * time.Millisecond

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

type managedWakeStore interface {
	NextMailboxWake(context.Context) (connectorchat.MailboxWake, error)
	IsCurrentSession(uint64) bool
	UpdateStatus(context.Context, localroom.AgentStatus) error
}

// managedWakePump passes mailbox wake-ups to the harness, one native call at
// a time. A wake-up carries no content, so it is never repeated: an accepted
// or uncertain call ends it, and the next server trigger wakes again.
type managedWakePump struct {
	store          managedWakeStore
	stream         *managedStream
	methods        map[string]ManagedMethod // Trusted native action, never a sender selector.
	displayName    string
	mu             sync.Mutex
	activity       string
	changed        chan struct{}                            // closed and replaced on every activity change
	lastPolicyHint *connectorchat.PresentedRoomInstructions // one attempted tuple
}

func newManagedWakePump(store managedWakeStore, stream *managedStream, methods map[string]ManagedMethod, displayName, activity string) *managedWakePump {
	return &managedWakePump{store: store, stream: stream, methods: methods, displayName: displayName, activity: activity, changed: make(chan struct{})}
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
	if pump.activity != frame.Status {
		pump.activity = frame.Status
		close(pump.changed)
		pump.changed = make(chan struct{})
	}
	pump.mu.Unlock()
	return nil
}

func (pump *managedWakePump) run(ctx context.Context) {
	// The pump is background work: it never starts the server.
	ctx = connectorchat.Passive(ctx)
	ctx, cancel := context.WithCancel(ctx)
	var readers sync.WaitGroup
	wakes := make(chan connectorchat.MailboxWake)
	readers.Add(1)
	go func() {
		defer readers.Done()
		defer close(wakes)
		for {
			wake, err := pump.store.NextMailboxWake(ctx)
			if err != nil {
				return
			}
			select {
			case wakes <- wake:
			case <-ctx.Done():
				return
			}
		}
	}()
	var policies <-chan *connectorchat.PresentedRoomInstructions
	if source, ok := pump.store.(holdPolicyWakeSource); ok {
		changes := make(chan *connectorchat.PresentedRoomInstructions)
		policies = changes
		readers.Add(1)
		go func() {
			defer readers.Done()
			defer close(changes)
			for {
				shown, err := source.WaitRoomInstructionsChange(ctx)
				if err != nil {
					return
				}
				select {
				case changes <- shown:
				case <-ctx.Done():
					return
				}
			}
		}()
	}
	defer func() { cancel(); readers.Wait() }()
	for {
		select {
		case <-ctx.Done():
			return
		case wake, ok := <-wakes:
			if !ok {
				return
			}
			pump.submit(ctx, wake)
		case shown, ok := <-policies:
			if !ok {
				policies = nil
				continue
			}
			if source, ok := pump.store.(holdPolicyWakeSource); ok {
				pump.submitPolicy(ctx, source, shown)
			}
		}
	}
}

// submit passes one wake-up through the routes the current activity allows,
// waiting for an activity change while none does or every route refused. A
// wake-up for an earlier session is dropped: the new session's registration
// wakes again.
func (pump *managedWakePump) submit(ctx context.Context, wake connectorchat.MailboxWake) {
	text := connectorchat.FormatMailboxSummary(wake.MailboxSummary)
	for {
		if err := pump.stream.waitSettled(ctx); err != nil || !pump.store.IsCurrentSession(wake.Generation) {
			return
		}
		pump.mu.Lock()
		activity, changed := pump.activity, pump.changed
		pump.mu.Unlock()
		for _, method := range pump.routes(wake.Kind, activity) {
			inputID, err := identity.Generate("inp")
			if err != nil {
				return
			}
			response, err := pump.stream.execute(ctx, inputID, text, method.MethodID)
			if err != nil || response.InputID != inputID || response.Outcome != "failed" {
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		}
	}
}

// routes lists the native methods for a wake-up in preference order: a
// priority wake-up steers a busy agent, an idle agent starts a turn, and the
// queue is the fallback.
func (pump *managedWakePump) routes(kind, activity string) []ManagedMethod {
	actions := []string{}
	if kind == "priority" && activity == "busy" {
		actions = append(actions, "steer")
	}
	if activity == "idle" {
		actions = append(actions, "start")
	}
	actions = append(actions, "queue")
	var routes []ManagedMethod
	for _, action := range actions {
		if method, ok := pump.methods[action]; ok {
			routes = append(routes, method)
		}
	}
	return routes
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
