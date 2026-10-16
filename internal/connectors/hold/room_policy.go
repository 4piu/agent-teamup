package hold

import (
	"errors"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

const holdRoomMemoryGuidance = connectorchat.RoomPolicyGuidance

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
