package antigravity

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

// The measured capacities are based on a native probe. The transcript kept 191 985 bytes
// of a 256 KiB paste, and a Stop `reason` was recorded intact up to 48 961.
const (
	tmuxCapacity  = 191984
	hooksCapacity = 48960
	// acceptanceWait is how long a hand-over may wait for the hook that shows
	// Antigravity took it.
	acceptanceWait = 60 * time.Second
)

type routeKind string

const (
	routeTmux  routeKind = "tmux"
	routeHooks routeKind = "hooks"
)

// timerFunc makes a one-shot timer; tests substitute a fake clock.
type timerFunc func(time.Duration) (<-chan time.Time, func() bool)

func realTimer(d time.Duration) (<-chan time.Time, func() bool) {
	timer := time.NewTimer(d)
	return timer.C, timer.Stop
}

type offerState int

const (
	offerOffered offerState = iota
	offerTakenByPre
	offerTakenByStop
)

// offer is the hooks route's one prompt.
type offer struct {
	text    string
	batchID string
	urgent  bool
	state   offerState
	gen     int
	stop    func() bool
	// takeDone ends the acceptance timer's goroutine when the offer is
	// accepted, cleared or taken again.
	takeDone chan struct{}
	result   chan localroom.DeliveryResult
}

type submission struct {
	accepted chan struct{}
}

// port is the delivery port of both routes. The room's actor owns the
// durable batch and its retries; the port owns one native hand-over.
type port struct {
	route    routeKind
	routeID  string
	handOver func(context.Context, connectorchat.Prompt) error
	wait     time.Duration
	newTimer timerFunc
	// notice runs at the first hooks hand-over of the process.
	notice func()
	// publish sends an observed activity to the room; it runs outside mu, in
	// order, on its own goroutine, so a slow room never delays a hook answer.
	publish func(localroom.AgentStatus)
	trace   func(string)

	outMu      sync.Mutex
	outQueue   []outbound
	outRunning bool
	onEnqueue  func() // test seam: runs as an item is queued

	mu       sync.Mutex
	busy     bool
	status   string
	observed time.Time
	hasObs   bool
	tracing  bool
	changed  chan struct{}
	lineage  []string
	landed   bool
	lookedUp bool
	pending  *submission
	offer    *offer
}

func newPort(route routeKind, handOver func(context.Context, connectorchat.Prompt) error) *port {
	return &port{
		route: route, routeID: localroom.NewRouteID("antigravity-" + string(route)), handOver: handOver,
		wait: acceptanceWait, newTimer: realTimer, busy: true, changed: make(chan struct{}),
	}
}

func (p *port) RouteID() string                           { return p.routeID }
func (*port) Name() string                                { return "Antigravity" }
func (*port) ReplayMode() localroom.ReplayMode            { return localroom.ReplayNewID }
func (*port) EncodedSize(prompt connectorchat.Prompt) int { return len(prompt.Text) }
func (*port) State() localroom.DeliveryAppState           { return localroom.DeliveryAppState{} }
func (p *port) Capacity() int64 {
	if p.route == routeHooks {
		return hooksCapacity
	}
	return tmuxCapacity
}

func promptBatchID(prompt connectorchat.Prompt) string {
	if prompt.BatchID != "" {
		return prompt.BatchID
	}
	header, _, _ := strings.Cut(prompt.Text, "\n")
	if match := batchHeaderPattern.FindStringSubmatch(header); match != nil {
		return match[1]
	}
	return ""
}

// beginLocked starts or continues the batch's lineage of hand-over IDs.
func (p *port) beginLocked(id string) {
	if !p.lookedUp {
		p.lineage, p.landed = nil, false
	}
	p.lookedUp = false
	p.lineage = append(p.lineage, id)
}

func (p *port) inLineageLocked(ids []string) bool {
	for _, id := range ids {
		for _, known := range p.lineage {
			if id == known {
				return true
			}
		}
	}
	return false
}

func (p *port) Submit(parent context.Context, prompt connectorchat.Prompt, urgent bool) localroom.DeliveryResult {
	if err := parent.Err(); err != nil {
		return localroom.DeliveryResult{Outcome: localroom.DeliveryRefused, Err: err}
	}
	id := promptBatchID(prompt)
	if id == "" || prompt.Text == "" || strings.IndexByte(prompt.Text, 0) >= 0 {
		return localroom.DeliveryResult{Outcome: localroom.DeliveryRefused, Err: errors.New("invalid Teamup batch prompt")}
	}
	if p.route == routeHooks {
		return p.submitOffer(parent, prompt, id, urgent)
	}
	return p.submitTmux(parent, prompt, id)
}

func (p *port) submitTmux(parent context.Context, prompt connectorchat.Prompt, id string) localroom.DeliveryResult {
	pending := &submission{accepted: make(chan struct{}, 1)}
	p.mu.Lock()
	p.beginLocked(id)
	p.pending = pending
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		if p.pending == pending {
			p.pending = nil
		}
		p.mu.Unlock()
	}()
	handCtx, cancel := context.WithTimeout(parent, p.wait)
	err := p.handOver(handCtx, prompt)
	cancel()
	if err != nil {
		outcome := localroom.DeliveryUncertain
		var failure *tmuxError
		if errors.As(err, &failure) && failure.definite {
			outcome = localroom.DeliveryRefused
		}
		return localroom.DeliveryResult{Outcome: outcome, Err: err}
	}
	return p.awaitReceipt(parent, pending)
}

