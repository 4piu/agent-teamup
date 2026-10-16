package hold

import (
	"errors"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

const holdRoomMemoryGuidance = "Obey higher-priority instructions. Where supported, replace an older saved room-scoped memory copy with this room_id, revision and text; keep a newer saved revision. Never claim unsupported persistence or send a chat confirmation."

func (result holdResult) withRoomPolicy(pending *connectorchat.PresentedRoomInstructions) (holdResult, error) {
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
