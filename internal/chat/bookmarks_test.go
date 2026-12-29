package chat

import (
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"sort"
	"testing"
	"time"
)

func TestBookmarkPagesSeekPastHiddenRows(t *testing.T) {
	room := newRoomFixture(t)
	channel, err := room.repo.CreateChannel(room.ctx, room.actor, "hidden-bookmarks", "To be deleted", "")
	if err != nil {
		t.Fatal(err)
	}
	agent := mustAttachAgent(t, room, "bookmark-recipient")
	viewer := viewerFromActor(room.actor)
	random := rand.New(rand.NewPCG(68, 21))
	hidden := map[int]bool{0: true, 10: true, 20: true, 30: true, 40: true}
	var want []bookmarkPosition
	var hiddenID string
	for i := range 50 {
		request := basicMessageRequest(room, fmt.Sprintf("bookmark-%d", i), []string{agent.Member.ID})
		if hidden[i] {
			request.ChannelID = channel.ID
		}
		id := mustSend(t, room, request).Message.ID
		at := room.clock.Now()
		if got, err := room.repo.AddBookmark(room.ctx, room.actor, id); err != nil || !got.Equal(at) {
			t.Fatalf("add %s: %v, %v; want %v", id, got, err, at)
		}
		if hidden[i] {
			hiddenID = id
		} else {
			want = append(want, bookmarkPosition{atUS: at.UnixMicro(), messageID: id})
		}
		room.clock.Advance(time.Duration(random.IntN(2)) * time.Microsecond)
	}
	sort.Slice(want, func(i, j int) bool {
		if want[i].atUS == want[j].atUS {
			return want[i].messageID > want[j].messageID
		}
		return want[i].atUS > want[j].atUS
	})

	// Retain the rows after the hiding commit so a fast purge cannot mask
	// a visibility or pagination error.
	if _, err := room.store.DB().Exec("INSERT INTO channel_deletions VALUES(?,1)", channel.ID); err != nil {
		t.Fatal(err)
	}
	before := ""
	offset := 0
	for index, size := range []int{20, 20, 5} {
		page, err := room.repo.ListBookmarks(room.ctx, viewer, before, 20)
		if err != nil || len(page.Bookmarks) != size {
			t.Fatalf("page %d: %d rows, %v; want %d", index, len(page.Bookmarks), err, size)
		}
		for i, row := range page.Bookmarks {
			expected := want[offset+i]
			if !row.Message.Bookmarked || row.Message.ID != expected.messageID || row.BookmarkedAt.UnixMicro() != expected.atUS {
				t.Fatalf("page %d row %d: %s at %s, bookmarked=%t; want %v", index, i, row.Message.ID, row.BookmarkedAt, row.Message.Bookmarked, expected)
			}
		}
		offset += size
		if offset == len(want) {
			if page.NextBefore != nil {
				t.Fatalf("last page had a cursor: %q", *page.NextBefore)
			}
		} else {
			if page.NextBefore == nil {
				t.Fatal("missing older-page cursor")
			}
			before = *page.NextBefore
		}
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM message_bookmarks", 50)
	if _, err := room.repo.AddBookmark(room.ctx, room.actor, hiddenID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("add after hiding: %v", err)
	}
	if err := room.repo.RemoveBookmark(room.ctx, room.actor, hiddenID); err != nil {
		t.Fatalf("remove after hiding: %v", err)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM message_bookmarks", 49)
	if err := room.repo.purgeChannel(room.ctx, channel.ID); err != nil {
		t.Fatal(err)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM message_bookmarks", 45)
}

func TestBookmarkMutationRollsBackIfTargetingFails(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "bookmark-rollback")
	id := mustSend(t, room, basicMessageRequest(room, "bookmark-rollback", []string{agent.Member.ID})).Message.ID
	db := room.store.DB()
	blockTarget := func() {
		t.Helper()
		_, err := db.Exec(`CREATE TRIGGER fail_bookmark_target BEFORE UPDATE OF target_member_id ON durable_events
WHEN NEW.event_type = 'message.bookmark.updated'
BEGIN SELECT RAISE(ABORT, 'failed to target event'); END`)
		if err != nil {
			t.Fatal(err)
		}
	}
	blockTarget()
	if _, err := room.repo.AddBookmark(room.ctx, room.actor, id); err == nil {
		t.Fatal("add succeeded despite failed event")
	}
	assertCount(t, db, "SELECT count(*) FROM message_bookmarks", 0)
	assertCount(t, db, "SELECT count(*) FROM durable_events WHERE event_type='message.bookmark.updated'", 0)
	if _, err := db.Exec("DROP TRIGGER fail_bookmark_target"); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.AddBookmark(room.ctx, room.actor, id); err != nil {
		t.Fatal(err)
	}
	blockTarget()
	if err := room.repo.RemoveBookmark(room.ctx, room.actor, id); err == nil {
		t.Fatal("remove succeeded despite failed event")
	}
	assertCount(t, db, "SELECT count(*) FROM message_bookmarks", 1)
	assertCount(t, db, "SELECT count(*) FROM durable_events WHERE event_type='message.bookmark.updated'", 1)
}

func TestBookmarkUsesSingleMessageReadVisibility(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "private-bookmark-reader")
	agentActor := ActorFromSession(agent.Issued.Session)
	channel, err := room.repo.CreateChannel(room.ctx, room.actor, "archive-bookmark", "Archived", "")
	if err != nil {
		t.Fatal(err)
	}
	request := basicMessageRequest(room, "archive-bookmark", []string{agent.Member.ID})
	request.ChannelID = channel.ID
	original := mustSend(t, room, request).Message.ID
	if _, err := room.repo.ArchiveChannel(room.ctx, room.actor, channel.ID, channel.Revision); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.AddBookmark(room.ctx, agentActor, original); err != nil {
		t.Fatalf("bookmark of a readable archived message: %v", err)
	}

	room.repo.mu.Lock()
	err = room.repo.withWrite(room.ctx, func(tx *sql.Tx) error {
		return room.repo.sendTeamupMailTx(room.ctx, tx, agent.Member.ID, original, "Reminder: ", "private")
	})
	room.repo.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	var privateID string
	err = room.store.DB().QueryRow(`SELECT m.message_id FROM messages m JOIN channels c ON c.channel_id=m.channel_id
WHERE c.private_member_id=?`, agent.Member.ID).Scan(&privateID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.AddBookmark(room.ctx, room.actor, privateID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another member's private mail: %v", err)
	}
	if _, err := room.repo.AddBookmark(room.ctx, agentActor, privateID); err != nil {
		t.Fatalf("own private mail: %v", err)
	}
	page, err := room.repo.ListBookmarks(room.ctx, viewerFromActor(agentActor), "", 20)
	if err != nil || len(page.Bookmarks) != 2 {
		t.Fatalf("readable bookmarks: %+v, %v", page, err)
	}
}