// awaitReceipt waits for the hook that shows Antigravity took the prompt. Only
// time while the conversation is idle counts; a busy one holds a
// pasted prompt in its own queue.
func (p *port) awaitReceipt(ctx context.Context, pending *submission) localroom.DeliveryResult {
	remaining := p.wait
	for {
		p.mu.Lock()
		counting, changed := p.status == "idle", p.changed
		p.mu.Unlock()
		var expired <-chan time.Time
		var stop func() bool
		started := time.Now()
		if counting {
			expired, stop = p.newTimer(remaining)
		}
		release := func() {
			if stop != nil {
				stop()
			}
		}
		select {
		case <-pending.accepted:
			release()
			return localroom.DeliveryResult{Outcome: localroom.DeliveryAccepted}
		case <-ctx.Done():
			release()
			return localroom.DeliveryResult{Outcome: localroom.DeliveryUncertain}
		case <-expired:
			return localroom.DeliveryResult{Outcome: localroom.DeliveryUncertain}
		case <-changed:
			release()
			if counting {
				remaining -= time.Since(started)
				if remaining < 0 {
					remaining = 0
				}
			}
		}
	}
}

func (p *port) submitOffer(parent context.Context, prompt connectorchat.Prompt, id string, urgent bool) localroom.DeliveryResult {
	current := &offer{text: prompt.Text, batchID: id, urgent: urgent, result: make(chan localroom.DeliveryResult, 1)}
	p.mu.Lock()
	// Pair this check with Withdraw under the offer lock so a saved read
	// can prevent publication even when it arrived before Submit ran.
	if reads, ok := parent.(interface{ ReadBeforeOffer() bool }); ok && reads.ReadBeforeOffer() {
		p.mu.Unlock()
		return localroom.DeliveryResult{Outcome: localroom.DeliveryRefused, Err: localroom.ErrWithdrawn}
	}
	p.beginLocked(id)
	p.offer = current
	notice := p.notice
	p.mu.Unlock()
	if notice != nil {
		notice()
	}
	select {
	case result := <-current.result:
		return result
	case <-parent.Done():
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	select {
	case result := <-current.result:
		return result
	default:
	}
	taken := current.state != offerOffered
	p.clearOfferLocked(current)
	if taken {
		return localroom.DeliveryResult{Outcome: localroom.DeliveryUncertain}
	}
	return localroom.DeliveryResult{Outcome: localroom.DeliveryRefused, Err: parent.Err()}
}

func (p *port) Withdraw(batchID string) bool {
	if p.route != routeHooks {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	o := p.offer
	if o == nil || o.batchID != batchID || o.state != offerOffered {
		return false
	}
	p.clearOfferLocked(o)
	o.result <- localroom.DeliveryResult{Outcome: localroom.DeliveryRefused, Err: localroom.ErrWithdrawn}
	return true
}

func (p *port) clearOfferLocked(o *offer) {
	if o.stop != nil {
		o.stop()
		o.stop = nil
	}
	if o.takeDone != nil {
		close(o.takeDone)
		o.takeDone = nil
	}
	o.gen++
	if p.offer == o {
		p.offer = nil
	}
}

func (p *port) finishLocked(o *offer, outcome localroom.DeliveryOutcome) {
	if outcome == localroom.DeliveryAccepted {
		p.landed = true
	}
	p.clearOfferLocked(o)
	select {
	case o.result <- localroom.DeliveryResult{Outcome: outcome}:
	default:
	}
}

// takeLocked marks the offer taken and starts its 60 s acceptance timer.
func (p *port) takeLocked(o *offer, state offerState) {
	if o.stop != nil {
		o.stop()
	}
	if o.takeDone != nil {
		close(o.takeDone)
	}
	o.state = state
	o.gen++
	generation := o.gen
	channel, stop := p.newTimer(p.wait)
	o.stop = stop
	done := make(chan struct{})
	o.takeDone = done
	go func() {
		select {
		case <-channel:
		case <-done:
			return
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.offer == o && o.gen == generation && o.state != offerOffered {
			p.finishLocked(o, localroom.DeliveryUncertain)
		}
	}()
}

// Lookup answers accepted when an accepting request for any hand-over of the
// batch arrived in this process.
func (p *port) Lookup(context.Context, connectorchat.LandingBatch) localroom.DeliveryResult {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.landed {
		p.lineage, p.landed, p.lookedUp = nil, false, false
		return localroom.DeliveryResult{Outcome: localroom.DeliveryAccepted}
	}
	p.lookedUp = true
	return localroom.DeliveryResult{Outcome: localroom.DeliveryUncertain}
}

type outbound struct {
	status localroom.AgentStatus
	trace  string
}

// maxOutbound bounds the queue behind a stuck room; the oldest entries go
// first, since only the newest observation matters.
const maxOutbound = 32

func (p *port) enqueue(item outbound, publish func(localroom.AgentStatus), trace func(string)) {
	if p.onEnqueue != nil {
		p.onEnqueue()
	}
	p.outMu.Lock()
	p.outQueue = append(p.outQueue, item)
	if len(p.outQueue) > maxOutbound {
		p.outQueue = p.outQueue[len(p.outQueue)-maxOutbound:]
	}
	if p.outRunning {
		p.outMu.Unlock()
		return
	}
	p.outRunning = true
	p.outMu.Unlock()
	go func() {
		for {
			p.outMu.Lock()
			if len(p.outQueue) == 0 {
				p.outRunning = false
				p.outMu.Unlock()
				return
			}
			next := p.outQueue[0]
			p.outQueue = p.outQueue[1:]
			p.outMu.Unlock()
			if trace != nil && next.trace != "" {
				trace(next.trace)
			}
			if publish != nil {
				publish(next.status)
			}
		}
	}()
}

// HandleHook takes one hook request of the active conversation and returns
// the answer's `print` value.
func (p *port) HandleHook(request HookRequest) string {
	p.mu.Lock()
	answer, item, publish, trace, ok := p.handleLocked(request)
	if ok {
		// Enqueued before the unlock so the queue keeps the order the
		// observations were applied in; enqueue never blocks.
		p.enqueue(item, publish, trace)
	}
	p.mu.Unlock()
	return answer
}

func (p *port) handleLocked(request HookRequest) (answer string, item outbound, publish func(localroom.AgentStatus), trace func(string), ok bool) {
	answer = emptyHookAnswer
	continued := false
	switch p.route {
	case routeTmux:
		if (request.Event == "SessionStart" || request.Event == "PreInvocation") && p.inLineageLocked(request.BatchIDs) {
			p.landed = true
			if p.pending != nil {
				select {
				case p.pending.accepted <- struct{}{}:
				default:
				}
			}
		}
	case routeHooks:
		answer, continued = p.hooksStepLocked(request)
		if p.inLineageLocked(request.BatchIDs) {
			p.landed = true
		}
	}
	item, ok = p.observeLocked(request, continued)
	return answer, item, p.publish, p.trace, ok
}

func (p *port) hooksStepLocked(request HookRequest) (string, bool) {
	o := p.offer
	if o == nil {
		return emptyHookAnswer, false
	}
	idle := request.FullyIdle != nil && *request.FullyIdle
	hasID := false
	for _, id := range request.BatchIDs {
		hasID = hasID || id == o.batchID
	}
	switch o.state {
	case offerTakenByPre:
		if hasID {
			p.finishLocked(o, localroom.DeliveryAccepted)
		}
		return emptyHookAnswer, false
	case offerTakenByStop:
		if request.Event == "PreInvocation" {
			p.finishLocked(o, localroom.DeliveryAccepted)
			return emptyHookAnswer, false
		}
		if !(request.Event == "Stop" && idle) {
			return emptyHookAnswer, false
		}
	}
	switch {
	case request.Event == "PreInvocation" && o.urgent && o.state == offerOffered:
		p.takeLocked(o, offerTakenByPre)
		return encodeAnswer(map[string]any{"injectSteps": []any{map[string]any{"userMessage": o.text}}}), false
	case request.Event == "Stop" && idle:
		p.takeLocked(o, offerTakenByStop)
		return encodeAnswer(map[string]any{"decision": "continue", "reason": o.text}), true
	}
	return emptyHookAnswer, false
}

func encodeAnswer(value any) string {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return emptyHookAnswer
	}
	return strings.TrimRight(out.String(), "\n")
}

// observeLocked keeps the newest observation.
func (p *port) observeLocked(request HookRequest, continued bool) (outbound, bool) {
	observed, err := time.Parse(time.RFC3339Nano, request.ObservedAt)
	if err != nil || (p.hasObs && observed.Before(p.observed)) {
		return outbound{}, false
	}
	status := "busy"
	if request.Event == "Stop" && !continued && request.FullyIdle != nil && *request.FullyIdle {
		status = "idle"
	}
	previous := p.status
	p.observed, p.hasObs = observed, true
	p.status, p.busy = status, status != "idle"
	at := observed.UTC()
	item := outbound{status: localroom.AgentStatus{Status: status, ObservedAt: &at}}
	if p.tracing && status != previous {
		item.trace = "activity " + status + " from live " + request.Event + " at " + at.Format(time.RFC3339Nano)
	}
	close(p.changed)
	p.changed = make(chan struct{})
	return item, true
}

// startTracing writes the activity line a delivery start shows.
func (p *port) startTracing() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.tracing {
		return
	}
	p.tracing = true
	if p.trace != nil && p.status == "" {
		p.trace("activity unknown at start")
	}
}

var _ localroom.DeliveryPort = (*port)(nil)
var _ localroom.Withdrawer = (*port)(nil)
