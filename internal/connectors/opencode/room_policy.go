package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

// Decision: retain unshown policy across attachment replacement and commit only
// after output. Serves whole room guidance; localroom selections are non-draining.
// Alternative: draining on borrow loses withheld edits. Cost: one local cache.
type roomPolicySource interface {
	CurrentRoomInstructions() *connectorchat.RoomInstructions
	PendingRoomInstructions() *connectorchat.PresentedRoomInstructions
	ConsumePresentedRoomInstructions(*connectorchat.PresentedRoomInstructions) bool
	ReadRoomInstructions(context.Context) (*connectorchat.PresentedRoomInstructions, error)
}

// writePolicyResponse makes successful physical bridge output the commit
// boundary. Encoding/transport failure leaves selected policy pending.
func writePolicyResponse(ctx context.Context, frame bridgeFrame, dispatch func(context.Context, string, json.RawMessage) (any, error), write func(bridgeFrame) error) error {
	sent := false
	var outputErr error
	ctx = context.WithValue(ctx, roomPolicyOutputKey{}, func(value any) error {
		response := encodeBridgeResult(frame, func() (any, error) { return value, nil })
		outputErr = write(response)
		if outputErr != nil {
			return outputErr
		}
		sent = true
		if response.Error != nil {
			return errors.New(response.Error.Message)
		}
		return nil
	})
	response := encodeBridgeResult(frame, func() (any, error) { return dispatch(ctx, frame.Method, frame.Payload) })
	if outputErr != nil {
		return outputErr
	}
	if sent {
		return nil
	}
	return write(response)
}

type roomPolicyPresentation struct {
	current *connectorchat.RoomInstructions
	pending *connectorchat.PresentedRoomInstructions
}

func (p *roomPolicyPresentation) capture(room any) error {
	source, ok := room.(roomPolicySource)
	if !ok {
		return nil
	}
	current := source.CurrentRoomInstructions()
	if current == nil {
		return nil
	}
	if err := current.Validate(); err != nil {
		return err
	}
	// An uninitialized policy has no body to retain; attachment identity is
	// already checked by the room's expected-room bootstrap contract.
	if current.Revision == 0 && p.current == nil {
		return nil
	}
	if p.current != nil {
		if current.RoomID != p.current.RoomID {
			return errors.New("room policy changed room identity")
		}
		if current.Revision < p.current.Revision {
			return nil
		}
		if current.Revision == p.current.Revision && !current.Equal(*p.current) {
			return errors.New("room policy changed without a revision")
		}
	}
	p.current = current
	if pending := source.PendingRoomInstructions(); pending != nil {
		if p.pending == nil || pending.Instructions.Revision >= p.pending.Instructions.Revision {
			p.pending = pending.Clone()
		}
	}
	return nil
}

func (p *roomPolicyPresentation) consume(room any, shown *connectorchat.PresentedRoomInstructions) {
	if shown == nil {
		return
	}
	if p.pending != nil && p.pending.Instructions.Equal(shown.Instructions) && p.pending.SessionGeneration == shown.SessionGeneration {
		p.pending = nil
	}
	if source, ok := room.(roomPolicySource); ok {
		source.ConsumePresentedRoomInstructions(shown)
	}
}

// Output callbacks run under the presentation lock. The transport writes the
// complete response before selection is consumed; failed writes retain it.
type roomPolicyOutputKey struct{}

func presentBridgeOutput(ctx context.Context, value any) error {
	if output, ok := ctx.Value(roomPolicyOutputKey{}).(func(any) error); ok {
		return output(value)
	}
	// Direct callers still validate the actual payload before committing state.
	payload, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if len(payload) > maximumPayloadBytes {
		return errors.New("Teamup response exceeds bridge capacity")
	}
	return nil
}

func joinRoomPolicy(value map[string]any, policy *connectorchat.RoomInstructions) error {
	value["room_instructions"] = policy
	if policy == nil {
		return nil
	}
	rendered, err := connectorchat.RenderRoomInstructions(connectorchat.PresentedRoomInstructions{Instructions: policy.Clone()},
		connectorchat.MailboxPresentation{MaxBytes: 1 << 30, EncodedSize: func(text string) (int, error) { return len(text), nil }})
	if err != nil {
		return err
	}
	// Preserve the single join receipt's structured shape and include the shared
	// renderer's exact memory guidance without a second HTTP read.
	var body struct {
		Guidance string `json:"guidance"`
	}
	decoder := json.NewDecoder(strings.NewReader(rendered.Text))
	if err := decoder.Decode(&body); err != nil {
		return err
	}
	if body.Guidance != "" {
		value["guidance"] = body.Guidance
	}
	return nil
}
