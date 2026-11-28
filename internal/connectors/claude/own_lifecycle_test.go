package claude

import (
	"context"
	"errors"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

type deliveryRoom struct {
	fakeRoom
	prompts        chan struct{}
	deliveryCancel context.CancelFunc
	deliveryDone   chan struct{}
}

func seededPrompts() chan struct{} {
	prompts := make(chan struct{}, 4)
	prompts <- struct{}{}
	return prompts
}
func newDeliveryRoomFor(subject, memberID string) *deliveryRoom {
	return &deliveryRoom{fakeRoom: fakeRoom{attachment: connectorchat.Attachment{AuthorityEpoch: 1, MemberID: memberID, NativeSubject: subject}, connected: true}, prompts: make(chan struct{}, 4)}
}

// Lifecycle fixtures model native intake and its accepting hook, independently
// of the room actor's scheduling policy (covered in localroom).
func newFixtureOwnPort(subject string, submitter TerminalSubmitter) (*ownDeliveryPort, error) {
	var port *ownDeliveryPort
	port = newOwnDeliveryPort(subject, "socket", func(ctx context.Context, prompt connectorchat.Prompt) error {
		if err := submitter.Submit(ctx, prompt.Text); err != nil {
			return err
		}
		port.observeNow(sessionEventInput{NativeSubject: subject, Event: "user_prompt_submit", Prompt: &prompt.Text})
		return nil
	})
	return port, nil
}

func newFixtureOwnConnector(ctx context.Context, subject string, factory RoomFactory, port *ownDeliveryPort) (*Connector, error) {
	connector, err := NewBYOCConnector(ctx, subject, factory)
	if err == nil {
		connector.ownPort = port
	}
	return connector, err
}

func (room *deliveryRoom) StartDelivery(port localroom.DeliveryPort) error {
	room.mu.Lock()
	defer room.mu.Unlock()
	if room.deliveryDone != nil {
		return errors.New("fixture delivery already started")
	}
	ctx, cancel := context.WithCancel(context.Background())
	room.deliveryCancel = cancel
	room.deliveryDone = make(chan struct{})
	go func() {
		defer close(room.deliveryDone)
		for {
			select {
			case <-ctx.Done():
				return
			case <-room.prompts:
				if ctx.Err() != nil {
					return
				}
				port.Submit(ctx, ownTestPrompt(), false)
			}
		}
	}()
	return nil
}

func (room *deliveryRoom) DeliveryChanged() {}

func (room *deliveryRoom) Close(ctx context.Context) error {
	room.mu.Lock()
	if room.closed == 0 {
		room.closed++
	}
	cancel, done := room.deliveryCancel, room.deliveryDone
	room.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done == nil {
		return nil
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestOwnDeliveryStartsOnceAndRejectsDetachedRoom(t *testing.T) {
	room := newDeliveryRoomFor(testSessionID, "mem_claude")
	port, _ := newFixtureOwnPort(testSessionID, &fakeTerminalSubmitter{})
	connector, err := newFixtureOwnConnector(context.Background(), testSessionID, func(context.Context, string) (Room, error) { return room, nil }, port)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connector.Close(context.Background()) })
	if _, err := connector.readyBYOC(); err != nil {
		t.Fatal(err)
	}
	if err := connector.startDeliveries(room); err != nil {
		t.Fatal(err)
	}
	if err := connector.startDeliveries(newDeliveryRoomFor(testSessionID, "mem_other")); err == nil {
		t.Fatal("detached room received a port")
	}
}
