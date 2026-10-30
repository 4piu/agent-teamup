package chat

import (
	"fmt"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/settings"
)

// A send admitted before the mailbox cutover has no entries. Its exact replay
// stays "not tracked": no entries are backfilled (M1 wire §2).

// A full read is whole even when the configured limit was later lowered
// below the stored message (P-9 whole-item path; HTTP documents carry no
// budget).
func TestFullReadIsWholeAboveLoweredLimit(t *testing.T) {
	room := newRoomFixture(t)
	request := basicMessageRequest(room, "large-before-lowering", []string{room.boot.Human.ID})
	request.ContentText = strings.Repeat("x", 10000)
	sent := mustSend(t, room, request)
	lowered := settings.Defaults()
	lowered.MaxMessageBytes = 1024
	lowered.LandMessageBytes = 512
	lowered.MaxToolResultBytes = 8192
	lowered.MaxMessageAttachments = 1
	reopened, err := New(room.ctx, room.store, room.sessions, Config{Clock: room.clock, Settings: &lowered})
	if err != nil {
		t.Fatal(err)
	}
	message, err := reopened.GetMessageFor(room.ctx, EventViewer{}, sent.Message.ID)
	if err != nil || len(message.ContentText) != 10000 {
		t.Fatalf("full read under lowered limit = %d bytes, %v", len(message.ContentText), err)
	}
	page, err := reopened.ListInbox(room.ctx, room.boot.Human.ID, InboxFilter{})
	if err != nil || len(page.Messages) != 1 || len(page.Messages[0].ContentText) != 10000 {
		t.Fatalf("inbox under lowered limit = %#v, %v", page, err)
	}
}

func TestInboxCompleteUsesNewDefaultAndPreservesExplicitExcerpt(t *testing.T) {
	room := newRoomFixture(t)
	for i, size := range []int{2048, 2049} {
		request := basicMessageRequest(room, fmt.Sprintf("default-excerpt-%d", i), []string{room.boot.Human.ID})
		request.ContentText = strings.Repeat("x", size)
		mustSend(t, room, request)
	}
	page, err := room.repo.ListInbox(room.ctx, room.boot.Human.ID, InboxFilter{})
	if err != nil || len(page.Messages) != 2 || page.Messages[0].Complete == nil || !*page.Messages[0].Complete || page.Messages[1].Complete == nil || *page.Messages[1].Complete {
		t.Fatalf("default completeness = %#v, %v", page.Messages, err)
	}

	explicit := settings.Defaults()
	explicit.ExcerptBytes = 512
	reopened, err := New(room.ctx, room.store, room.sessions, Config{Clock: room.clock, Settings: &explicit})
	if err != nil {
		t.Fatal(err)
	}
	page, err = reopened.ListInbox(room.ctx, room.boot.Human.ID, InboxFilter{})
	if err != nil || page.Messages[0].Complete == nil || *page.Messages[0].Complete {
		t.Fatalf("explicit completeness = %#v, %v", page.Messages, err)
	}
}
