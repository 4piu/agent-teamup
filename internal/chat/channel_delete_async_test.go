package chat

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/session"
)

// The marker is the commit point: these checks deliberately retain all rows,
// so a fast purge cannot hide a missing visibility predicate.
func TestDeletingChannelVisibility(t *testing.T) {
	room := newRoomFixture(t)
	channel, err := room.repo.CreateChannel(room.ctx, room.actor, "async-channel", "async-delete", "")
	if err != nil {
		t.Fatal(err)
	}
	agent := mustAttachAgent(t, room, "async-reader")
	request := basicMessageRequest(room, "async-message", []string{agent.Member.ID})
	request.ChannelID = channel.ID
	request.ContentText = "uniquedeletionneedle"
	request.Attachments = []StagedAttachment{stage(t, room, "delete.txt", []byte("bytes"))}
	sent := mustSend(t, room, request)
	// Declaring the future table here lets this regression fail behaviorally on
	// the predecessor rather than fail to compile or stop at a missing table.
	if _, err := room.store.DB().Exec(`CREATE TABLE IF NOT EXISTS channel_deletions(channel_id TEXT PRIMARY KEY REFERENCES channels(channel_id),started_at_us INTEGER NOT NULL CHECK(started_at_us>=0)) STRICT;
 INSERT INTO channel_deletions VALUES(?,1)`, channel.ID); err != nil {
		t.Fatal(err)
	}
	viewer := EventViewer{MemberID: agent.Member.ID, Kind: ViewerAgent}
	t.Run("channel", func(t *testing.T) {
		if _, err := room.repo.GetChannel(room.ctx, viewer, channel.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("channel: %v", err)
		}
	})
	t.Run("list", func(t *testing.T) {
		xs, err := room.repo.ListChannels(room.ctx, viewer)
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range xs {
			if x.ID == channel.ID {
				t.Fatal("deleting channel listed")
			}
		}
	})
	t.Run("message", func(t *testing.T) {
		if _, err := room.repo.GetMessageFor(room.ctx, viewer, sent.Message.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("message: %v", err)
		}
	})
	t.Run("attachment", func(t *testing.T) {
		if _, err := room.repo.GetAttachment(room.ctx, viewer, sent.Message.Attachments[0].ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("attachment: %v", err)
		}
	})
	t.Run("history-search", func(t *testing.T) {
		page, err := room.repo.ListMessages(room.ctx, MessageFilter{Viewer: viewer, Text: "uniquedeletionneedle"})
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Messages) != 0 {
			t.Fatalf("messages=%d", len(page.Messages))
		}
	})
	t.Run("inbox", func(t *testing.T) {
		page, err := room.repo.ListInbox(room.ctx, agent.Member.ID, InboxFilter{})
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Messages) != 0 || page.Counts.UnseenTotal != 0 {
			t.Fatalf("inbox=%+v", page)
		}
	})
	t.Run("summary", func(t *testing.T) {
		summary, err := room.repo.SummarizeMemberMessages(room.ctx, agent.Member.ID, 0)
		if err != nil {
			t.Fatal(err)
		}
		if summary.Count != 0 {
			t.Fatalf("summary=%+v", summary)
		}
	})
	t.Run("send", func(t *testing.T) {
		request.IdempotencyKey = "async-refused"
		request.Attachments = nil
		if _, err := room.repo.SendMessage(room.ctx, room.actor, request); !errors.Is(err, ErrChannelBusy) {
			t.Fatalf("send: %v", err)
		}
	})
	t.Run("delete-again", func(t *testing.T) {
		if err := room.repo.DeleteChannel(room.ctx, room.actor, channel.ID, channel.Revision, nil); !errors.Is(err, ErrNotFound) {
			t.Fatalf("delete: %v", err)
		}
	})
}

func waitChannelPurge(t *testing.T, room *roomFixture) {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		room.repo.mu.Lock()
		done := room.repo.channelPurgeDone
		room.repo.mu.Unlock()
		if done == nil {
			break
		}
		select {
		case <-done:
		case <-deadline:
			t.Fatal("purge did not finish")
		}
	}
	if n := queryCount(t, room.store.DB(), "SELECT count(*) FROM channel_deletions"); n != 0 {
		t.Fatalf("pending deletions=%d", n)
	}
}

