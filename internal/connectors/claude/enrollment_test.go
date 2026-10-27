package claude

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

func TestUnjoinedConversationGetsHintAndQuietHooks(t *testing.T) {
	factory := &countingFactory{err: fmt.Errorf("bootstrap refused: %w", localroom.ErrNotEnrolled)}
	connector, err := NewBYOCConnector(context.Background(), testSessionID, factory.build)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connector.Close(context.Background()) })

	_, _, err = connector.send(context.Background(), nil, connectorchat.SendRequest{IdempotencyKey: "k", ChannelID: "chn", RecipientMemberIDs: []string{"mem"}, Text: "x"})
	if !errors.Is(err, localroom.ErrNotEnrolled) || !strings.Contains(err.Error(), "has not joined the Teamup room") {
		t.Fatalf("send from an unjoined conversation = %v", err)
	}
	for _, event := range []string{"user_prompt_submit", "pre_tool_use", "stop"} {
		_, output, err := connector.sessionEvent(context.Background(), nil, sessionEventInput{NativeSubject: testSessionID, Event: event})
		if err != nil || output.Observed {
			t.Fatalf("hook %s for an unjoined conversation = %#v, %v; want a quiet no-op", event, output, err)
		}
	}
	if n := factory.count(); n != 1 {
		t.Fatalf("server asked %d times within the refusal window, want 1", n)
	}
	// After the window the server is asked again (the conversation may have
	// explicitly joined through another connector instance).
	connector.mu.Lock()
	connector.refusalUntil = time.Now().Add(-time.Second)
	connector.mu.Unlock()
	if _, _, err := connector.history(context.Background(), nil, connectorchat.HistoryRequest{}); !errors.Is(err, localroom.ErrNotEnrolled) {
		t.Fatalf("history after the window = %v", err)
	}
	if n := factory.count(); n != 2 {
		t.Fatalf("server asked %d times, want 2 after the window", n)
	}
}

func TestDismissedAndManagedRefusalsAreExplained(t *testing.T) {
	for _, test := range []struct {
		cause error
		text  string
	}{{localroom.ErrMemberDismissed, connectorchat.DismissedMembershipHint}, {localroom.ErrManagedOwned, "under managed control"}} {
		factory := &countingFactory{err: test.cause}
		connector, err := NewBYOCConnector(context.Background(), testSessionID, factory.build)
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = connector.roomSnapshot(context.Background(), nil, connectorchat.SnapshotRequest{})
		if !errors.Is(err, test.cause) || !strings.Contains(err.Error(), test.text) {
			t.Fatalf("refusal %v explained as %v", test.cause, err)
		}
		_ = connector.Close(context.Background())
	}
}

// fencingRoom is a delivery room that can fence itself like localroom.
type fencingRoom struct {
	*deliveryRoom
	fenced chan struct{}
	cause  error
}

type blockingMailboxFencingRoom struct {
	*fencingRoom
	entered chan struct{}
	release chan struct{}
}

func (room *blockingMailboxFencingRoom) Mailbox(ctx context.Context, request connectorchat.MailboxRequest) (connectorchat.MailboxPage, error) {
	close(room.entered)
	select {
	case <-ctx.Done():
		return connectorchat.MailboxPage{}, ctx.Err()
	case <-room.release:
		return room.fencingRoom.Mailbox(ctx, request)
	}
}

func (room *fencingRoom) Fenced() <-chan struct{} { return room.fenced }
func (room *fencingRoom) TerminalCause() error    { return room.cause }

