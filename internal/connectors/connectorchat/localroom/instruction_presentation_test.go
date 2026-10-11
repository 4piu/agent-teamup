package localroom

import (
	"reflect"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

func TestInstructionPresentationDoesNotConsumeWithheldUpdates(t *testing.T) {
	a := connectorchat.Instruction{ChannelID: "chn_a", Revision: 2, Text: "a"}
	b := connectorchat.Instruction{ChannelID: "chn_b", Revision: 3, Text: "b"}
	room := &Room{pendingInstructions: []connectorchat.Instruction{a, b}}
	copy := room.PendingInstructionUpdates()
	copy[0].Text = "changed outside the room"
	if got := room.PendingInstructionUpdates(); !reflect.DeepEqual(got, []connectorchat.Instruction{a, b}) {
		t.Fatalf("pending read mutated or consumed updates: %+v", got)
	}
	if got := room.ConsumePresentedInstructions(nil); got != 0 {
		t.Fatal(got)
	}
	if got := room.ConsumePresentedInstructions([]connectorchat.Instruction{a, a}); got != 1 {
		t.Fatal(got)
	}
	if got := room.PendingInstructionUpdates(); !reflect.DeepEqual(got, []connectorchat.Instruction{b}) {
		t.Fatalf("withheld update lost: %+v", got)
	}
	newer := b
	newer.Revision, newer.Text = 4, "read a newer revision"
	if got := room.ConsumePresentedInstructions([]connectorchat.Instruction{newer}); got != 1 || len(room.PendingInstructionUpdates()) != 0 {
		t.Fatalf("newer successful read did not consume old update: %d", got)
	}
}

func TestInstructionPresentationCannotConsumeAChangeThatArrivesWhileRendering(t *testing.T) {
	old := connectorchat.Instruction{ChannelID: "chn_a", Revision: 2, Text: "old"}
	current := old
	current.Revision, current.Text = 3, "new"
	room := &Room{pendingInstructions: []connectorchat.Instruction{old}}
	rendering, finish := make(chan struct{}), make(chan struct{})
	done := make(chan int, 1)
	go func() {
		shown := room.PendingInstructionUpdates()
		close(rendering)
		<-finish
		done <- room.ConsumePresentedInstructions(shown)
	}()
	<-rendering
	room.mu.Lock()
	room.queueInstructionLocked(current)
	room.mu.Unlock()
	close(finish)
	if consumed := <-done; consumed != 0 {
		t.Fatalf("old result consumed a concurrent revision: %d", consumed)
	}
	if got := room.PendingInstructionUpdates(); !reflect.DeepEqual(got, []connectorchat.Instruction{current}) {
		t.Fatal(got)
	}
}

func TestInstructionPresentationDistinguishesRemovalAndReassignmentAtTheSameRevision(t *testing.T) {
	// Empty text is a valid instruction, so the removal bit (not text
	// inequality) must distinguish leaving/rejoining its cohort.
	present := connectorchat.Instruction{ChannelID: "chn_a", Revision: 2, Text: ""}
	removed := present
	removed.Text, removed.Removed = "", true
	for _, test := range []struct {
		name           string
		pending, shown connectorchat.Instruction
	}{
		{"old text after removal", removed, present},
		{"old removal after reassignment", present, removed},
	} {
		t.Run(test.name, func(t *testing.T) {
			room := &Room{pendingInstructions: []connectorchat.Instruction{test.pending}}
			if count := room.ConsumePresentedInstructions([]connectorchat.Instruction{test.shown}); count != 0 {
				t.Fatalf("racing state consumed: %d", count)
			}
			if got := room.PendingInstructionUpdates(); !reflect.DeepEqual(got, []connectorchat.Instruction{test.pending}) {
				t.Fatal(got)
			}
			if count := room.ConsumePresentedInstructions([]connectorchat.Instruction{test.pending}); count != 1 {
				t.Fatalf("current state not consumed: %d", count)
			}
		})
	}
}

func TestInstructionPresentationDoesNotConsumeAnOlderOrInconsistentRead(t *testing.T) {
	current := connectorchat.Instruction{ChannelID: "chn_a", Revision: 3, Text: "new"}
	room := &Room{pendingInstructions: []connectorchat.Instruction{current}}
	for _, shown := range []connectorchat.Instruction{
		{ChannelID: "chn_a", Revision: 2, Text: "old"},
		{ChannelID: "chn_a", Revision: 3, Text: "wrong text"},
		{ChannelID: "chn_b", Revision: 3, Text: "new"},
	} {
		if count := room.ConsumePresentedInstructions([]connectorchat.Instruction{shown}); count != 0 {
			t.Fatal(count)
		}
	}
	if got := room.PendingInstructionUpdates(); !reflect.DeepEqual(got, []connectorchat.Instruction{current}) {
		t.Fatal(got)
	}
	room.mu.Lock()
	room.closed = true
	room.mu.Unlock()
	if count := room.ConsumePresentedInstructions([]connectorchat.Instruction{current}); count != 0 || room.PendingInstructionUpdates() != nil {
		t.Fatal("retired room presented or consumed updates")
	}
	if !reflect.DeepEqual(room.pendingInstructions, []connectorchat.Instruction{current}) {
		t.Fatal("retirement erased unpresented state")
	}
}
