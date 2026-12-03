package copilot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

const ownDeliveryCapacity = 196608

type landPayload struct {
	// Lifetime of this local write request; never serialized on the wire.
	ctx     context.Context
	BatchID string `json:"batch_id"`
	Prompt  string `json:"prompt"`
}
type landResult struct {
	BatchID string  `json:"batch_id"`
	Outcome string  `json:"outcome"`
	Reason  *string `json:"reason,omitempty"`
}
type ownSubmission struct {
	batchID string
	result  chan localroom.DeliveryResult
}

// The shared actor owns batches, pause, retry timing and replay identity.
// This port owns only a bridge hand-over and its matching native receipt.
type ownDeliveryPort struct {
	send           func(landPayload) error
	routeID        string
	receiptTimeout time.Duration
	mu             sync.Mutex
	pending        *ownSubmission
	busyForResume  func() bool
}

func newOwnDeliveryPort(send func(landPayload) error) *ownDeliveryPort {
	return &ownDeliveryPort{routeID: localroom.NewRouteID("copilot-bridge"), send: send, receiptTimeout: 35 * time.Second}
}
func (p *ownDeliveryPort) RouteID() string                      { return p.routeID }
func (*ownDeliveryPort) Name() string                           { return "Copilot" }
func (*ownDeliveryPort) ReplayMode() localroom.ReplayMode       { return localroom.ReplayNewID }
func (*ownDeliveryPort) Capacity() int64                        { return ownDeliveryCapacity }
func (*ownDeliveryPort) EncodedSize(p connectorchat.Prompt) int { return len(p.Text) }
func (p *ownDeliveryPort) ResumeBusy() bool                     { return p.busyForResume == nil || p.busyForResume() }
func (*ownDeliveryPort) State() localroom.DeliveryAppState      { return localroom.DeliveryAppState{} }
func (*ownDeliveryPort) Lookup(context.Context, connectorchat.LandingBatch) localroom.DeliveryResult {
	return localroom.DeliveryResult{Outcome: localroom.DeliveryUncertain}
}
func (p *ownDeliveryPort) Submit(parent context.Context, prompt connectorchat.Prompt, _ bool) localroom.DeliveryResult {
	if prompt.Resume && p.ResumeBusy() {
		return localroom.DeliveryResult{Outcome: localroom.DeliveryNotTaken}
	}
	uncertain := localroom.DeliveryResult{Outcome: localroom.DeliveryUncertain}
	if parent.Err() != nil || p.send == nil {
		return uncertain
	}
	ctx, cancel := context.WithTimeout(parent, p.receiptTimeout)
	defer cancel()
	pending := &ownSubmission{batchID: prompt.BatchID, result: make(chan localroom.DeliveryResult, 1)}
	p.mu.Lock()
	p.pending = pending
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		if p.pending == pending {
			p.pending = nil
		}
		p.mu.Unlock()
	}()
	if err := p.send(landPayload{ctx: ctx, BatchID: prompt.BatchID, Prompt: prompt.Text}); err != nil {
		return uncertain
	}
	select {
	case result := <-pending.result:
		return result
	case <-ctx.Done():
		return uncertain
	}
}
func (p *ownDeliveryPort) observe(result landResult) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pending == nil || p.pending.batchID != result.BatchID {
		return
	}
	value := localroom.DeliveryResult{Outcome: localroom.DeliveryAccepted}
	if result.Outcome == "refused" {
		value.Outcome = localroom.DeliveryRefused
		value.Err = fmt.Errorf("Copilot didn't accept the mail: %s.", *result.Reason)
	}
	select {
	case p.pending.result <- value:
	default:
	}
}
func decodeLandResult(raw json.RawMessage) (landResult, error) {
	var result landResult
	if err := DecodePayload(raw, &result); err != nil {
		return result, err
	}
	if err := result.validate(); err != nil {
		return result, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return result, err
	}
	want := 2
	if result.Outcome == "refused" {
		want = 3
	}
	if len(fields) != want {
		return result, errors.New("invalid Copilot mail.land_result fields")
	}
	return result, nil
}

func (result landResult) validate() error {
	if result.BatchID == "" || (result.Outcome != "accepted" && result.Outcome != "refused") ||
		(result.Outcome == "accepted" && result.Reason != nil) ||
		(result.Outcome == "refused" && (result.Reason == nil || len(*result.Reason) > 512)) {
		return errors.New("invalid Copilot mail.land_result")
	}
	return nil
}

var _ localroom.DeliveryPort = (*ownDeliveryPort)(nil)