func TestTerminalFenceStopsPumpAndBlocksANewOneUntilItDrains(t *testing.T) {
	submitter := &stuckSubmitter{entered: make(chan context.Context, 2), release: make(chan struct{})}
	driver, err := NewSessionMessageDriver(testSessionID, submitter)
	if err != nil {
		t.Fatal(err)
	}
	first := &fencingRoom{deliveryRoom: &deliveryRoom{fakeRoom: *byocRoom(), wakes: seededWakes(), generation: 1}, fenced: make(chan struct{})}
	factory := &countingFactory{room: first}
	connector, err := NewBYOCConnectorWithSessionMessage(context.Background(), testSessionID, factory.build, driver)
	if err != nil {
		t.Fatal(err)
	}
	connector.diagnostics = &lockedLog{}
	t.Cleanup(func() {
		submitter.unblock()
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = connector.Close(closeCtx)
		cancel()
		drained := make(chan struct{})
		go func() { connector.deliverWG.Wait(); close(drained) }()
		select {
		case <-drained:
		case <-time.After(5 * time.Second):
			t.Error("pump did not drain")
		}
	})
	if _, err := connector.readyBYOC(); err != nil {
		t.Fatal(err)
	}
	pumpCtx := submitter.waitEntered(t)

	// The room fences itself after a terminal outcome (the member was dismissed).
	first.cause = localroom.ErrMemberDismissed
	close(first.fenced)
	select {
	case <-pumpCtx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the pump was not cancelled when its room fenced itself")
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		room, _, pumping := connectorState(connector)
		if room == nil && !pumping && closedCount(first.deliveryRoom) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("fenced room not retired: room=%v pumping=%t closed=%d", room, pumping, closedCount(first.deliveryRoom))
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, _, err := connector.send(context.Background(), nil, connectorchat.SendRequest{IdempotencyKey: "k", ChannelID: "chn", RecipientMemberIDs: []string{"mem"}, Text: "x"}); !errors.Is(err, localroom.ErrMemberDismissed) {
		t.Fatalf("use after the fence = %v; want the explained refusal", err)
	}
	if n := factory.count(); n != 1 {
		t.Fatalf("server asked %d times during the refusal window, want 1", n)
	}

	// Suppose the member is joined again: the old pump is still stuck in its
	// native call, so no second pump may start until it has drained.
	second := &fencingRoom{deliveryRoom: &deliveryRoom{fakeRoom: *byocRoom(), wakes: seededWakes(), generation: 1}, fenced: make(chan struct{})}
	factory.mu.Lock()
	factory.room = second
	factory.mu.Unlock()
	connector.mu.Lock()
	connector.refusal = nil
	connector.mu.Unlock()
	if _, err := connector.readyBYOC(); err == nil || !strings.Contains(err.Error(), "still stopping") {
		t.Fatalf("a new pump started while the fenced one was still running: %v", err)
	}
	// The undeliverable second attachment is detached and closed, not kept.
	if room, _, _ := connectorState(connector); room != nil || closedCount(second.deliveryRoom) == 0 {
		t.Fatalf("attachment without a pump retained: room=%v closed=%d", room, closedCount(second.deliveryRoom))
	}
	third := &fencingRoom{deliveryRoom: &deliveryRoom{fakeRoom: *byocRoom(), wakes: seededWakes(), generation: 1}, fenced: make(chan struct{})}
	factory.mu.Lock()
	factory.room = third
	factory.mu.Unlock()
	submitter.unblock()
	deadline = time.Now().Add(5 * time.Second)
	for {
		if _, err := connector.readyBYOC(); err == nil {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("pump never restarted after the old one drained: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func newFencingPullRoom() *fencingRoom {
	return &fencingRoom{deliveryRoom: &deliveryRoom{fakeRoom: *byocRoom(), wakes: seededWakes(), generation: 1}, fenced: make(chan struct{})}
}

func TestPullOnlyRoomIsRetiredWhenItFencesItself(t *testing.T) {
	first := newFencingPullRoom()
	factory := &countingFactory{room: first}
	connector, err := NewBYOCConnector(context.Background(), testSessionID, factory.build)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connector.Close(context.Background()) })
	if _, err := connector.readyBYOC(); err != nil {
		t.Fatal(err)
	}
	first.cause = localroom.ErrMemberDismissed
	close(first.fenced)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if room, _, _ := connectorState(connector); room == nil && closedCount(first.deliveryRoom) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("pull-only connector retained a terminally fenced attachment")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, _, err := connector.send(context.Background(), nil, connectorchat.SendRequest{IdempotencyKey: "k", ChannelID: "chn", RecipientMemberIDs: []string{"mem"}, Text: "x"}); !errors.Is(err, localroom.ErrMemberDismissed) || !strings.Contains(err.Error(), connectorchat.DismissedMembershipHint) {
		t.Fatalf("use after the fence = %v", err)
	}
	if n := factory.count(); n != 1 {
		t.Fatalf("server asked %d times during the refusal window", n)
	}
	// Dismissal is permanent for this incarnation, even after an old TTL.
	factory.mu.Lock()
	factory.room = newFencingPullRoom()
	factory.mu.Unlock()
	connector.mu.Lock()
	permanent := connector.refusalUntil.IsZero()
	connector.mu.Unlock()
	if !permanent {
		t.Fatal("dismissal refusal has an expiring TTL")
	}
	if _, err := connector.readyBYOC(); !errors.Is(err, localroom.ErrMemberDismissed) {
		t.Fatalf("dismissal after the refusal window = %v", err)
	}
	if n := factory.count(); n != 1 {
		t.Fatalf("dismissed incarnation reattached %d times", n)
	}
}

func TestReplacedFenceIsPermanentForLaterTools(t *testing.T) {
	first := newFencingPullRoom()
	factory := &countingFactory{room: first}
	connector, err := NewBYOCConnector(context.Background(), testSessionID, factory.build)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connector.Close(context.Background()) })
	if _, err := connector.readyBYOC(); err != nil {
		t.Fatal(err)
	}
	first.cause = localroom.ErrReplaced
	close(first.fenced)
	deadline := time.Now().Add(5 * time.Second)
	for room, _, _ := connectorState(connector); room != nil; room, _, _ = connectorState(connector) {
		if time.Now().After(deadline) {
			t.Fatal("replaced room was not retired")
		}
		time.Sleep(10 * time.Millisecond)
	}
	for i := 0; i < 2; i++ {
		_, _, err := connector.inbox(context.Background(), nil, connectorchat.MailboxRequest{})
		if !errors.Is(err, localroom.ErrReplaced) || !strings.Contains(err.Error(), localroom.ErrReplaced.Error()) {
			t.Fatalf("tool after replacement = %v", err)
		}
	}
	if n := factory.count(); n != 1 {
		t.Fatalf("replaced connector rebound %d times", n)
	}
}

