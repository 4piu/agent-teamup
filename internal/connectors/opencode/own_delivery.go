package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/identity"
)

const landResultTimeout = 35 * time.Second

type mailLandEvent struct {
	BatchID  string `json:"batch_id"`
	Prompt   string `json:"prompt"`
	Delivery string `json:"delivery"`
	Resume   bool   `json:"resume,omitempty"`
}

func landFrame(land mailLandEvent) bridgeFrame {
	payload, _ := json.Marshal(land)
	return bridgeFrame{Version: bridgeProtocolVersion, Kind: "event", Method: "mail.land", Payload: payload}
}

type ownLandSubmission struct {
	id     string
	result chan localroom.DeliveryResult
}

// The shared room actor owns retry policy and the durable batch. This port
// owns only one bridge call and its matching result, cancelled with the actor.
type ownLandPort struct {
	owner   *byocOwner
	routeID string
	mu      sync.Mutex
	pending *ownLandSubmission
}

// ownLandCapacity is the measured OpenCode floor: the largest request every
// tested build accepted (connector.md §4).
const ownLandCapacity = 1048576

func (p *ownLandPort) RouteID() string                    { return p.routeID }
func (*ownLandPort) NativeIntakeID(batchID string) string { return "msg_" + batchID[4:] }
func (*ownLandPort) Name() string                         { return "OpenCode" }
func (*ownLandPort) ReplayMode() localroom.ReplayMode     { return localroom.ReplaySameID }
func (*ownLandPort) Capacity() int64                      { return ownLandCapacity }
func (*ownLandPort) State() localroom.DeliveryAppState {
	// Native queue scheduling accepts normal/low even while the app is busy.
	return localroom.DeliveryAppState{}
}
func (p *ownLandPort) ResumeBusy() bool {
	p.owner.mu.Lock()
	defer p.owner.mu.Unlock()
	return !p.owner.nativeKnown || p.owner.nativeBusy
}

func (*ownLandPort) EncodedSize(prompt connectorchat.Prompt) int {
	delivery := "queue"
	if prompt.Resume {
		delivery = "steer"
	}
	encoded, err := json.Marshal(landFrame(mailLandEvent{BatchID: prompt.BatchID, Prompt: prompt.Text, Delivery: delivery, Resume: prompt.Resume}))
	if err != nil {
		return -1
	}
	return len(encoded) + 1
}

func (p *ownLandPort) Submit(parent context.Context, prompt connectorchat.Prompt, urgent bool) localroom.DeliveryResult {
	ctx, cancel := context.WithTimeout(parent, landResultTimeout)
	defer cancel()
	submission := &ownLandSubmission{id: prompt.BatchID, result: make(chan localroom.DeliveryResult, 1)}
	p.mu.Lock()
	p.pending = submission
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		if p.pending == submission {
			p.pending = nil
		}
		p.mu.Unlock()
	}()
	if err := ctx.Err(); err != nil {
		return localroom.DeliveryResult{Outcome: localroom.DeliveryUncertain, Err: err}
	}
	p.owner.mu.Lock()
	busy, known := p.owner.nativeBusy, p.owner.nativeKnown
	p.owner.mu.Unlock()
	if prompt.Resume && (busy || !known) {
		return localroom.DeliveryResult{Outcome: localroom.DeliveryNotTaken}
	}
	delivery := "queue"
	if prompt.Resume || urgent && busy {
		delivery = "steer"
	}
	if p.owner.onLand == nil {
		return localroom.DeliveryResult{Outcome: localroom.DeliveryUncertain, Err: errors.New("OpenCode bridge is unavailable")}
	}
	if err := p.owner.onLand(mailLandEvent{BatchID: prompt.BatchID, Prompt: prompt.Text, Delivery: delivery, Resume: prompt.Resume}); err != nil {
		return localroom.DeliveryResult{Outcome: localroom.DeliveryUncertain, Err: err}
	}
	select {
	case result := <-submission.result:
		return result
	case <-ctx.Done():
		return localroom.DeliveryResult{Outcome: localroom.DeliveryUncertain}
	}
}

func (*ownLandPort) Lookup(context.Context, connectorchat.LandingBatch) localroom.DeliveryResult {
	// Native prompt is idempotent by batch ID, including after a restart.
	return localroom.DeliveryResult{Outcome: localroom.DeliveryUncertain}
}

func (o *byocOwner) landResult(payload json.RawMessage) error {
	var result struct {
		BatchID string          `json:"batch_id"`
		Outcome string          `json:"outcome"`
		Reason  json.RawMessage `json:"reason"`
	}
	if err := decodePayload(payload, &result); err != nil {
		return err
	}
	if err := identity.Validate(result.BatchID, "bat"); err != nil {
		return err
	}
	outcome := localroom.DeliveryResult{Outcome: localroom.DeliveryAccepted, NativeID: o.port.NativeIntakeID(result.BatchID)}
	switch result.Outcome {
	case "accepted":
		if len(result.Reason) != 0 {
			return errors.New("accepted OpenCode mail result has a refusal reason")
		}
	case "refused":
		var reason string
		if len(result.Reason) == 0 || string(result.Reason) == "null" || json.Unmarshal(result.Reason, &reason) != nil || len(reason) > 512 {
			return errors.New("invalid OpenCode mail refusal reason")
		}
		outcome = localroom.DeliveryResult{Outcome: localroom.DeliveryRefused, Err: fmt.Errorf("OpenCode didn't accept the mail: %s.", reason)}
	default:
		return errors.New("invalid OpenCode mail result outcome")
	}
	o.port.mu.Lock()
	defer o.port.mu.Unlock()
	if pending := o.port.pending; pending != nil && pending.id == result.BatchID {
		select {
		case pending.result <- outcome:
		default:
		}
	}
	return nil
}
