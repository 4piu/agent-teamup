package opencode

import (
	"context"
	"encoding/json"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

const roomPolicyHint = "Teamup room instructions changed. Call read_instructions with {\"room\":true}."

type roomPolicySignal interface {
	WaitRoomInstructionsChange(context.Context) (*connectorchat.PresentedRoomInstructions, error)
	IsCurrentRoomInstructions(*connectorchat.PresentedRoomInstructions) bool
	Attachment() connectorchat.Attachment
	Snapshot(context.Context) (map[string]any, error)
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
		attachment := source.Attachment()
		// One passive read checks the independent core Pause fence and current
		// roster evidence. Failure defers to ordinary presentation, without retry.
		snapshot, err := source.Snapshot(connectorchat.Passive(ctx))
		if err != nil || !roomPolicyHintEligible(snapshot, attachment) || !source.IsCurrentRoomInstructions(shown) || !idle() || ctx.Err() != nil {
			continue
		}
		last = shown.Clone() // an attempted native hint is never retried on uncertainty
		submit(roomPolicyHint)
	}
}

func roomPolicyHintEligible(snapshot map[string]any, attachment connectorchat.Attachment) bool {
	data, err := json.Marshal(snapshot)
	if err != nil {
		return false
	}
	var roster struct {
		Members []connectorchat.Member `json:"members"`
	}
	if json.Unmarshal(data, &roster) != nil {
		return false
	}
	for _, member := range roster.Members {
		if member.ID == attachment.MemberID {
			activity := member.Activity
			return member.AuthorityEpoch == attachment.AuthorityEpoch && member.Membership == "active" && member.Presence == "online" && !member.DeliveryPaused && activity != nil && activity.Status == "idle" && !activity.Historical && activity.ObservedAt != nil && !activity.ObservedAt.IsZero()
		}
	}
	return false
}
