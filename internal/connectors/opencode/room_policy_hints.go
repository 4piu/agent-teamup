package opencode

import (
	"context"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

const roomPolicyHint = "Teamup room instructions changed. Call read_instructions with {\"room\":true}."

type roomPolicySignal interface {
	WaitRoomInstructionsChange(context.Context) (*connectorchat.PresentedRoomInstructions, error)
	IsCurrentRoomInstructions(*connectorchat.PresentedRoomInstructions) bool
}

// Decision: reuse the shared local coalesced signal and existing native queue.
// Serves idle policy awareness without unread work. Alternative: polling/timers
// add reliable-delivery machinery. Cost: busy/offline changes wait for a tool.
func runRoomPolicyHints(ctx context.Context, room any, idle func() bool, submit func(string)) {
	source, ok := room.(roomPolicySignal)
	if !ok {
		return
	}
	var last *connectorchat.PresentedRoomInstructions
	for {
		shown, err := source.WaitRoomInstructionsChange(ctx)
		if err != nil {
			return
		}
		if shown == nil || shown.Instructions.Revision == 0 {
			continue
		}
		if last != nil && last.SessionGeneration == shown.SessionGeneration && last.Instructions.RoomID == shown.Instructions.RoomID && last.Instructions.Revision == shown.Instructions.Revision {
			continue
		}
		if !source.IsCurrentRoomInstructions(shown) || !idle() || !source.IsCurrentRoomInstructions(shown) || ctx.Err() != nil {
			continue
		}
		last = shown.Clone() // an attempted native hint is never retried on uncertainty
		submit(roomPolicyHint)
	}
}
