package chat

import (
	"database/sql"
	"errors"
	"fmt"
	"github.com/4piu/agent-teamup/internal/session"
	"math/rand"
	"testing"
	"time"
)

// The model keeps its own state, independent of the production deadline query.
// Seeded schedules cover Seen, early/late replies, presence, pause, removal,
// withdrawn questions and restart. A rollback after fireReplyDeadlineTx has
// written *both* mail and receipt simulates losing the process before COMMIT.
func TestP5DeadlineModel(t *testing.T) {
	for seed := int64(0); seed < 24; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			rng := rand.New(rand.NewSource(seed))
			var armed time.Duration
			var timer *fakeLiveTimer
			after := func(d time.Duration, f func()) LiveTimer {
				armed = d
				timer = &fakeLiveTimer{callback: f}
				return timer
			}
			room := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{AfterFunc: after}})
			sender := mustAttachAgent(t, room, "model-sender")
			a := mustAttachAgent(t, room, "model-a")
			b := mustAttachAgent(t, room, "model-b")
			ids := []string{a.Member.ID, b.Member.ID, room.boot.Human.ID}
			actors := map[string]Actor{a.Member.ID: ActorFromSession(a.Issued.Session), b.Member.ID: ActorFromSession(b.Issued.Session), room.boot.Human.ID: room.actor}
			handles := map[string]session.Credential{a.Member.ID: a.Issued.Handle, b.Member.ID: b.Issued.Handle}
			rng.Shuffle(len(ids), func(i, j int) { ids[i], ids[j] = ids[j], ids[i] })
			ids = ids[:1+rng.Intn(3)]
			within := int64(1 + rng.Intn(9))
			req := basicMessageRequest(room, "model-request", ids)
			req.ReplyWithinMS = &within
			withdrawn := seed%6 == 0
			closedByCutoff := false
			if withdrawn {
				req.QuestionBatch = sampleBatch(ids[0])
			} else {
				req.ReplyFromMemberIDs = ids
			}
			sent, err := room.repo.SendMessage(room.ctx, ActorFromSession(sender.Issued.Session), req)
			if err != nil {
				t.Fatal(err)
			}
			state := map[string]string{}
			canReply := map[string]bool{}
			actions := 0
			reply := func(id, key string) {
				t.Helper()
				r := basicMessageRequest(room, key, []string{sender.Member.ID})
				r.ReplyToMessageID = sent.Message.ID
				if _, err := room.repo.SendMessage(room.ctx, actors[id], r); err != nil {
					t.Fatal(err)
				}
				state[id] = "replied"
			}
			for _, id := range ids {
				canReply[id] = true
				if rng.Intn(2) == 0 {
					if _, err := room.repo.MarkInboxSeen(room.ctx, actors[id], id, []string{sent.Message.ID}); err != nil {
						t.Fatal(err)
					}
				}
				if rng.Intn(3) == 0 {
					reply(id, "early-"+id)
				}
				if id == room.boot.Human.ID {
					continue
				}
				// Flip pause in both directions before the snapshot.
				paused := rng.Intn(2) == 0
				for _, p := range []bool{!paused, paused} {
					if _, err := room.store.DB().Exec("UPDATE agent_members SET mail_paused=? WHERE member_id=?", p, id); err != nil {
						t.Fatal(err)
					}
				}
				offline := rng.Intn(3) == 0
				removed := rng.Intn(4) == 0
				if offline {
					if _, err := room.repo.CloseSession(room.ctx, handles[id]); err != nil {
						t.Fatal(err)
					}
					canReply[id] = false
				}
				if removed {
					if _, err := dismissMember(room, room.actor, id); err != nil {
						t.Fatal(err)
					}
					canReply[id] = false
					if withdrawn && id == ids[0] {
						closedByCutoff = true
					}
				}
				if state[id] == "" && !withdrawn {
					if offline || paused || removed {
						state[id] = "notified"
					} else {
						state[id] = "reminded"
					}
					actions++
				}
			}
			if withdrawn {
				_, err := room.repo.WithdrawQuestionBatch(room.ctx, ActorFromSession(sender.Issued.Session), sent.Message.ID, "withdraw")
				if closedByCutoff {
					var closed *QuestionBatchClosedError
					if !errors.As(err, &closed) || closed.State != QuestionBatchWithdrawn {
						t.Fatalf("withdraw after cutoff = %v", err)
					}
				} else if err != nil {
					t.Fatal(err)
				}
			}
			// Timer must stop for withdrawn/replied-only work, otherwise target the due time.
			if actions > 0 && (timer == nil || timer.stopped || armed != time.Duration(within)*time.Millisecond) {
				t.Fatalf("timer=%#v delay=%s", timer, armed)
			}
			if actions == 0 && timer != nil && !timer.stopped {
				t.Fatal("timer armed without open deadline")
			}
			room.clock.Advance(time.Duration(within) * time.Millisecond)
			// Always execute at least one deterministic crash inside a real write tx.
			if seed%2 == 0 && actions > 0 {
				rows, err := room.store.DB().Query(replyDeadlineDueQuery, room.clock.Now().UnixMicro())
				if err != nil {
					t.Fatal(err)
				}
				var item deadlineItem
				if !rows.Next() {
					t.Fatal("missing open deadline")
				}
				if err := rows.Scan(&item.messageID, &item.recipientID, &item.senderID, &item.text, &item.replyBy); err != nil {
					t.Fatal(err)
				}
				rows.Close()
				lost := errors.New("simulated crash before commit")
				room.repo.mu.Lock()
				err = room.repo.withWrite(room.ctx, func(tx *sql.Tx) error {
					if err := room.repo.fireReplyDeadlineTx(room.ctx, tx, item); err != nil {
						return err
					}
					var n int
					if err := tx.QueryRow(`SELECT count(*) FROM messages WHERE regarding_message_id=?`, sent.Message.ID).Scan(&n); err != nil {
						return err
					}
					if n != 1 {
						t.Fatalf("crash did not reach mail insertion: %d", n)
					}
					var s string
					if err := tx.QueryRow(`SELECT reply_state FROM message_receipts WHERE message_id=? AND member_id=?`, sent.Message.ID, item.recipientID).Scan(&s); err != nil {
						return err
					}
					if s != "reminded" && s != "notified" {
						t.Fatal(s)
					}
					return lost
				})
				room.repo.mu.Unlock()
				if !errors.Is(err, lost) {
					t.Fatal(err)
				}
				assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM messages WHERE regarding_message_id=?`, 0, sent.Message.ID)
			}
			if rng.Intn(2) == 0 || seed%2 == 0 {
				for _, id := range ids {
					if state[id] == "reminded" {
						state[id] = "notified"
					}
				}
				manager, err := session.NewManager(fmt.Sprintf("deadline-restart-%d", seed), session.Config{Clock: room.clock})
				if err != nil {
					t.Fatal(err)
				}
				repo, err := New(room.ctx, room.store, manager, Config{Clock: room.clock, Instructions: room.files, Live: LiveConfig{AfterFunc: after}})
				if err != nil {
					t.Fatal(err)
				}
				room.repo, room.sessions = repo, manager
				op, err := repo.IssueOperatorSession(room.ctx, true)
				if err != nil {
					t.Fatal(err)
				}
				room.actor = ActorFromSession(op.Session)
				actors[room.boot.Human.ID] = room.actor
				for _, id := range ids {
					if id != room.boot.Human.ID {
						canReply[id] = false
					}
				}
			} else if err := room.repo.ReconcileReplyDeadlines(room.ctx); err != nil {
				t.Fatal(err)
			}
			for _, id := range ids {
				got := state[id]
				if got == "" {
					assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM message_receipts WHERE message_id=? AND member_id=? AND reply_state IS NULL`, 1, sent.Message.ID, id)
				} else {
					assertString(t, room.store.DB(), `SELECT reply_state FROM message_receipts WHERE message_id=? AND member_id=?`, got, sent.Message.ID, id)
				}
			}
			assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM messages WHERE regarding_message_id=?`, actions, sent.Message.ID)
			for _, id := range ids {
				if canReply[id] && rng.Intn(2) == 0 {
					reply(id, "late-"+id)
				}
			}
			room.clock.Advance(time.Second)
			if err := room.repo.ReconcileReplyDeadlines(room.ctx); err != nil {
				t.Fatal(err)
			}
			assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM messages WHERE regarding_message_id=?`, actions, sent.Message.ID)
			for _, id := range ids {
				if state[id] == "replied" {
					assertString(t, room.store.DB(), `SELECT reply_state FROM message_receipts WHERE message_id=? AND member_id=?`, "replied", sent.Message.ID, id)
				}
			}
			assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM message_receipts WHERE member_id=? AND reply_state IN ('reminded','notified')`, 0, room.boot.Human.ID)
			if room.repo.replyDeadlineTimer != nil {
				t.Fatal("timer remained after final action")
			}
		})
	}
}