func TestInFlightToolReturnsReplacedFence(t *testing.T) {
	room := &blockingMailboxFencingRoom{fencingRoom: newFencingPullRoom(), entered: make(chan struct{}), release: make(chan struct{})}
	factory := &countingFactory{room: room}
	connector, err := NewBYOCConnector(context.Background(), testSessionID, factory.build)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connector.Close(context.Background()) })
	result := make(chan error, 1)
	go func() {
		_, _, err := connector.inbox(context.Background(), nil, connectorchat.MailboxRequest{})
		result <- err
	}()
	<-room.entered
	room.cause = localroom.ErrReplaced
	close(room.fenced)
	close(room.release)
	if err := <-result; !errors.Is(err, localroom.ErrReplaced) || !strings.Contains(err.Error(), localroom.ErrReplaced.Error()) {
		t.Fatalf("in-flight tool after replacement = %v", err)
	}
}

func TestAlreadyFencedRoomIsNeverReportedReady(t *testing.T) {
	room := newFencingPullRoom()
	room.cause = localroom.ErrNotEnrolled
	close(room.fenced)
	factory := &countingFactory{room: room}
	connector, err := NewBYOCConnector(context.Background(), testSessionID, factory.build)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connector.Close(context.Background()) })
	if _, err := connector.readyBYOC(); !errors.Is(err, localroom.ErrNotEnrolled) {
		t.Fatalf("readiness of a fenced room = %v", err)
	}
	// Synchronous: no scheduled watcher is needed for the rejection.
	if current, _, _ := connectorState(connector); current != nil {
		t.Fatal("fenced room stayed attached after readiness rejected it")
	}
}

func TestAbandonKeepsAnAttachmentWhosePumpAnotherPathStarted(t *testing.T) {
	connector, room, submitter := stuckPumpConnector(t)
	_ = submitter.waitEntered(t)
	cause := errors.New("late pump failure")
	if err := connector.abandonUnpumped(room, cause); err != cause {
		t.Fatalf("abandon = %v", err)
	}
	if current, _, pumping := connectorState(connector); current != Room(room) || !pumping || closedCount(room) != 0 {
		t.Fatalf("a pumping attachment was abandoned: current=%v pumping=%t closed=%d", current, pumping, closedCount(room))
	}
}

// ackCountingRoom records consumption of its initial instructions.
type ackCountingRoom struct {
	*fencingRoom
	mu    sync.Mutex
	acked int
}

func (room *ackCountingRoom) AcknowledgeInitialInstructions() connectorchat.Attachment {
	room.mu.Lock()
	room.acked++
	room.mu.Unlock()
	return room.fencingRoom.Attachment()
}

func (room *ackCountingRoom) ackCount() int {
	room.mu.Lock()
	defer room.mu.Unlock()
	return room.acked
}

