package hold

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/identity"
)

const holdRoomMemoryGuidance = connectorchat.RoomPolicyGuidance

type holdPolicyWakeSource interface {
	WaitRoomInstructionsChange(context.Context) (*connectorchat.PresentedRoomInstructions, error)
	IsCurrentRoomInstructions(*connectorchat.PresentedRoomInstructions) bool
	Snapshot(context.Context) (map[string]any, error)
	Attachment() connectorchat.Attachment
}

func (pump *managedWakePump) submitPolicy(ctx context.Context, room holdPolicyWakeSource, shown *connectorchat.PresentedRoomInstructions) {
	if !room.IsCurrentRoomInstructions(shown) {
		return
	}
	pump.mu.Lock()
	idle := pump.activity == "idle"
	pump.mu.Unlock()
	if !idle || pump.stream.busy() {
		return
	}
	snapshot, err := room.Snapshot(connectorchat.Passive(ctx))
	if err != nil {
		return
	}
	data, err := json.Marshal(snapshot)
	if err != nil {
		return
	}
	var current connectorchat.ContextSnapshot
	if json.Unmarshal(data, &current) != nil {
		return
	}
	allowed := false
	for _, member := range current.Members {
		if member.ID == room.Attachment().MemberID {
			allowed = member.Membership == "active" && member.Presence == "online" && !member.DeliveryPaused && member.Activity != nil && !member.Activity.Historical && member.Activity.Status == "idle"
			break
		}
	}
	pump.mu.Lock()
	idle = pump.activity == "idle"
	pump.mu.Unlock()
	if !allowed || !idle || ctx.Err() != nil || !room.IsCurrentRoomInstructions(shown) {
		return
	}
	routes := pump.routes("normal", "idle")
	if len(routes) == 0 {
		return
	}
	inputID, err := identity.Generate("inp")
	if err != nil {
		return
	}
	// One native submission, never a retry or a mailbox acknowledgment.
	_, _ = pump.stream.execute(ctx, inputID, `Teamup room instructions changed; call read_instructions with {"room":true}.`, routes[0].MethodID)
}

func (result holdResult) withRoomPolicy(pending *connectorchat.PresentedRoomInstructions) (holdResult, error) {
	if result.rendered.RoomPolicyRead || result.rendered.PresentedRoomInstructions != nil {
		return result, nil
	}
	decorated, err := connectorchat.DecorateRoomInstructions(result.rendered, pending, result.presentation)
	if err == nil {
		result.rendered = decorated
	}
	return result, err
}

// The owner outlives transient room borrows. Synchronizing a policy never
// counts as presenting it; the latest unshown revision survives replacement.
func (p *holdPresentation) captureRoomPolicy(current *connectorchat.RoomInstructions, pending *connectorchat.PresentedRoomInstructions) {
	if current == nil {
		return
	}
	if err := current.Validate(); err != nil {
		p.policyErr = err
		return
	}
	if known := p.knownRoomPolicy; known != nil {
		if current.RoomID != known.RoomID {
			p.policyErr = errors.New("Teamup hold changed room identity")
			return
		}
		if current.Revision < known.Revision {
			return
		}
		if current.Revision == known.Revision {
			if !current.Equal(*known) {
				p.policyErr = errors.New("Teamup hold policy changed without a revision")
			}
			return
		}
	}
	copy := current.Clone()
	p.knownRoomPolicy = &copy
	if current.Revision > 0 {
		if pending != nil && pending.Instructions.Equal(*current) {
			p.pendingRoomPolicy = pending.Clone()
		} else {
			p.pendingRoomPolicy = &connectorchat.PresentedRoomInstructions{Instructions: copy.Clone()}
		}
	}
}

func (p *holdPresentation) consumeRoomPolicy(shown *connectorchat.PresentedRoomInstructions) {
	if shown == nil {
		return
	}
	if p.pendingRoomPolicy != nil && p.pendingRoomPolicy.Instructions.Equal(shown.Instructions) {
		p.pendingRoomPolicy = nil
	}
}
