package localroom

import "github.com/4piu/agent-teamup/internal/connectors/connectorchat"

// PendingInstructionUpdates copies the current coalesced changes without
// consuming any. A renderer may fit only some of them into a successful result.
func (room *Room) PendingInstructionUpdates() []connectorchat.Instruction {
	room.mu.RLock()
	defer room.mu.RUnlock()
	if room.closed {
		return nil
	}
	return append([]connectorchat.Instruction(nil), room.pendingInstructions...)
}

// ConsumePresentedInstructions removes only updates actually included in a
// successful result. A newer arrival, or a removal/reassignment racing an old
// result, stays pending. Instruction references alone are not presentation.
//
// Decision: compare each presented state under the same lock as new arrivals.
// Serves: byte-budgeted results without losing withheld or concurrent changes.
// Evidence: draining the whole queue before measuring loses omitted updates.
// Alternative: always drain, or serialize network rendering under the room
// lock. Cost: a copied read plus a short selective commit after success.
func (room *Room) ConsumePresentedInstructions(presented []connectorchat.Instruction) int {
	room.mu.Lock()
	defer room.mu.Unlock()
	if room.closed {
		return 0
	}
	kept := room.pendingInstructions[:0]
	consumed := 0
	for _, pending := range room.pendingInstructions {
		matched := false
		for _, shown := range presented {
			if shown.ChannelID != pending.ChannelID || shown.Removed != pending.Removed || shown.Revision < pending.Revision {
				continue
			}
			if shown.Revision == pending.Revision && shown.Text != pending.Text {
				continue
			}
			matched = true
			break
		}
		if matched {
			consumed++
		} else {
			kept = append(kept, pending)
		}
	}
	clear(room.pendingInstructions[len(kept):])
	room.pendingInstructions = kept
	return consumed
}