func TestFailedAttachKeepsInitialInstructions(t *testing.T) {
	submitter := &stuckSubmitter{entered: make(chan context.Context, 2), release: make(chan struct{})}
	driver, err := NewSessionMessageDriver(testSessionID, submitter)
	if err != nil {
		t.Fatal(err)
	}
	first := newFencingPullRoom()
	factory := &countingFactory{room: first}
	connector, err := NewBYOCConnectorWithSessionMessage(context.Background(), testSessionID, factory.build, driver)
	if err != nil {
		t.Fatal(err)
	}
	connector.diagnostics = &lockedLog{}
	t.Cleanup(func() {
		submitter.unblock()
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = connector.Close(closeCtx)
		cancel()
	})
	if _, err := connector.readyBYOC(); err != nil {
		t.Fatal(err)
	}
	_ = submitter.waitEntered(t)
	first.cause = localroom.ErrMemberDismissed
	close(first.fenced)
	deadline := time.Now().Add(5 * time.Second)
	for room, _, _ := connectorState(connector); room != nil; room, _, _ = connectorState(connector) {
		if time.Now().After(deadline) {
			t.Fatal("fenced room not retired")
		}
		time.Sleep(10 * time.Millisecond)
	}
	instructions := []connectorchat.Instruction{{ChannelID: "chn", Text: "Be precise.", Revision: 1}}
	failed := &ackCountingRoom{fencingRoom: newFencingPullRoom()}
	failed.attachment.Instructions = instructions
	factory.mu.Lock()
	factory.room = failed
	factory.mu.Unlock()
	connector.mu.Lock()
	connector.refusal = nil
	connector.mu.Unlock()
	if _, _, err := connector.attach(context.Background(), nil, attachInput{}); err == nil || !strings.Contains(err.Error(), "still stopping") {
		t.Fatalf("attach while the old pump drains = %v", err)
	}
	if n := failed.ackCount(); n != 0 {
		t.Fatalf("failed attach consumed the initial instructions (%d)", n)
	}
	if closedCount(failed.deliveryRoom) == 0 {
		t.Fatal("the failed attachment was not closed")
	}
	// A closed room is never reopened: the next attach gets a fresh room,
	// whose initial context comes from the retained channel settings.
	connector.mu.Lock()
	oldPump := connector.pumpDone
	connector.mu.Unlock()
	submitter.unblock()
	select {
	case <-oldPump:
	case <-time.After(5 * time.Second):
		t.Fatal("the fenced pump did not drain")
	}
	fresh := &ackCountingRoom{fencingRoom: newFencingPullRoom()}
	fresh.attachment.Instructions = instructions
	factory.mu.Lock()
	factory.room = fresh
	factory.mu.Unlock()
	result, _, err := connector.attach(context.Background(), nil, attachInput{})
	if err != nil {
		t.Fatalf("attach after drain = %v", err)
	}
	// Attach reports identity only and drains nothing: instructions reach
	// the model through the size-gated decoration of results.
	if result == nil || len(result.Content) != 1 || fresh.ackCount() != 0 || failed.ackCount() != 0 || closedCount(fresh.deliveryRoom) != 0 {
		t.Fatalf("successful attach result=%#v fresh acked=%d failed acked=%d fresh closed=%d", result, fresh.ackCount(), failed.ackCount(), closedCount(fresh.deliveryRoom))
	}
}

func TestLateOldRoomCallbackCannotChangeTheCurrentAttachment(t *testing.T) {
	old := newFencingPullRoom()
	factory := &countingFactory{room: old}
	connector, err := NewBYOCConnector(context.Background(), testSessionID, factory.build)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connector.Close(context.Background()) })
	if _, err := connector.readyBYOC(); err != nil {
		t.Fatal(err)
	}
	old.cause = localroom.ErrMemberDismissed
	close(old.fenced)
	deadline := time.Now().Add(5 * time.Second)
	for closedCount(old.deliveryRoom) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("watcher did not retire the old room")
		}
		time.Sleep(10 * time.Millisecond)
	}
	current := newFencingPullRoom()
	factory.mu.Lock()
	factory.room = current
	factory.mu.Unlock()
	connector.mu.Lock()
	connector.refusal = nil
	connector.mu.Unlock()
	if _, err := connector.readyBYOC(); err != nil {
		t.Fatal(err)
	}
	// A late readiness commit for the old, fenced room.
	if err := connector.commitAttachment(old); err == nil {
		t.Fatal("late commit of the old room succeeded")
	}
	connector.mu.Lock()
	retained, refusal := connector.room == Room(current), connector.refusal
	connector.mu.Unlock()
	if !retained || refusal != nil {
		t.Fatalf("old fenced call changed current state: retained=%t refusal=%v", retained, refusal)
	}
	if n := closedCount(old.deliveryRoom); n != 1 {
		t.Fatalf("old room retired %d times, want exactly once (by its watcher)", n)
	}
	if closedCount(current.deliveryRoom) != 0 {
		t.Fatal("the current room was closed by the old room's callback")
	}
}

