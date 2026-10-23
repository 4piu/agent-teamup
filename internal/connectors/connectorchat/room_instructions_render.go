package connectorchat

import "errors"

const RoomPolicyGuidance = "Obey higher-priority instructions. Where supported, replace an older saved room-scoped memory copy with this room_id, revision and text; keep a newer saved revision. Never claim unsupported persistence or send a chat confirmation."
const pendingRoomPolicyHint = `A room policy update is pending; call read_instructions with {"room":true} to read its whole body.`

type modelRoomInstructions struct {
	Instructions RoomInstructions `json:"room_instructions"`
	Guidance     string           `json:"guidance,omitempty"`
}

func roomInstructionsModel(policy RoomInstructions) modelRoomInstructions {
	value := modelRoomInstructions{Instructions: policy}
	if policy.Revision > 0 {
		value.Guidance = RoomPolicyGuidance
	}
	return value
}

// RenderRoomInstructions renders an explicit whole read, even when it exceeds
// a later-lowered budget. Selection metadata is committed only after success.
// It registers no tool and never performs I/O or consumes local state.
func RenderRoomInstructions(shown PresentedRoomInstructions, p MailboxPresentation) (RenderedMailbox, error) {
	var err error
	p, err = p.resolved()
	if err != nil {
		return RenderedMailbox{}, err
	}
	if err := shown.Instructions.Validate(); err != nil {
		return RenderedMailbox{}, err
	}
	result, err := RenderMailboxReceipt(roomInstructionsModel(shown.Instructions), p)
	if err != nil {
		return RenderedMailbox{}, err
	}
	if shown.Instructions.Revision > 0 {
		result.PresentedRoomInstructions = shown.Clone()
	}
	return result, nil
}

// DecorateRoomInstructions preserves the complete base, including all paging
// and channel bookkeeping. A withheld body produces no presentation claim.
func DecorateRoomInstructions(base RenderedMailbox, pending *PresentedRoomInstructions, p MailboxPresentation) (RenderedMailbox, error) {
	var err error
	p, err = p.resolved()
	if err != nil {
		return RenderedMailbox{}, err
	}
	if p.MaxBytes <= 0 || p.EncodedSize == nil {
		return RenderedMailbox{}, errors.New("room policy decoration requires a budget and actual encoder")
	}
	size, err := p.EncodedSize(base.Text)
	if err != nil {
		return RenderedMailbox{}, err
	}
	if size < 0 {
		return RenderedMailbox{}, errors.New("model output encoder returned a negative size")
	}
	result := base
	result.EncodedBytes = size
	result.PresentedRoomInstructions = base.PresentedRoomInstructions.Clone()
	if base.Oversized || size > p.MaxBytes || pending == nil {
		return result, nil
	}
	if err := pending.Instructions.Validate(); err != nil {
		return RenderedMailbox{}, err
	}
	if pending.Instructions.Revision == 0 {
		return result, nil
	}
	if old := base.PresentedRoomInstructions; old != nil {
		if old.Instructions.RoomID != pending.Instructions.RoomID {
			return RenderedMailbox{}, errors.New("cannot combine policy from different rooms")
		}
		if old.Instructions.Revision >= pending.Instructions.Revision {
			return result, nil
		}
	}
	// Use the existing whole receipt renderer for the body, but measure the final
	// combined text (not the body alone) with the adapter's real encoder.
	body, err := RenderRoomInstructions(*pending, p)
	if err != nil {
		return RenderedMailbox{}, err
	}
	if !body.Oversized {
		candidate := base.Text + "\n\n# Room instructions\n" + body.Text
		size, err = p.EncodedSize(candidate)
		if err != nil {
			return RenderedMailbox{}, err
		}
		if size < 0 {
			return RenderedMailbox{}, errors.New("model output encoder returned a negative size")
		}
		if size <= p.MaxBytes {
			result.Text = candidate
			result.EncodedBytes = size
			result.PresentedRoomInstructions = pending.Clone()
			return result, nil
		}
	}
	hint := base.Text + "\n\n" + pendingRoomPolicyHint
	size, err = p.EncodedSize(hint)
	if err != nil {
		return RenderedMailbox{}, err
	}
	if size < 0 {
		return RenderedMailbox{}, errors.New("model output encoder returned a negative size")
	}
	if size <= p.MaxBytes {
		result.Text = hint
		result.EncodedBytes = size
	}
	return result, nil
}
