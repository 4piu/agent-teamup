package localroom

import (
	"context"
	"errors"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"io"
	"strings"
	"testing"
	"time"
)

func TestCodexReadServerEventsAcceptsBoundedLargeSnapshotAndMultilineData(t *testing.T) {
	large := strings.Repeat("x", 2<<20)
	stream := "event: live.snapshot\ndata: " + large + "\n\n" +
		"id: 7\nevent: durable.event\ndata: {\"event_type\":\ndata: \"message.accepted\"}\n\n"
	var events []serverEvent
	if err := readServerEvents(strings.NewReader(stream), func(event serverEvent) error {
		events = append(events, event)
		return nil
	}); !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	if len(events) != 2 || len(events[0].data) != len(large) ||
		events[1].id != "7" || events[1].data != "{\"event_type\":\n\"message.accepted\"}" {
		t.Fatalf("events = %#v", events)
	}
}

func TestCodexObserveEventAdvancesOnlyValidProcessedCursor(t *testing.T) {
	room := &Room{eventCursor: 5, cursorSet: true}
	if err := room.observeEvent(context.Background(), room.currentSession(), serverEvent{
		id: "6", kind: "durable.event", data: `{"event_type":"message.accepted"}`,
	}); err != nil {
		t.Fatal(err)
	}
	if room.eventCursor != 6 {
		t.Fatalf("cursor = %d", room.eventCursor)
	}
	for _, event := range []serverEvent{
		{id: "07", kind: "durable.cursor", data: `{}`},
		{id: "8", kind: "durable.event", data: `{}`},
		{id: "9", kind: "durable.event", data: `{`},
	} {
		if err := room.observeEvent(context.Background(), room.currentSession(), event); err == nil {
			t.Fatalf("invalid event succeeded: %#v", event)
		}
		if room.eventCursor != 6 {
			t.Fatalf("invalid event advanced cursor to %d", room.eventCursor)
		}
	}
}

func TestLiveSnapshotResetReplacesMembersAndSetsExactCursor(t *testing.T) {
	room := &Room{session: session{generation: 3}, eventCursor: 4, cursorSet: true}
	room.contextSnapshot.Members = []connectorchat.Member{{ID: "mem_old"}}
	event := serverEvent{id: "9", kind: "live.snapshot", data: `{"members":[{"id":"mem_new"}],"runtime":{"state":"ready"},"cursor_reset":true,"cursor":9}`}
	if err := room.observeEvent(context.Background(), session{generation: 3}, event); err != nil {
		t.Fatal(err)
	}
	if room.eventCursor != 9 || len(room.contextSnapshot.Members) != 1 || room.contextSnapshot.Members[0].ID != "mem_new" {
		t.Fatalf("cursor=%d members=%+v", room.eventCursor, room.contextSnapshot.Members)
	}
}

func TestLiveSnapshotWithoutResetReplacesMembersKeepsCursorAndWakesDelivery(t *testing.T) {
	room := &Room{ctx: context.Background(), fenced: make(chan struct{}), session: session{generation: 3}, eventCursor: 4, cursorSet: true}
	actor := &deliveryActor{room: room, events: make(chan deliveryEvent, 1)}
	room.delivery = actor
	room.contextSnapshot.Members = []connectorchat.Member{{ID: "mem_old"}}
	event := serverEvent{id: "4", kind: "live.snapshot", data: `{"members":[{"id":"mem_new"}],"runtime":{"state":"ready"},"cursor_reset":false}`}
	if err := room.observeEvent(context.Background(), session{generation: 3}, event); err != nil {
		t.Fatal(err)
	}
	if room.eventCursor != 4 || len(room.contextSnapshot.Members) != 1 || room.contextSnapshot.Members[0].ID != "mem_new" {
		t.Fatalf("cursor=%d members=%+v", room.eventCursor, room.contextSnapshot.Members)
	}
	if e := <-actor.events; e.kind != "state" {
		t.Fatalf("woke delivery with %q", e.kind)
	}
}

