package connectorchat

import (
	"context"
	"encoding/json"
	"errors"
	"sort"

	"github.com/4piu/agent-teamup/internal/identity"
)

type modelInstruction struct {
	ChannelID        string  `json:"channel_id"`
	State            string  `json:"state"`
	Revision         *int64  `json:"revision,omitempty"`
	ExpectedRevision *int64  `json:"expected_revision,omitempty"`
	Text             *string `json:"text,omitempty"`
	FullBytes        int     `json:"full_bytes"`
}

type modelInstructions struct {
	Instructions []modelInstruction       `json:"instructions"`
	HasMore      bool                     `json:"has_more"`
	Continuation *ReadInstructionsRequest `json:"continuation"`
}

func validateInstructionsRequest(query ReadInstructionsRequest) error {
	if query.Room && (query.ChannelID != "" || query.Revision != nil || query.AfterChannelID != "") {
		return errors.New("room:true cannot accompany channel_id, revision or after_channel_id")
	}
	if query.ChannelID != "" {
		if identity.Validate(query.ChannelID, "chn") != nil || query.AfterChannelID != "" {
			return errors.New("channel_id must be a full channel ID and cannot accompany after_channel_id")
		}
	} else if query.Revision != nil {
		return errors.New("an expected instruction revision requires channel_id")
	}
	if query.AfterChannelID != "" && identity.Validate(query.AfterChannelID, "chn") != nil {
		return errors.New("after_channel_id must be a full channel ID")
	}
	if query.Revision != nil && *query.Revision < 1 {
		return errors.New("an expected instruction revision must be positive")
	}
	return nil
}

// RenderInstructionsPage returns whole bodies, not references or excerpts.
// Selection and continuation are measured together in the actual adapter frame.
// PresentedInstructions describes bodies that may be selectively consumed after
// successful presentation; it is never an instruction to drain all updates.
//
// Decision: retain the returned revision, including when it is older than the
// expected one. Serves: no relabelled or lost concurrent instruction changes.
// Evidence: an HTTP response can finish after a newer event arrives. Alternative:
// stamp the requested revision or drain before rendering. Cost: explicit states
// and selective presentation metadata; older reads consume nothing.
func RenderInstructionsPage(instructions []Instruction, query ReadInstructionsRequest, p MailboxPresentation) (RenderedMailbox, error) {
	var err error
	p, err = p.resolved()
	if err != nil {
		return RenderedMailbox{}, err
	}
	if err := validateInstructionsRequest(query); err != nil {
		return RenderedMailbox{}, err
	}
	if p.MaxBytes <= 0 || p.EncodedSize == nil {
		return RenderedMailbox{}, errors.New("instruction rendering requires a byte budget and actual encoder")
	}
	ordered := append([]Instruction(nil), instructions...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].ChannelID < ordered[j].ChannelID })
	selected := []Instruction{}
	for i, instruction := range ordered {
		if identity.Validate(instruction.ChannelID, "chn") != nil || instruction.Revision < 1 || instruction.Removed || i > 0 && instruction.ChannelID == ordered[i-1].ChannelID {
			return RenderedMailbox{}, errors.New("Teamup returned an invalid or duplicate current instruction")
		}
		if query.ChannelID != "" && instruction.ChannelID != query.ChannelID || instruction.ChannelID <= query.AfterChannelID {
			continue
		}
		selected = append(selected, instruction)
	}
	if query.ChannelID != "" {
		return renderInstructionsPrefix(selected, false, query, p)
	}
	var best RenderedMailbox
	found := false
	start := 1
	if len(selected) == 0 {
		start = 0
	}
	for count := start; count <= len(selected); count++ {
		candidate, err := renderInstructionsPrefix(selected[:count], count < len(selected), query, p)
		if err != nil {
			return RenderedMailbox{}, err
		}
		if !candidate.Oversized {
			best, found = candidate, true
		}
	}
	if found {
		return best, nil
	}
	count := 1
	if len(selected) == 0 {
		count = 0
	}
	return renderInstructionsPrefix(selected[:count], count < len(selected), query, p)
}