func TestManagedReplacementCannotUseThePreviousOnboarding(t *testing.T) {
	old := newFencingPullRoom()
	factory := &countingFactory{room: old}
	connector, err := NewManagedConnector(context.Background(), testSessionID, factory.build)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connector.Close(context.Background()) })
	if _, _, err := connector.attach(context.Background(), nil, attachInput{NativeSubject: ptr(testSessionID)}); err != nil {
		t.Fatal(err)
	}
	if _, onboarded, _ := connectorState(connector); !onboarded {
		t.Fatal("managed attach did not onboard")
	}
	old.cause = localroom.ErrManagedOwned
	close(old.fenced)
	deadline := time.Now().Add(5 * time.Second)
	for room, _, _ := connectorState(connector); room != nil; room, _, _ = connectorState(connector) {
		if time.Now().After(deadline) {
			t.Fatal("managed room not retired")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, onboarded, _ := connectorState(connector); onboarded {
		t.Fatal("terminal detach retained the previous managed room's onboarding flag")
	}
	// A replacement is bound but its attach did not complete.
	factory.mu.Lock()
	factory.room = newFencingPullRoom()
	factory.mu.Unlock()
	connector.mu.Lock()
	connector.refusal = nil
	connector.mu.Unlock()
	if _, err := connector.bind(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := connector.roomSnapshot(context.Background(), nil, connectorchat.SnapshotRequest{}); err == nil {
		t.Fatal("replacement used room tools through the previous room's onboarding")
	}
}

func TestSessionEventPumpStartFailureAbandonsTheAttachment(t *testing.T) {
	driver, err := NewCompatibilityDriver(testSessionID, &fakeTerminalSubmitter{})
	if err != nil {
		t.Fatal(err)
	}
	room := byocRoom() // cannot receive wake-ups, so the pump cannot start
	connector, err := NewBYOCConnectorWithCompatibility(context.Background(), testSessionID,
		func(context.Context, string) (Room, error) { return room, nil }, driver)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connector.Close(context.Background()) })
	_, _, err = connector.sessionEvent(context.Background(), nil, sessionEventInput{NativeSubject: testSessionID, Event: "stop"})
	if err == nil || !strings.Contains(err.Error(), "mailbox wake-ups") {
		t.Fatalf("hook with a failing pump start = %v", err)
	}
	if current, _, _ := connectorState(connector); current != nil {
		t.Fatal("hook left an attachment without its pump")
	}
	room.mu.Lock()
	closed := room.closed
	room.mu.Unlock()
	if closed == 0 {
		t.Fatal("the undeliverable attachment was not closed")
	}
}

func ptr(value string) *string { return &value }

// Defense in depth: detaching a room that is no longer current changes no
// connector state, even if a future caller skips its own currency check.
func TestDetachOfANonCurrentRoomChangesNothing(t *testing.T) {
	current := newFencingPullRoom()
	connector, err := NewBYOCConnector(context.Background(), testSessionID, func(context.Context, string) (Room, error) { return current, nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connector.Close(context.Background()) })
	if _, err := connector.readyBYOC(); err != nil {
		t.Fatal(err)
	}
	connector.mu.Lock()
	deliver, explained := connector.detachFencedLocked(newFencingPullRoom(), localroom.ErrMemberDismissed)
	retained, refusal, stop := connector.room == Room(current), connector.refusal, connector.roomStop
	connector.mu.Unlock()
	if deliver != nil || !errors.Is(explained, localroom.ErrMemberDismissed) || !retained || refusal != nil || stop == nil {
		t.Fatalf("non-current detach changed state: retained=%t refusal=%v stop=%v", retained, refusal, stop != nil)
	}
}
