package chat

import (
	"encoding/json"
	"errors"
	"sync"
	"testing"
)

func TestDeliveryGetListPaginationAndPublicProjection(t *testing.T) {
	room := newRoomFixture(t)
	recipient := mustAttachAgent(t, room, "delivery-list")
	mustAdvertiseMethod(t, room, recipient, "fixture.connector/queue", json.RawMessage(`{}`), maxMethodArguments)
	startSequence := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events")

	first := sendDeliveryMessage(t, room, recipient.Member.ID, "delivery-list-one")
	second := sendDeliveryMessage(t, room, recipient.Member.ID, "delivery-list-two")
	if len(first.Deliveries) != 1 || len(second.Deliveries) != 1 {
		t.Fatalf("initial deliveries = %#v, %#v", first.Deliveries, second.Deliveries)
	}
	loaded, err := room.repo.GetDelivery(room.ctx, first.Deliveries[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.ID != first.Deliveries[0].ID || loaded.CreationSequence < 1 ||
		loaded.MessageID != first.Message.ID || loaded.RecipientMemberID != recipient.Member.ID ||
		loaded.State != DeliveryPending || string(loaded.Arguments) != `{"request":"one"}` {
		t.Fatalf("loaded delivery = %#v", loaded)
	}

	page, err := room.repo.ListDeliveries(room.ctx, DeliveryFilter{Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Deliveries) != 1 || page.NextAfterCreationSequence == nil ||
		*page.NextAfterCreationSequence != page.Deliveries[0].CreationSequence ||
		page.ThroughCreationSequence != second.Deliveries[0].CreationSequence {
		t.Fatalf("first page = %#v", page)
	}
	last, err := room.repo.ListDeliveries(room.ctx, DeliveryFilter{
		AfterCreationSequence: *page.NextAfterCreationSequence,
		RecipientMemberID:     recipient.Member.ID,
		State:                 DeliveryPending,
		Limit:                 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(last.Deliveries) != 1 || last.Deliveries[0].ID != second.Deliveries[0].ID ||
		last.NextAfterCreationSequence != nil || last.ThroughCreationSequence != page.ThroughCreationSequence {
		t.Fatalf("final page = %#v", last)
	}

	empty, err := room.repo.ListDeliveries(room.ctx, DeliveryFilter{RecipientMemberID: room.boot.Human.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(empty.Deliveries) != 0 || empty.NextAfterCreationSequence != nil ||
		empty.ThroughCreationSequence != page.ThroughCreationSequence {
		t.Fatalf("filtered empty page = %#v", empty)
	}

	events, err := room.repo.ListPublicEvents(room.ctx, int64(startSequence), 10)
	if err != nil {
		t.Fatal(err)
	}
	var deliveryEvents int
	for _, event := range events.Events {
		if event.EventType != "delivery.created" {
			continue
		}
		deliveryEvents++
		if event.ResourceType != "delivery" || event.ResourceID == "" ||
			event.ResourceRevision == nil || *event.ResourceRevision != 1 {
			t.Fatalf("public delivery event = %#v", event)
		}
	}
	if deliveryEvents != 2 {
		t.Fatalf("public delivery event count = %d, page = %#v", deliveryEvents, events)
	}

	if _, err := room.repo.GetDelivery(room.ctx, "not-a-delivery"); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("invalid delivery ID = %v", err)
	}
	if _, err := room.repo.ListDeliveries(room.ctx, DeliveryFilter{AfterCreationSequence: page.ThroughCreationSequence + 1}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("future creation cursor = %v", err)
	}
}

func TestDeliveryListUsesCapturedWatermarkSnapshot(t *testing.T) {
	reached := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	room := newRoomFixtureWithConfig(t, Config{DeliveryListAfterWatermark: func() {
		once.Do(func() {
			close(reached)
			<-release
		})
	}})
	recipient := mustAttachAgent(t, room, "delivery-watermark")
	mustAdvertiseMethod(t, room, recipient, "fixture.connector/queue", json.RawMessage(`{}`), maxMethodArguments)
	first := sendDeliveryMessage(t, room, recipient.Member.ID, "watermark-one")

	type listResult struct {
		page DeliveryPage
		err  error
	}
	result := make(chan listResult, 1)
	go func() {
		page, err := room.repo.ListDeliveries(room.ctx, DeliveryFilter{})
		result <- listResult{page: page, err: err}
	}()
	<-reached
	second := sendDeliveryMessage(t, room, recipient.Member.ID, "watermark-two")
	close(release)
	listed := <-result
	if listed.err != nil {
		t.Fatal(listed.err)
	}
	if len(listed.page.Deliveries) != 1 || listed.page.Deliveries[0].ID != first.Deliveries[0].ID ||
		listed.page.ThroughCreationSequence != first.Deliveries[0].CreationSequence ||
		listed.page.NextAfterCreationSequence != nil {
		t.Fatalf("captured page = %#v", listed.page)
	}
	poll, err := room.repo.ListDeliveries(room.ctx, DeliveryFilter{
		AfterCreationSequence: listed.page.ThroughCreationSequence,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(poll.Deliveries) != 1 || poll.Deliveries[0].ID != second.Deliveries[0].ID ||
		poll.ThroughCreationSequence != second.Deliveries[0].CreationSequence {
		t.Fatalf("poll after captured watermark = %#v", poll)
	}
}

func sendDeliveryMessage(t *testing.T, room *roomFixture, recipientID, key string) SendMessageResult {
	t.Helper()
	request := basicMessageRequest(room, key, []string{recipientID})
	request.Method = DeliveryMethod{
		ID: "fixture.connector/queue", ContractVersion: 1,
		Arguments: json.RawMessage(`{"request":"` + key[len(key)-3:] + `"}`),
	}
	result, err := room.repo.SendMessage(room.ctx, room.actor, request)
	if err != nil {
		t.Fatal(err)
	}
	return result
}