func renderInstructionsPrefix(instructions []Instruction, more bool, query ReadInstructionsRequest, p MailboxPresentation) (RenderedMailbox, error) {
	page := modelInstructions{Instructions: []modelInstruction{}, HasMore: more}
	shown := []Instruction{}
	for _, instruction := range instructions {
		value := modelInstruction{ChannelID: instruction.ChannelID, State: "current", Revision: &instruction.Revision, Text: &instruction.Text, FullBytes: len(instruction.Text), ExpectedRevision: query.Revision}
		if query.Revision != nil && instruction.Revision != *query.Revision {
			value.State = "changed"
			if instruction.Revision < *query.Revision {
				value.State = "older"
			}
		}
		page.Instructions = append(page.Instructions, value)
		if value.State != "older" {
			shown = append(shown, instruction)
		}
	}
	if query.ChannelID != "" && len(instructions) == 0 {
		// A missing instruction or a lost assignment has no authoritative
		// current revision. Do not invent one to consume a pending removal.
		return renderAbsentInstruction(query, "removed", p)
	}
	if more && len(instructions) > 0 {
		page.Continuation = &ReadInstructionsRequest{AfterChannelID: instructions[len(instructions)-1].ChannelID}
	}
	result, err := RenderMailboxReceipt(page, p)
	if err != nil {
		return RenderedMailbox{}, err
	}
	result.HasMore, result.InstructionsContinuation, result.PresentedInstructions = more, page.Continuation, shown
	return result, nil
}

func renderAbsentInstruction(query ReadInstructionsRequest, state string, p MailboxPresentation) (RenderedMailbox, error) {
	return RenderMailboxReceipt(modelInstructions{Instructions: []modelInstruction{{ChannelID: query.ChannelID, State: state, ExpectedRevision: query.Revision}}}, p)
}

type MailboxInstructionsRoom interface {
	Snapshot(context.Context) (map[string]any, error)
	Instruction(context.Context, string) (*Instruction, error)
}

func ValidateMailboxInstructionsTool(raw []byte) error {
	if len(raw) == 0 || len(raw) > MaximumToolInputBytes {
		return errors.New("Teamup tool input must be bounded JSON")
	}
	var query ReadInstructionsRequest
	if err := decodeOneCallInput(raw, &query); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	if value, exists := fields["room"]; exists && string(value) == "null" {
		return errors.New("room must be a Boolean")
	}
	if query.Room {
		for _, key := range []string{"channel_id", "revision", "after_channel_id"} {
			if _, exists := fields[key]; exists {
				return errors.New("room:true cannot accompany channel selectors")
			}
		}
	}
	return validateInstructionsRequest(query)
}

// ExecuteMailboxInstructionsTool uses one coherent snapshot for assignment and
// list paging. A single-channel read fetches the existing full instruction API,
// comparing its response revision rather than the possibly stale reference.
// It deliberately does not consume updates; adapters commit only after success.
func ExecuteMailboxInstructionsTool(ctx context.Context, room MailboxInstructionsRoom, raw []byte, p MailboxPresentation) (RenderedMailbox, error) {
	if err := ValidateMailboxInstructionsTool(raw); err != nil {
		return RenderedMailbox{}, err
	}
	if room == nil || p.MaxBytes <= 0 || p.EncodedSize == nil || identity.Validate(p.SelfMemberID, "mem") != nil {
		return RenderedMailbox{}, errors.New("instruction tool requires a room, attached member, byte budget and actual encoder")
	}
	var query ReadInstructionsRequest
	_ = decodeOneCallInput(raw, &query)
	if query.Room {
		reader, ok := room.(RoomInstructionsReader)
		if !ok {
			return RenderedMailbox{}, errors.New("this room does not provide room policy reads")
		}
		shown, err := reader.ReadRoomInstructions(ctx)
		if err != nil {
			return RenderedMailbox{}, err
		}
		if shown == nil {
			return RenderedMailbox{}, errors.New("room policy read returned no policy")
		}
		result, err := RenderRoomInstructions(*shown, p)
		result.RoomPolicyRead = true
		return result, err
	}
	document, err := room.Snapshot(ctx)
	if err != nil {
		return RenderedMailbox{}, err
	}
	var snapshot ContextSnapshot
	if err := decodeRenderDocument(document, &snapshot); err != nil {
		return RenderedMailbox{}, err
	}
	channels, instructions := AssignedContext(snapshot, p.SelfMemberID)
	if query.ChannelID == "" {
		return RenderInstructionsPage(instructions, query, p)
	}
	assigned := false
	for _, channel := range channels {
		assigned = assigned || channel == query.ChannelID
	}
	if !assigned {
		return renderAbsentInstruction(query, "not_assigned", p)
	}
	instruction, err := room.Instruction(ctx, query.ChannelID)
	if err != nil {
		return RenderedMailbox{}, err
	}
	if instruction == nil {
		return RenderInstructionsPage(nil, query, p)
	}
	if instruction.ChannelID != query.ChannelID {
		return RenderedMailbox{}, errors.New("Teamup instruction response belongs to a different channel")
	}
	return RenderInstructionsPage([]Instruction{*instruction}, query, p)
}

// RoomInstructionsReader is asserted only for an explicit room read. Adapters
// without this capability fail visibly rather than returning channel content.
type RoomInstructionsReader interface {
	ReadRoomInstructions(context.Context) (*PresentedRoomInstructions, error)
}
