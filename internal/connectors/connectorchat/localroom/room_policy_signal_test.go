package localroom

import (
	"context"
	"errors"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"net/http"
	"testing"
	"time"
)

func TestRoomPolicyLocalSignalCoalescesClearAndDoesNotConsume(t *testing.T) {
	room := testRoom(&http.Client{})
	for _, next := range []int64{1, 2, 3} {
		text := "updated"
		if next == 3 {
			text = ""
		}
		if err := room.applyContext(policySnapshot(next, text), 1); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	latest, err := room.WaitRoomInstructionsChange(ctx)
	if err != nil || latest.Instructions.Revision != 3 || latest.Instructions.Text != "" || !room.IsCurrentRoomInstructions(latest) || room.PendingRoomInstructions() == nil {
		t.Fatalf("latest=%+v err=%v", latest, err)
	}
	// Unchanged refreshes neither re-signal nor consume the still-pending clear.
	if err := room.applyContext(policySnapshot(3, ""), 1); err != nil {
		t.Fatal(err)
	}
	cancelled, stop := context.WithCancel(context.Background())
	stop()
	if _, err := room.WaitRoomInstructionsChange(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if len(room.roomInstructionsReady) != 0 {
		t.Fatal("unchanged policy repeated its signal")
	}
	room.mu.Lock()
	room.connected = false
	room.mu.Unlock()
	if room.IsCurrentRoomInstructions(latest) {
		t.Fatal("offline policy eligible")
	}
	room.mu.Lock()
	room.connected = true
	room.connectionState = connectionConnected
	room.session.generation++
	room.mu.Unlock()
	if room.IsCurrentRoomInstructions(latest) {
		t.Fatal("old generation eligible")
	}
	room.Fence()
	if _, err := room.WaitRoomInstructionsChange(context.Background()); err == nil {
		t.Fatal("fenced wait stayed open")
	}
}
func TestRoomPolicyLocalSignalSkipsPresentedBodyAndResyncsGeneration(t *testing.T) {
	room := testRoom(&http.Client{})
	if err := room.applyContext(policySnapshot(1, "first"), 1); err != nil {
		t.Fatal(err)
	}
	shown := room.PendingRoomInstructions()
	room.ConsumePresentedRoomInstructions(shown)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := room.WaitRoomInstructionsChange(ctx); done <- err }()
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if room.IsCurrentRoomInstructions(shown) {
		t.Fatal("presented policy still eligible")
	}
	// Bootstrap the same pending policy on a successor session and emit only a
	// new generation token. The bootstrap itself does not present the body.
	if err := room.applyContext(policySnapshot(2, "pending"), 1); err != nil {
		t.Fatal(err)
	}
	select {
	case <-room.roomInstructionsReady:
	default:
	}
	response := connectorchat.BootstrapResponse{SessionHandle: "ses_successor"}
	response.Member.ID, response.Member.AuthorityEpoch = "mem_test", 1
	response.RoomInstructions = roomPolicyFixture(2, "pending")
	room.retireGeneration()
	if err := room.commitSession(&http.Client{}, response, policySnapshot(2, "pending"), room.currentSession()); err != nil {
		t.Fatal(err)
	}
	room.mu.Lock()
	room.connected = true
	room.connectionState = connectionConnected
	room.eventsConnected = true
	room.eventsGeneration = room.session.generation
	room.mu.Unlock()
	selected, err := room.WaitRoomInstructionsChange(context.Background())
	if err != nil || selected.SessionGeneration != 2 || !room.IsCurrentRoomInstructions(selected) {
		t.Fatalf("resync %+v %v", selected, err)
	}
}