func TestLiveSnapshotRefusesBadShapes(t *testing.T) {
	for _, data := range []struct{ id, body string }{
		{"4", `{"members":[],"cursor_reset":false,"cursor":4}`},
		{"4", `{"members":[],"cursor_reset":true}`},
		{"4", `{"members":[],"cursor_reset":true,"cursor":5}`},
		{"x", `{"members":[],"cursor_reset":false}`},
		{"4", `{`},
	} {
		room := &Room{session: session{generation: 3}, eventCursor: 4, cursorSet: true}
		room.contextSnapshot.Members = []connectorchat.Member{{ID: "mem_old"}}
		if err := room.observeEvent(context.Background(), session{generation: 3}, serverEvent{id: data.id, kind: "live.snapshot", data: data.body}); err == nil {
			t.Errorf("accepted %q", data.body)
		}
		if room.eventCursor != 4 || room.contextSnapshot.Members[0].ID != "mem_old" {
			t.Errorf("bad shape %q changed state", data.body)
		}
	}
}

func TestConnectionClosedReplacementFencesWithoutReconnect(t *testing.T) {
	room := &Room{session: session{generation: 3}, fenced: make(chan struct{}), connectionState: connectionConnected, connected: true, eventsConnected: true, eventsGeneration: 3}
	err := room.observeEvent(context.Background(), session{generation: 3}, serverEvent{
		kind: "connection.closed", data: `{"reason":"replaced"}`,
	})
	if err == nil || err.Error() != "Another connection took over this member." {
		t.Fatalf("replacement = %v", err)
	}
	if !room.closed || room.terminal == nil {
		t.Fatal("replacement did not permanently fence the old connector")
	}
}

func TestEventReconnectDelayDoublesToCap(t *testing.T) {
	room := &Room{}
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second, 30 * time.Second}
	for index, expected := range want {
		if got := room.nextConnectionBackoff(); got != expected {
			t.Fatalf("attempt %d delay=%s want=%s", index+1, got, expected)
		}
	}
}

func TestCodexInstructionChangesIncludeUpdatesAndRemovalInStableOrder(t *testing.T) {
	room := &Room{attachment: connectorchat.Attachment{Instructions: []connectorchat.Instruction{
		{ChannelID: "chn_one", Text: "old one", Revision: 1},
		{ChannelID: "chn_two", Text: "old two", Revision: 2},
	}}}
	current := []connectorchat.Instruction{{ChannelID: "chn_one", Text: "new one", Revision: 3}}
	room.recordInstructionChangesLocked(current)
	room.attachment.Instructions = current
	updates := room.TakeInstructionUpdates()
	if len(updates) != 2 || updates[0].ChannelID != "chn_one" || updates[0].Revision != 3 || updates[0].Removed ||
		updates[1].ChannelID != "chn_two" || !updates[1].Removed || updates[1].Text != "" {
		t.Fatalf("updates = %#v", updates)
	}
	room.recordInstructionChangesLocked(current)
	if updates := room.TakeInstructionUpdates(); len(updates) != 0 {
		t.Fatalf("unchanged instructions were announced: %#v", updates)
	}
}

func TestCodexAttachSnapshotAndPendingClearAreAtomic(t *testing.T) {
	room := &Room{
		attachment:          connectorchat.Attachment{Instructions: []connectorchat.Instruction{{ChannelID: "chn_global", Text: "current", Revision: 2}}},
		pendingInstructions: []connectorchat.Instruction{{ChannelID: "chn_global", Text: "current", Revision: 2}},
	}
	attachment := room.AcknowledgeInitialInstructions()
	if len(attachment.Instructions) != 1 || attachment.Instructions[0].Text != "current" ||
		len(room.TakeInstructionUpdates()) != 0 {
		t.Fatalf("attachment = %#v pending = %#v", attachment, room.pendingInstructions)
	}
}