// This case exercises the real worker and real concurrent admissions at every
// committed batch, including fanout larger than the per-table statement bound.
func TestChannelPurgeBatchesAndConcurrentAdmissions(t *testing.T) {
	room := newRoomFixture(t)
	c, err := room.repo.CreateChannel(room.ctx, room.actor, "batch-create", "batch-delete", "")
	if err != nil {
		t.Fatal(err)
	}
	agent := mustAttachAgent(t, room, "batch-agent")
	bridge := installBridgeServiceFixture(t, room)
	req := basicMessageRequest(room, "batch-bridge", []string{agent.Member.ID})
	req.ChannelID = c.ID
	bridged, err := room.repo.SendBridgeMessage(room.ctx, bridge, BridgeSource{ExternalSystem: "example", ExternalActorRef: "batch-owner"}, req)
	if err != nil {
		t.Fatal(err)
	}
	req.IdempotencyKey = "batch-ordinary"
	req.ContentText = "#batch-delete"
	req.Mentions = []MentionSpan{{Start: 0, Length: 13, Kind: "channel", TargetID: c.ID}}
	req.Attachments = []StagedAttachment{stage(t, room, "batch.txt", []byte("attachment bytes"))}
	target := mustSend(t, room, req)
	react(t, room, room.actor, ReactionAdd, target.Message.ID, thumbsUp, "batch-reaction")
	qa := req
	qa.IdempotencyKey = "batch-question"
	qa.Attachments = nil
	qa.QuestionBatch = sampleBatch(agent.Member.ID)
	question := mustSend(t, room, qa)
	if _, err := room.repo.WithdrawQuestionBatch(room.ctx, room.actor, question.Message.ID, "batch-withdraw"); err != nil {
		t.Fatal(err)
	}
	cohort, err := room.repo.SetChannelCohort(room.ctx, room.actor, c.ID, c.Revision, []string{agent.Member.ID})
	if err != nil {
		t.Fatal(err)
	}
	c.Revision = cohort.Channel.Revision
	if _, err := room.repo.UpdateInstruction(room.ctx, room.actor, c.ID, 0, "Delete this channel instruction."); err != nil {
		t.Fatal(err)
	}
	room.repo.mu.Lock()
	err = room.repo.withWrite(room.ctx, func(tx *sql.Tx) error {
		if err := room.repo.sendTeamupMailTx(room.ctx, tx, agent.Member.ID, target.Message.ID, "Reminder: ", "secret-batch-excerpt"); err != nil {
			return err
		}
		// Each clone keeps realistic receipts, mentions, and FTS rows, and more
		// than 1000 rows force a second chunk in all of those tables.
		for i := 0; i < 1001; i++ {
			id := fmt.Sprintf("msg_%026d", i)
			seq, err := room.repo.appendEventSequence(room.ctx, tx, room.actor, "message.created", "message", id, nil)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO messages(message_id,accepted_sequence,sender_member_id,channel_id,content_format,content_text,priority,created_at_us)
VALUES(?,?,?,?,'text/plain','chunk body','normal',?)`, id, seq, room.boot.Human.ID, c.ID, room.clock.Now().UnixMicro()); err != nil {
				return err
			}

			if _, err := tx.Exec(`INSERT INTO message_recipients(message_id,recipient_member_id,accepted_sequence) VALUES(?,?,?)`, id, agent.Member.ID, seq); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO message_receipts(message_id,member_id,accepted_sequence,channel_id) VALUES(?,?,?,?)`, id, agent.Member.ID, seq, c.ID); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO message_recipients(message_id,recipient_member_id,accepted_sequence) VALUES(?,?,?)`, id, room.boot.Human.ID, seq); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO message_receipts(message_id,member_id,accepted_sequence,channel_id) VALUES(?,?,?,?)`, id, room.boot.Human.ID, seq, c.ID); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO message_mentions(message_id,position,start,length,kind,target_id,source,created_at_us,accepted_sequence) VALUES(?,0,0,2,'channel',?,'author',?,?)`, id, c.ID, room.clock.Now().UnixMicro(), seq); err != nil {
				return err
			}
		}
		return nil
	})
	room.repo.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	reply := basicMessageRequest(room, "batch-retained-reply", []string{agent.Member.ID})
	reply.ReplyToMessageID = target.Message.ID
	retained := mustSend(t, room, reply)
	path := room.repo.attachmentPath(target.Message.Attachments[0].ID)
	tables := map[string]int{}
	var failures []string
	room.repo.channelDeleteAfterBatch = func(table string, n int64) {
		if n > 1000 {
			failures = append(failures, fmt.Sprintf("%s removed %d", table, n))
		}
		if n == 0 {
			return
		}
		tables[table]++
		if table == "channels" {
			return
		}
		refused := basicMessageRequest(room, fmt.Sprintf("blocked-%s-%d", table, tables[table]), []string{agent.Member.ID})
		refused.ChannelID = c.ID
		if _, err := room.repo.SendMessage(room.ctx, room.actor, refused); !errors.Is(err, ErrChannelBusy) {
			failures = append(failures, fmt.Sprintf("%s deleting send: %v", table, err))
		}
		other := basicMessageRequest(room, fmt.Sprintf("allowed-%s-%d", table, tables[table]), []string{agent.Member.ID})
		if _, err := room.repo.SendMessage(room.ctx, room.actor, other); err != nil {
			failures = append(failures, fmt.Sprintf("%s other send: %v", table, err))
		}
		if n := queryCount(t, room.store.DB(), "SELECT count(*) FROM pragma_foreign_key_check"); n != 0 {
			failures = append(failures, fmt.Sprintf("%s FK errors=%d", table, n))
		}
	}
	if err := room.repo.DeleteChannel(room.ctx, room.actor, c.ID, c.Revision, nil); err != nil {
		t.Fatal(err)
	}
	waitChannelPurge(t, room)
	for _, failure := range failures {
		t.Error(failure)
	}
	for _, table := range []string{"regarding", "reply_to", "durable_events", "idempotency_records", "bridge_message_idempotency", "message_bridge_sources", "bridge_activity_records", "activity_records", "message_receipts", "message_recipients", "message_attachments", "message_reactions", "message_reaction_state", "reaction_requests", "question_batches", "question_batch_requests", "message_mentions", "messages", "channel_cohort_members", "channel_instructions", "consumed_channel_create_keys", "channels"} {
		if tables[table] == 0 {
			t.Errorf("%s never purged a populated row", table)
		}
	}
	if tables["messages"] < 2 || tables["message_receipts"] < 2 || tables["message_mentions"] < 2 {
		t.Errorf("missing chunk boundaries: %v", tables)
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM messages WHERE channel_id=?", 0, c.ID)
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM messages WHERE message_id=? AND reply_to_message_id IS NULL AND reply_to_sender_member_id IS NULL", 1, retained.Message.ID)
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM message_bridge_sources WHERE message_id=?", 0, bridged.Message.ID)
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("attachment not unlinked: %v", err)
	}
}

func TestDeletingChannelRetainedProjections(t *testing.T) {
	room := newRoomFixture(t)
	c, err := room.repo.CreateChannel(room.ctx, room.actor, "projection-create", "vanished", "")
	if err != nil {
		t.Fatal(err)
	}
	agent := mustAttachAgent(t, room, "projection-agent")
	req := basicMessageRequest(room, "projection-original", []string{agent.Member.ID})
	req.ChannelID = c.ID
	req.ContentText = "onlysecretexcerpt"
	original := mustSend(t, room, req)
	reply := basicMessageRequest(room, "projection-reply", []string{agent.Member.ID})
	reply.ReplyToMessageID = original.Message.ID
	reply.ContentText = "#vanished"
	reply.Mentions = []MentionSpan{{Start: 0, Length: 9, Kind: "channel", TargetID: c.ID}}
	retained := mustSend(t, room, reply)
	room.repo.mu.Lock()
	err = room.repo.withWrite(room.ctx, func(tx *sql.Tx) error {
		return room.repo.sendTeamupMailTx(room.ctx, tx, agent.Member.ID, original.Message.ID, "Élodie: ", "onlysecretexcerpt")
	})
	room.repo.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	var mail string
	if err := room.store.DB().QueryRow("SELECT message_id FROM messages WHERE regarding_message_id=?", original.Message.ID).Scan(&mail); err != nil {
		t.Fatal(err)
	}
	if _, err := room.store.DB().Exec("INSERT INTO channel_deletions VALUES(?,1)", c.ID); err != nil {
		t.Fatal(err)
	}
	viewer := EventViewer{MemberID: agent.Member.ID, Kind: ViewerAgent}
	message, err := room.repo.GetMessageFor(room.ctx, viewer, mail)
	if err != nil || message.ContentText != "Élodie: (deleted)" {
		t.Fatalf("mail=%+v err=%v", message, err)
	}
	// Read projection must not rewrite history in the reader's transaction.
	var stored string
	if err := room.store.DB().QueryRow("SELECT content_text FROM messages WHERE message_id=?", mail).Scan(&stored); err != nil || stored != "Élodie: onlysecretexcerpt" {
		t.Fatalf("stored=%q err=%v", stored, err)
	}
	message, err = room.repo.GetMessageFor(room.ctx, viewer, retained.Message.ID)
	if err != nil || message.ReplyToMessageID != "" || len(message.Mentions) != 1 || message.Mentions[0].State != "deleted" || message.Mentions[0].Name != nil {
		t.Fatalf("retained=%+v err=%v", message, err)
	}
	page, err := room.repo.ListMessages(room.ctx, MessageFilter{Viewer: viewer, Text: "onlysecretexcerpt"})
	if err != nil || len(page.Messages) != 0 {
		t.Fatalf("search=%+v err=%v", page, err)
	}
	snapshot, err := room.repo.ReadDurableSnapshot(room.ctx, viewer)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range snapshot.Channels {
		if item.ID == c.ID {
			t.Error("snapshot retained channel")
		}
	}
	for _, item := range snapshot.Cohorts {
		if item.ChannelID == c.ID {
			t.Error("snapshot retained cohort")
		}
	}
	for _, v := range []EventViewer{viewer, {}, {Kind: ViewerService}} {
		after := int64(0)
		for {
			events, err := room.repo.ListPublicEvents(room.ctx, v, after, 100)
			if err != nil {
				t.Fatal(err)
			}
			for _, event := range events.Events {
				if event.ResourceID == c.ID || event.ResourceID == original.Message.ID {
					t.Errorf("hidden event visible to %+v: %+v", v, event)
				}
			}
			if !events.HasMore {
				break
			}
			after = events.ThroughSequence
		}
	}
	seen, err := room.repo.MarkInboxSeen(room.ctx, ActorFromSession(agent.Issued.Session), agent.Member.ID, []string{original.Message.ID})
	if err != nil || len(seen) != 1 || seen[0].State != "not_found" {
		t.Fatalf("seen=%+v err=%v", seen, err)
	}
}

func TestChannelPurgeResumesAfterDrain(t *testing.T) {
	room := newRoomFixture(t)
	var channels []ChannelCreateResult
	for i := 0; i < 2; i++ {
		c, err := room.repo.CreateChannel(room.ctx, room.actor, fmt.Sprintf("resume-create-%d", i), fmt.Sprintf("resume-%d", i), "")
		if err != nil {
			t.Fatal(err)
		}
		req := basicMessageRequest(room, fmt.Sprintf("resume-message-%d", i), []string{room.boot.Human.ID})
		req.ChannelID = c.ID
		mustSend(t, room, req)
		channels = append(channels, c)
	}
	reached, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	room.repo.channelDeleteAfterBatch = func(table string, n int64) {
		if table == "messages" && n > 0 {
			once.Do(func() { close(reached); <-release })
		}
	}
	if err := room.repo.DeleteChannel(room.ctx, room.actor, channels[0].ID, channels[0].Revision, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-reached:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("no message batch")
	}
	if err := room.repo.DeleteChannel(room.ctx, room.actor, channels[1].ID, channels[1].Revision, nil); err != nil {
		close(release)
		t.Fatal(err)
	}
	drained := make(chan struct{})
	go func() { room.repo.BeginDrain(); close(drained) }()
	for !room.repo.IsDraining() {
		time.Sleep(time.Millisecond)
	}
	close(release)
	<-drained
	assertCount(t, room.store.DB(), "SELECT count(*) FROM channel_deletions", 2)
	manager, err := session.NewManager("purge-restart", session.Config{})
	if err != nil {
		t.Fatal(err)
	}
	restarted, err := New(room.ctx, room.store, manager, Config{Clock: room.clock, Instructions: room.files})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { restarted.BeginDrain() })
	for _, c := range channels {
		if _, err := restarted.GetChannel(room.ctx, EventViewer{}, c.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("resumed channel=%v", err)
		}
	}
	view := *room
	view.repo = restarted
	waitChannelPurge(t, &view)
	for _, c := range channels {
		assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM channels WHERE channel_id=?", 0, c.ID)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM pragma_foreign_key_check", 0)
}

func TestChannelPurgeDefersAttachmentUnlinkForBackup(t *testing.T) {
	room := newRoomFixture(t)
	c, err := room.repo.CreateChannel(room.ctx, room.actor, "backup-delete", "backup-delete", "")
	if err != nil {
		t.Fatal(err)
	}
	req := basicMessageRequest(room, "backup-delete-message", []string{room.boot.Human.ID})
	req.ChannelID = c.ID
	req.Attachments = []StagedAttachment{stage(t, room, "backup.txt", []byte("backup bytes"))}
	sent := mustSend(t, room, req)
	path := room.repo.attachmentPath(sent.Message.Attachments[0].ID)
	finish, err := room.repo.BeginBackup()
	if err != nil {
		t.Fatal(err)
	}
	defer finish()
	if err := room.repo.DeleteChannel(room.ctx, room.actor, c.ID, c.Revision, nil); err != nil {
		t.Fatal(err)
	}
	waitChannelPurge(t, room)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("backup lost file: %v", err)
	}
	finish()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("backup retained file: %v", err)
	}
}

// A hidden channel releases its message-operation keys just as the old physical
// deletion did. A request against another live message must not see a stale key.
func TestDeletingChannelReleasesMessageKeys(t *testing.T) {
	room := newRoomFixture(t)
	c, err := room.repo.CreateChannel(room.ctx, room.actor, "keys-create", "keys-delete", "")
	if err != nil {
		t.Fatal(err)
	}
	agent := mustAttachAgent(t, room, "keys-agent")
	bridge := installBridgeServiceFixture(t, room)
	req := basicMessageRequest(room, "keys-message", []string{agent.Member.ID})
	req.ChannelID = c.ID
	old := mustSend(t, room, req)
	bridgeReq := req
	bridgeReq.IdempotencyKey = "keys-bridge"
	source := BridgeSource{ExternalSystem: "example", ExternalActorRef: "keys-owner"}
	if _, err := room.repo.SendBridgeMessage(room.ctx, bridge, source, bridgeReq); err != nil {
		t.Fatal(err)
	}
	react(t, room, room.actor, ReactionAdd, old.Message.ID, thumbsUp, "keys-react")
	qa := req
	qa.IdempotencyKey = "keys-question"
	qa.QuestionBatch = sampleBatch(agent.Member.ID)
	question := mustSend(t, room, qa)
	if _, err := room.repo.WithdrawQuestionBatch(room.ctx, room.actor, question.Message.ID, "keys-withdraw"); err != nil {
		t.Fatal(err)
	}
	if _, err := room.store.DB().Exec("INSERT INTO channel_deletions VALUES(?,1)", c.ID); err != nil {
		t.Fatal(err)
	}
	req.ChannelID = room.boot.Global.ID
	newMessage, err := room.repo.SendMessage(room.ctx, room.actor, req)
	if err != nil {
		t.Errorf("ordinary key: %v", err)
	}
	bridgeReq.ChannelID = room.boot.Global.ID
	if _, err := room.repo.SendBridgeMessage(room.ctx, bridge, source, bridgeReq); err != nil {
		t.Errorf("bridge key: %v", err)
	}
	if newMessage.Message.ID != "" {
		receipt, err := room.repo.AddReaction(room.ctx, room.actor, ReactionRequest{MessageID: newMessage.Message.ID, Emoji: thumbsUp, IdempotencyKey: "keys-react"})
		if err != nil || receipt.Replayed {
			t.Errorf("reaction key: %+v %v", receipt, err)
		}
	}
	qa.ChannelID = room.boot.Global.ID
	newQuestion, err := room.repo.SendMessage(room.ctx, room.actor, qa)
	if err != nil {
		t.Errorf("question message key: %v", err)
	} else if _, err := room.repo.WithdrawQuestionBatch(room.ctx, room.actor, newQuestion.Message.ID, "keys-withdraw"); err != nil {
		t.Errorf("withdraw key: %v", err)
	}
}
