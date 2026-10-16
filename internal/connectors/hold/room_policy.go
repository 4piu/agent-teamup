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
	last := pump.lastPolicyHint
	repeated := last != nil && last.SessionGeneration == shown.SessionGeneration && last.Instructions.RoomID == shown.Instructions.RoomID && last.Instructions.Revision == shown.Instructions.Revision
	pump.mu.Unlock()
	if repeated || !idle || pump.stream.busy() {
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
	attachment := room.Attachment()
	count := 0
	for _, member := range current.Members {
		if member.ID == attachment.MemberID {
			count++
			allowed = member.AuthorityEpoch == attachment.AuthorityEpoch && member.Kind == "agent" && member.Membership == "active" && member.Presence == "online" && !member.DeliveryPaused && member.Activity != nil && !member.Activity.Historical && member.Activity.Status == "idle" && member.Activity.ObservedAt != nil && !member.Activity.ObservedAt.IsZero()
		}
	}
	pump.mu.Lock()
	idle = pump.activity == "idle"
	pump.mu.Unlock()
	if count != 1 || !allowed || !idle || ctx.Err() != nil || !room.IsCurrentRoomInstructions(shown) {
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
	pump.mu.Lock()
	pump.lastPolicyHint = shown.Clone()
	pump.mu.Unlock()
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
			} else if p.pendingRoomPolicy != nil && pending != nil && pending.Instructions.Equal(*current) {
				p.pendingRoomPolicy = pending.Clone()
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
	if p.pendingRoomPolicy != nil && p.pendingRoomPolicy.SourceIdentity == shown.SourceIdentity && p.pendingRoomPolicy.SessionGeneration == shown.SessionGeneration && p.pendingRoomPolicy.Instructions.Equal(shown.Instructions) {
		// The local room's idle-hint signal must agree with owner presentation;
		// otherwise a policy already shown at join can still start a turn.
		if source, ok := shown.SourceIdentity.(holdRoom); ok {
			source.ConsumePresentedRoomInstructions(shown)
		}
		p.pendingRoomPolicy = nil
	}
}
