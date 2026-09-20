package codex

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestReadServerEventsAcceptsBoundedLargeSnapshotAndMultilineData(t *testing.T) {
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

func TestObserveEventAdvancesOnlyValidProcessedCursor(t *testing.T) {
	room := &localRoom{eventCursor: 5, cursorSet: true}
	if err := room.observeEvent(context.Background(), serverEvent{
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
		if err := room.observeEvent(context.Background(), event); err == nil {
			t.Fatalf("invalid event succeeded: %#v", event)
		}
		if room.eventCursor != 6 {
			t.Fatalf("invalid event advanced cursor to %d", room.eventCursor)
		}
	}
}

func TestInstructionChangesIncludeUpdatesAndRemovalInStableOrder(t *testing.T) {
	room := &localRoom{attachment: Attachment{Instructions: []Instruction{
		{ChannelID: "chn_one", Text: "old one", Revision: 1},
		{ChannelID: "chn_two", Text: "old two", Revision: 2},
	}}}
	current := []Instruction{{ChannelID: "chn_one", Text: "new one", Revision: 3}}
	room.recordInstructionChangesLocked(current)
	room.attachment.Instructions = current
	updates := room.takeInstructionUpdates()
	if len(updates) != 2 || updates[0].ChannelID != "chn_one" || updates[0].Revision != 3 || updates[0].Removed ||
		updates[1].ChannelID != "chn_two" || !updates[1].Removed || updates[1].Text != "" {
		t.Fatalf("updates = %#v", updates)
	}
	room.recordInstructionChangesLocked(current)
	if updates := room.takeInstructionUpdates(); len(updates) != 0 {
		t.Fatalf("unchanged instructions were announced: %#v", updates)
	}
}

func TestAttachSnapshotAndPendingClearAreAtomic(t *testing.T) {
	room := &localRoom{
		attachment:          Attachment{Instructions: []Instruction{{ChannelID: "chn_global", Text: "current", Revision: 2}}},
		pendingInstructions: []Instruction{{ChannelID: "chn_global", Text: "current", Revision: 2}},
	}
	attachment := room.attachmentAndAcknowledgeInstructions()
	if len(attachment.Instructions) != 1 || attachment.Instructions[0].Text != "current" ||
		len(room.takeInstructionUpdates()) != 0 {
		t.Fatalf("attachment = %#v pending = %#v", attachment, room.pendingInstructions)
	}
}
