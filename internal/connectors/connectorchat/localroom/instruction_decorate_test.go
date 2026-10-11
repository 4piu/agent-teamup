package localroom

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

func TestInstructionDecorationCommitsOnlyPresentedChangesAndRemovals(t *testing.T) {
	large := connectorchat.Instruction{ChannelID: "chn_00000000000000000000000000", Revision: 1, Text: strings.Repeat("huge body ", 2000)}
	small := connectorchat.Instruction{ChannelID: "chn_00000000000000000000000004", Revision: 1, Text: "fits"}
	removed := connectorchat.Instruction{ChannelID: "chn_00000000000000000000000008", Revision: 2, Removed: true}
	room := &Room{pendingInstructions: []connectorchat.Instruction{large, small, removed}}
	p := connectorchat.MailboxPresentation{MaxBytes: 8192, EncodedSize: func(text string) (int, error) {
		frame, err := json.Marshal(map[string]string{"text": text})
		return len(frame), err
	}}
	result, err := connectorchat.DecorateMailboxInstructions(connectorchat.RenderedMailbox{Text: "base"}, room.PendingInstructionUpdates(), p)
	if err != nil || len(result.PresentedInstructions) != 2 || !strings.Contains(result.Text, `"state":"removed"`) {
		t.Fatalf("decoration presented %d instructions, removed=%v, error=%v", len(result.PresentedInstructions), strings.Contains(result.Text, `"state":"removed"`), err)
	}
	if len(room.PendingInstructionUpdates()) != 3 {
		t.Fatal("renderer consumed changes before success")
	}
	// Simulate an event while the decorated output is in flight. The removal
	// was presented, but the newly arrived small-body revision was not.
	room.mu.Lock()
	small.Revision, small.Text = 2, "arrived after rendering"
	room.queueInstructionLocked(small)
	room.mu.Unlock()
	if got := room.ConsumePresentedInstructions(result.PresentedInstructions); got != 1 {
		t.Fatalf("consumed %d, want only the removal", got)
	}
	pending := room.PendingInstructionUpdates()
	if len(pending) != 2 || pending[0] != large || pending[1] != small {
		t.Fatalf("lost withheld or concurrent update: %+v", pending)
	}
}
