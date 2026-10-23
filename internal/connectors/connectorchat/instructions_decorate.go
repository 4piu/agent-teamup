package connectorchat

import (
	"bytes"
	"encoding/json"
	"errors"
	"sort"
	"strings"

	"github.com/4piu/agent-teamup/internal/identity"
)

const pendingInstructionsHint = "More channel instruction changes are pending; call read_instructions."

// DecorateMailboxInstructions preserves the ordinary result and adds only whole
// instruction changes that fit its actual encoded frame. It never consumes the
// queue. Adapters commit PresentedInstructions only after successful output.
//
// Decision: try fitting changes individually, keeping the base result first.
// Serves: bounded initial/changed context without losing withheld removals.
// Evidence: one large instruction can exceed the remaining space while a later
// removal fits. Alternatives: append everything (unbounded), or stop at the
// first miss (starves smaller updates). Cost: per-candidate encoding; a generic
// read hint may itself have to wait when the base fills the budget.
func DecorateMailboxInstructions(base RenderedMailbox, pending []Instruction, p MailboxPresentation) (RenderedMailbox, error) {
	var err error
	p, err = p.resolved()
	if err != nil {
		return RenderedMailbox{}, err
	}
	if p.MaxBytes <= 0 || p.EncodedSize == nil {
		return RenderedMailbox{}, errors.New("instruction decoration requires a byte budget and actual encoder")
	}
	measured, err := p.EncodedSize(base.Text)
	if err != nil {
		return RenderedMailbox{}, err
	}
	if measured < 0 {
		return RenderedMailbox{}, errors.New("model output encoder returned a negative size")
	}
	result := base
	result.EncodedBytes = measured
	result.PresentedInstructions = append([]Instruction(nil), base.PresentedInstructions...)
	// A whole-item exception belongs to the requested item, not to unrelated
	// context appended to it. Do not make that exception any larger.
	if base.Oversized || measured > p.MaxBytes {
		return result, nil
	}
	ordered := append([]Instruction(nil), pending...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].ChannelID < ordered[j].ChannelID })
	updates := []Instruction{}
	for index, instruction := range ordered {
		if identity.Validate(instruction.ChannelID, "chn") != nil || instruction.Revision < 1 || index > 0 && instruction.ChannelID == ordered[index-1].ChannelID {
			return RenderedMailbox{}, errors.New("invalid or duplicate pending instruction change")
		}
		presented := false
		for _, shown := range base.PresentedInstructions {
			if shown.ChannelID == instruction.ChannelID && (shown.Revision > instruction.Revision || shown.Revision == instruction.Revision && shown.Removed == instruction.Removed && shown.Text == instruction.Text) {
				presented = true
				break
			}
		}
		if !presented {
			updates = append(updates, instruction)
		}
	}
	selected := []Instruction{}
	for _, instruction := range updates {
		candidate := append(append([]Instruction(nil), selected...), instruction)
		text, err := instructionDecorationText(base.Text, candidate, false)
		if err != nil {
			return RenderedMailbox{}, err
		}
		size, err := p.EncodedSize(text)
		if err != nil {
			return RenderedMailbox{}, err
		}
		if size < 0 {
			return RenderedMailbox{}, errors.New("model output encoder returned a negative size")
		}
		if size > p.MaxBytes {
			continue
		}
		selected = candidate
		result.Text, result.EncodedBytes = text, size
	}
	if len(selected) < len(updates) {
		text, err := instructionDecorationText(base.Text, selected, true)
		if err != nil {
			return RenderedMailbox{}, err
		}
		size, err := p.EncodedSize(text)
		if err != nil {
			return RenderedMailbox{}, err
		}
		if size < 0 {
			return RenderedMailbox{}, errors.New("model output encoder returned a negative size")
		}
		if size <= p.MaxBytes {
			result.Text, result.EncodedBytes = text, size
		}
	}
	result.PresentedInstructions = append(result.PresentedInstructions, selected...)
	return result, nil
}

func instructionDecorationText(base string, instructions []Instruction, withheld bool) (string, error) {
	text := base
	if len(instructions) > 0 {
		var data bytes.Buffer
		encoder := json.NewEncoder(&data)
		encoder.SetEscapeHTML(false)
		// Removed updates intentionally have no body. Their revision is the
		// last assigned revision, not an invented revision for a missing row.
		values := make([]modelInstruction, 0, len(instructions))
		for _, instruction := range instructions {
			value := modelInstruction{ChannelID: instruction.ChannelID, State: "current", Revision: &instruction.Revision, Text: &instruction.Text, FullBytes: len(instruction.Text)}
			if instruction.Removed {
				value.State, value.Text, value.FullBytes = "removed", nil, 0
			}
			values = append(values, value)
		}
		if err := encoder.Encode(values); err != nil {
			return "", err
		}
		text += "\n\n# Channel instruction updates\n" + strings.TrimSuffix(data.String(), "\n")
	}
	if withheld {
		text += "\n\n" + pendingInstructionsHint
	}
	return text, nil
}
