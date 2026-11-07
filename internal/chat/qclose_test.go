package chat

import (
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"
)

// QCLOSE A-1: every cutoff withdraws both sides of the member's open questions.
func TestCutoffWithdrawsQuestionBatches(t *testing.T) {
	for _, route := range []string{"dismiss", "leave", "remove", "system"} {
		t.Run(route, func(t *testing.T) {
			room := newRoomFixture(t)
			var agent AgentAttachment
			if route == "remove" || route == "system" {
				agent, _ = attachManagedForDismissal(t, room, "qclose-"+route)
			} else {
				agent = mustAttachAgent(t, room, "qclose-"+route)
			}
			agentActor := ActorFromSession(agent.Issued.Session)
			ask := func(actor Actor, answerer, key string, deadline bool) string {
				t.Helper()
				request := basicMessageRequest(room, key, []string{answerer})
				request.QuestionBatch = sampleBatch(answerer)
				if deadline {
					within := int64(60000)
					request.ReplyWithinMS = &within
				}
				result, err := room.repo.SendMessage(room.ctx, actor, request)
				if err != nil {
					t.Fatal(err)
				}
				return result.Message.ID
			}
			get := func(id string) Message {
				t.Helper()
				message, err := room.repo.GetMessageFor(room.ctx, EventViewer{}, id)
				if err != nil {
					t.Fatal(err)
				}
				return message
			}
			other := mustAttachAgent(t, room, "unrelated")
			asked := ask(agentActor, room.boot.Human.ID, "asked", false)
			deadline := ask(agentActor, other.Member.ID, "deadline", true)
			addressed := ask(room.actor, agent.Member.ID, "addressed", true)
			answered := ask(agentActor, room.boot.Human.ID, "answered", false)
			if _, err := room.repo.SubmitQuestionBatch(room.ctx, room.actor, answered, "answer", completeAnswers()); err != nil {
				t.Fatal(err)
			}
			withdrawn := ask(agentActor, room.boot.Human.ID, "withdrawn", false)
			if _, err := room.repo.WithdrawQuestionBatch(room.ctx, agentActor, withdrawn, "withdraw"); err != nil {
				t.Fatal(err)
			}
			unrelated := ask(room.actor, other.Member.ID, "unrelated", true)
			unchanged := map[string]*QuestionBatchState{}
			for _, id := range []string{answered, withdrawn, unrelated} {
				unchanged[id] = get(id).QuestionBatch
			}
			assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM message_receipts WHERE message_id=? AND open_reply_by_us IS NOT NULL`, 1, deadline)
			cutoff := func() error {
				switch route {
				case "dismiss":
					_, err := room.repo.DismissMember(room.ctx, room.actor, dismissRequest(agent.Member, "cutoff", false))
					return err
				case "leave":
					_, err := room.repo.LeaveRoom(room.ctx, agentActor, "cutoff")
					return err
				case "remove":
					_, err := room.repo.CreateWorkerCommand(room.ctx, room.actor, agent.Member.ID, WorkerCommandRequest{Kind: "remove", Args: json.RawMessage(`{"conversation":"keep"}`), IdempotencyKey: "cutoff"})
					return err
				default:
					return room.repo.withWrite(room.ctx, func(tx *sql.Tx) error {
						var commandID string
						if err := tx.QueryRowContext(room.ctx, `SELECT command_id FROM worker_commands WHERE member_id=? ORDER BY created_at_us LIMIT 1`, agent.Member.ID).Scan(&commandID); err != nil {
							return err
						}
						_, err := room.repo.dismissBySystemTx(room.ctx, tx, agent.Member.ID, commandID)
						return err
					})
				}
			}
			room.clock.Advance(time.Second)
			now := room.clock.Now()
			if err := cutoff(); err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{asked, deadline, addressed} {
				batch := get(id).QuestionBatch
				if batch.State != QuestionBatchWithdrawn || batch.ClosedByMemberID != agent.Member.ID || batch.ClosedAt == nil || !batch.ClosedAt.Equal(now) {
					t.Errorf("batch %s after %s = %+v", id, route, batch)
				}
				assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM durable_events WHERE event_type='message.question_batch.updated' AND affected_entity_id=?`, 1, id)
				assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM question_batches q JOIN durable_events e ON e.sequence=q.closed_sequence WHERE q.message_id=? AND e.event_type='message.question_batch.updated' AND e.affected_entity_id=q.message_id`, 1, id)
				assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM message_receipts WHERE message_id=? AND open_reply_by_us IS NOT NULL`, 0, id)
			}
			for id, before := range unchanged {
				if after := get(id).QuestionBatch; !reflect.DeepEqual(before, after) {
					t.Errorf("unaffected batch %s changed: before=%+v after=%+v", id, before, after)
				}
			}
			assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM message_receipts WHERE message_id=? AND open_reply_by_us IS NOT NULL`, 1, unrelated)
			var eventCount int
			if err := room.store.DB().QueryRow(`SELECT count(*) FROM durable_events`).Scan(&eventCount); err != nil {
				t.Fatal(err)
			}
			// A leave revokes its own session, so retrying it is refused.
			if err := cutoff(); route == "leave" && err == nil || route != "leave" && err != nil {
				t.Fatalf("replay %s = %v", route, err)
			}
			assertCount(t, room.store.DB(), `SELECT count(*) FROM durable_events`, eventCount)
		})
	}
}

func TestCutoffLeavesDeletingChannelQuestionsToDeletion(t *testing.T) {
	for _, phase := range []string{"fenced", "committed"} {
		t.Run(phase, func(t *testing.T) {
			room := newQARoom(t)
			channel, err := room.repo.CreateChannel(room.ctx, room.actor, "deleting", "deleting", "")
			if err != nil {
				t.Fatal(err)
			}
			request := basicMessageRequest(room.roomFixture, "deleting-question", []string{room.boot.Human.ID})
			request.ChannelID = channel.ID
			request.QuestionBatch = sampleBatch(room.boot.Human.ID)
			sent, err := room.repo.SendMessage(room.ctx, room.askerActor, request)
			if err != nil {
				t.Fatal(err)
			}
			if phase == "fenced" {
				room.repo.deletingChannels[channel.ID] = struct{}{}
			} else if _, err := room.store.DB().Exec(`INSERT INTO channel_deletions(channel_id, started_at_us) VALUES(?,?)`, channel.ID, room.clock.Now().UnixMicro()); err != nil {
				t.Fatal(err)
			}
			if _, err := room.repo.DismissMember(room.ctx, room.actor, dismissRequest(room.asker.Member, "cutoff", false)); err != nil {
				t.Fatal(err)
			}
			assertString(t, room.store.DB(), `SELECT state FROM question_batches WHERE message_id=?`, QuestionBatchOpen, sent.Message.ID)
			assertCount(t, room.store.DB(), `SELECT count(*) FROM durable_events WHERE event_type='message.question_batch.updated'`, 0)
		})
	}
}

func TestCutoffQuestionWithdrawalRollsBack(t *testing.T) {
	room := newQARoom(t)
	answerer := mustAttachAgent(t, room.roomFixture, "rollback-answerer")
	request := basicMessageRequest(room.roomFixture, "rollback-question", []string{answerer.Member.ID})
	request.QuestionBatch = sampleBatch(answerer.Member.ID)
	within := int64(60000)
	request.ReplyWithinMS = &within
	sent, err := room.repo.SendMessage(room.ctx, room.askerActor, request)
	if err != nil {
		t.Fatal(err)
	}
	injected := errors.New("cutoff transaction fault")
	room.repo.cutoffFault = func(step string) error {
		if step == "event" {
			return injected
		}
		return nil
	}
	if _, err := room.repo.DismissMember(room.ctx, room.actor, dismissRequest(room.asker.Member, "rollback", false)); !errors.Is(err, injected) {
		t.Fatalf("dismiss = %v", err)
	}
	assertString(t, room.store.DB(), `SELECT state FROM question_batches WHERE message_id=?`, QuestionBatchOpen, sent.Message.ID)
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM message_receipts WHERE message_id=? AND open_reply_by_us IS NOT NULL`, 1, sent.Message.ID)
	assertCount(t, room.store.DB(), `SELECT count(*) FROM durable_events WHERE event_type='message.question_batch.updated'`, 0)
}
