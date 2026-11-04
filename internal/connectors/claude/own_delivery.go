package claude

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

const ownDeliveryCapacity = 327680

type ownSubmission struct {
	header   string
	accepted chan struct{}
}

// The room actor owns the durable batch and retry policy. This port owns
// only one native hand-over and the corresponding root-session hook.
type ownDeliveryPort struct {
	subject        string
	route          string
	routeID        string
	handOver       func(context.Context, connectorchat.Prompt) error
	receiptTimeout time.Duration
	mu             sync.Mutex
	busy           bool
	pending        *ownSubmission
	// The headers of every hand-over of the batch in flight, and whether any of
	// them reached the conversation (R-9). lookedUp marks the next Submit as a
	// replay of the same batch rather than a new one.
	lineage  []string
	landed   bool
	lookedUp bool
	// changed is closed and replaced whenever the session's busy state changes.
	changed chan struct{}
}

func newOwnDeliveryPort(subject, route string, handOver func(context.Context, connectorchat.Prompt) error) *ownDeliveryPort {
	return &ownDeliveryPort{routeID: localroom.NewRouteID("claude-" + route), subject: subject, route: route, handOver: handOver, receiptTimeout: 60 * time.Second, busy: true, changed: make(chan struct{})}
}

func (p *ownDeliveryPort) RouteID() string                           { return p.routeID }
func (*ownDeliveryPort) Name() string                                { return "Claude Code" }
func (*ownDeliveryPort) ReplayMode() localroom.ReplayMode            { return localroom.ReplayNewID }
func (*ownDeliveryPort) Capacity() int64                             { return ownDeliveryCapacity }
func (*ownDeliveryPort) EncodedSize(prompt connectorchat.Prompt) int { return len(prompt.Text) }
func (p *ownDeliveryPort) State() localroom.DeliveryAppState {
	p.mu.Lock()
	defer p.mu.Unlock()
	// tmux owns a native queue; only the socket injects at a tool boundary.
	return localroom.DeliveryAppState{Busy: p.route == "socket" && p.busy, CanSteer: p.route == "socket"}
}

func (p *ownDeliveryPort) Submit(parent context.Context, prompt connectorchat.Prompt, _ bool) localroom.DeliveryResult {
	if err := parent.Err(); err != nil {
		return localroom.DeliveryResult{Outcome: localroom.DeliveryRefused, Err: err}
	}
	header, _, _ := strings.Cut(prompt.Text, "\n")
	pending := &ownSubmission{header: header, accepted: make(chan struct{}, 1)}
	p.mu.Lock()
	if !p.lookedUp {
		p.lineage, p.landed = nil, false
	}
	p.lookedUp = false
	p.lineage = append(p.lineage, header)
	p.pending = pending
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		if p.pending == pending {
			p.pending = nil
		}
		p.mu.Unlock()
	}()
	handCtx, cancel := context.WithTimeout(parent, p.receiptTimeout)
	err := p.handOver(handCtx, prompt)
	cancel()
	if err != nil {
		outcome := localroom.DeliveryUncertain
		var driver *DriverError
		if errors.As(err, &driver) && driver.DefiniteNoEffect {
			outcome = localroom.DeliveryRefused
			if p.route == "tmux" {
				err = driver.Cause
			}
		}
		return localroom.DeliveryResult{Outcome: outcome, Err: err}
	}
	return p.awaitReceipt(parent, pending)
}

// awaitReceipt waits for the hook that shows the app took the prompt. Only
// time while the session reports idle counts against receiptTimeout; a busy
// session holds a pasted prompt in its input queue (R-9).
func (p *ownDeliveryPort) awaitReceipt(ctx context.Context, pending *ownSubmission) localroom.DeliveryResult {
	remaining := p.receiptTimeout
	for {
		p.mu.Lock()
		busy, changed := p.busy, p.changed
		p.mu.Unlock()
		var expired <-chan time.Time
		started := time.Now()
		var timer *time.Timer
		if !busy {
			timer = time.NewTimer(remaining)
			expired = timer.C
		}
		select {
		case <-pending.accepted:
			if timer != nil {
				timer.Stop()
			}
			return localroom.DeliveryResult{Outcome: localroom.DeliveryAccepted}
		case <-ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			return localroom.DeliveryResult{Outcome: localroom.DeliveryUncertain}
		case <-expired:
			return localroom.DeliveryResult{Outcome: localroom.DeliveryUncertain}
		case <-changed:
			if timer != nil {
				timer.Stop()
				remaining -= time.Since(started)
			}
		}
	}
}

// Lookup answers accepted when a hook showed a prompt of this batch, also
// after the wait for that hand-over ended.
func (p *ownDeliveryPort) Lookup(context.Context, connectorchat.LandingBatch) localroom.DeliveryResult {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.landed {
		p.lineage, p.landed, p.lookedUp = nil, false, false
		return localroom.DeliveryResult{Outcome: localroom.DeliveryAccepted}
	}
	p.lookedUp = true
	return localroom.DeliveryResult{Outcome: localroom.DeliveryUncertain}
}

func (p *ownDeliveryPort) observe(input sessionEventInput) {
	if input.NativeSubject != p.subject || input.AgentID != "" {
		return
	}
	status, err := claudeEventStatus(input.Event, input.Error)
	if err != nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if busy := status.Status != "idle"; busy != p.busy {
		p.busy = busy
		close(p.changed)
		p.changed = make(chan struct{})
	}
	if input.Event != "user_prompt_submit" || input.Prompt == nil {
		return
	}
	// The prompt carries the header, which may sit mid-line: Claude Code joins
	// queued pastes without a newline (R-9).
	for _, header := range p.lineage {
		if !strings.Contains(*input.Prompt, header) {
			continue
		}
		p.landed = true
		// Any hand-over of the batch counts, also while a later one waits.
		if p.pending != nil {
			select {
			case p.pending.accepted <- struct{}{}:
			default:
			}
		}
	}
}

var _ localroom.DeliveryPort = (*ownDeliveryPort)(nil)

// The room owns its actor. This worker only drains it on retirement so a
// later attachment cannot overlap a native call still returning from Close.
func (connector *Connector) startOwnDelivery(room Room) error {
	if connector.ownPort == nil {
		return nil
	}
	connector.mu.Lock()
	defer connector.mu.Unlock()
	if connector.closed || connector.stale || connector.room != room {
		return errors.New("Teamup room was detached before native delivery started")
	}
	if connector.deliver != nil {
		return nil
	}
	if connector.pumpDone != nil {
		select {
		case <-connector.pumpDone:
		default:
			return errors.New("the previous Teamup delivery is still stopping; try again shortly")
		}
	}
	starter, ok := room.(interface {
		StartDelivery(localroom.DeliveryPort) error
	})
	if !ok {
		return errors.New("Claude room cannot receive mail")
	}
	if err := starter.StartDelivery(connector.ownPort); err != nil {
		return err
	}
	deliveryCtx, cancel := context.WithCancel(connector.ctx)
	connector.deliver = cancel
	done := make(chan struct{})
	connector.pumpDone = done
	connector.deliverWG.Add(1)
	go func() {
		defer connector.deliverWG.Done()
		defer close(done)
		<-deliveryCtx.Done()
		_ = room.Close(context.Background())
	}()
	return nil
}
