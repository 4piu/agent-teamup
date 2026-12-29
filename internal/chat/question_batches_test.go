package chat

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/messagewire"
	"github.com/4piu/agent-teamup/internal/settings"
)

// qaRoom is a room with an agent asker and the human answerer.
type qaRoom struct {
	*roomFixture
	asker      AgentAttachment
	askerActor Actor
}

func newQARoom(t *testing.T) *qaRoom {
	t.Helper()
	room := newRoomFixture(t)
	asker := mustAttachAgent(t, room, "qa-asker")
	return &qaRoom{roomFixture: room, asker: asker, askerActor: ActorFromSession(asker.Issued.Session)}
}

func sampleBatch(answerer string) *QuestionBatchSpec {
	return &QuestionBatchSpec{AnswererMemberID: answerer, Questions: []Question{
		{ID: "q1", Prompt: "Which default?", Choices: []QuestionChoice{
			{ID: "a", Label: "last_state", Recommended: true}, {ID: "b", Label: "off"}}},
		{ID: "q2", Prompt: "Anything else?", Choices: []QuestionChoice{}},
	}}
}

// ask sends a message with a batch from the asker to the human.
func (room *qaRoom) ask(t *testing.T, key string, batch *QuestionBatchSpec) SendMessageResult {
	t.Helper()
	request := basicMessageRequest(room.roomFixture, key, []string{room.boot.Human.ID})
	request.QuestionBatch = batch
	result, err := room.repo.SendMessage(room.ctx, room.askerActor, request)
	if err != nil {
		t.Fatalf("ask %s: %v", key, err)
	}
	return result
}

func completeAnswers() []QuestionAnswer {
	return []QuestionAnswer{
		{QuestionID: "q2", ChoiceIDs: []string{}, Text: "Keep the CLI wording.\nSecond line kept as typed."},
		{QuestionID: "q1", ChoiceIDs: []string{"a"}},
	}
}

func TestQuestionBatchValidation(t *testing.T) {
	room := newQARoom(t)
	human := room.boot.Human.ID
	cases := map[string]*QuestionBatchSpec{
		"no questions":           {AnswererMemberID: human},
		"empty question ID":      {AnswererMemberID: human, Questions: []Question{{ID: "", Prompt: "p"}}},
		"duplicate question ID":  {AnswererMemberID: human, Questions: []Question{{ID: "q", Prompt: "p"}, {ID: "q", Prompt: "p"}}},
		"empty prompt":           {AnswererMemberID: human, Questions: []Question{{ID: "q", Prompt: ""}}},
		"invalid UTF-8 prompt":   {AnswererMemberID: human, Questions: []Question{{ID: "q", Prompt: "\xff"}}},
		"empty choice ID":        {AnswererMemberID: human, Questions: []Question{{ID: "q", Prompt: "p", Choices: []QuestionChoice{{ID: "", Label: "l"}}}}},
		"duplicate choice ID":    {AnswererMemberID: human, Questions: []Question{{ID: "q", Prompt: "p", Choices: []QuestionChoice{{ID: "c", Label: "l"}, {ID: "c", Label: "m"}}}}},
		"empty label":            {AnswererMemberID: human, Questions: []Question{{ID: "q", Prompt: "p", Choices: []QuestionChoice{{ID: "c", Label: ""}}}}},
		"answerer not recipient": sampleBatch(room.asker.Member.ID),
		"invalid answerer":       sampleBatch("someone"),
	}
	for name, batch := range cases {
		t.Run(name, func(t *testing.T) {
			request := basicMessageRequest(room.roomFixture, "invalid-"+strings.ReplaceAll(name, " ", "-"), []string{human})
			request.QuestionBatch = batch
			if _, err := room.repo.SendMessage(room.ctx, room.askerActor, request); !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("send = %v", err)
			}
		})
	}
	// The answerer cannot be the sender: the human asks itself.
	self := basicMessageRequest(room.roomFixture, "self-answerer", []string{human})
	self.QuestionBatch = sampleBatch(human)
	if _, err := room.repo.SendMessage(room.ctx, room.actor, self); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("self-answering batch = %v", err)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM question_batches", 0)
	assertCount(t, room.store.DB(), "SELECT count(*) FROM messages WHERE content_text LIKE 'message invalid-%' OR content_text = 'message self-answerer'", 0)
}

func TestParseQuestionBatchStrictAndDefaults(t *testing.T) {
	spec, err := ParseQuestionBatch(json.RawMessage(`{"answerer_member_id":"mem_x","questions":[{"id":"q","prompt":"p","choices":[{"id":"a","label":"A"}]},{"id":"t","prompt":"text"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if spec.Questions[0].MultiSelect || spec.Questions[0].Choices[0].Recommended || spec.Questions[1].Choices == nil || len(spec.Questions[1].Choices) != 0 {
		t.Fatalf("defaults = %+v", spec)
	}
	for name, raw := range map[string]string{
		"unknown field":       `{"answerer_member_id":"mem_x","questions":[],"extra":1}`,
		"unknown in question": `{"answerer_member_id":"mem_x","questions":[{"id":"q","prompt":"p","other":true}]}`,
		"null choices":        `{"answerer_member_id":"mem_x","questions":[{"id":"q","prompt":"p","choices":null}]}`,
		"null multi_select":   `{"answerer_member_id":"mem_x","questions":[{"id":"q","prompt":"p","multi_select":null}]}`,
		"null recommended":    `{"answerer_member_id":"mem_x","questions":[{"id":"q","prompt":"p","choices":[{"id":"a","label":"A","recommended":null}]}]}`,
		"null batch":          `null`,
	} {
		if _, err := ParseQuestionBatch(json.RawMessage(raw)); err == nil {
			t.Fatalf("%s was accepted", name)
		}
	}
	answers, err := ParseQuestionAnswers(json.RawMessage(`{"answers":[{"question_id":"q"}]}`))
	if err != nil || answers[0].ChoiceIDs == nil || answers[0].Text != "" {
		t.Fatalf("answer defaults = %+v, %v", answers, err)
	}
	for name, raw := range map[string]string{
		"null choice_ids": `{"answers":[{"question_id":"q","choice_ids":null}]}`,
		"null text":       `{"answers":[{"question_id":"q","text":null}]}`,
		"unknown field":   `{"answers":[{"question_id":"q","note":"x"}]}`,
		"unknown top":     `{"answers":[],"extra":1}`,
	} {
		if _, err := ParseQuestionAnswers(json.RawMessage(raw)); err == nil {
			t.Fatalf("answers %s was accepted", name)
		}
	}
}

// A send with a batch is one admission: the batch is open at the message's
// accepted sequence, and a replay returns the same message and batch.
func TestQuestionBatchSendIsAtomicAndReplays(t *testing.T) {
	room := newQARoom(t)
	sent := room.ask(t, "ask-1", sampleBatch(room.boot.Human.ID))
	batch := sent.Message.QuestionBatch
	if batch == nil || batch.State != QuestionBatchOpen || batch.Sequence != sent.Message.AcceptedSequence ||
		batch.CreatedSequence != sent.Message.AcceptedSequence || batch.Answers != nil || !batch.Questions[0].Choices[0].Recommended {
		t.Fatalf("sent batch = %+v", batch)
	}
	replay := room.ask(t, "ask-1", sampleBatch(room.boot.Human.ID))
	if !replay.Replayed || replay.Message.ID != sent.Message.ID {
		t.Fatalf("replay = %+v", replay)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM question_batches", 1)
	// The same key with a different batch is a different request.
	changed := sampleBatch(room.boot.Human.ID)
	changed.Questions[0].Prompt = "Which other default?"
	request := basicMessageRequest(room.roomFixture, "ask-1", []string{room.boot.Human.ID})
	request.QuestionBatch = changed
	if _, err := room.repo.SendMessage(room.ctx, room.askerActor, request); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("changed batch under the same key = %v", err)
	}
	// Reading, replying and reacting leave it open.
	if _, err := room.repo.GetMessageFor(room.ctx, EventViewer{MemberID: room.boot.Human.ID}, sent.Message.ID); err != nil {
		t.Fatal(err)
	}
	reply := basicMessageRequest(room.roomFixture, "plain-reply", []string{room.asker.Member.ID})
	reply.ReplyToMessageID = sent.Message.ID
	mustSend(t, room.roomFixture, reply)
	react(t, room.roomFixture, room.actor, ReactionAdd, sent.Message.ID, thumbsUp, "qa-react")
	if current, _ := room.repo.GetMessageFor(room.ctx, EventViewer{}, sent.Message.ID); current.QuestionBatch.State != QuestionBatchOpen {
		t.Fatalf("a read, reply or reaction closed the batch: %+v", current.QuestionBatch)
	}
}

func TestQuestionBatchSubmitAnswersAndReplies(t *testing.T) {
	room := newQARoom(t)
	sent := room.ask(t, "ask-submit", sampleBatch(room.boot.Human.ID))
	result, err := room.repo.SubmitQuestionBatch(room.ctx, room.actor, sent.Message.ID, "submit-1", completeAnswers())
	if err != nil {
		t.Fatal(err)
	}
	if result.State != QuestionBatchAnswered || result.ReplyStatus != ReplySent || result.ReplyMessageID == "" || result.Replayed {
		t.Fatalf("submit = %+v", result)
	}
	message, err := room.repo.GetMessageFor(room.ctx, EventViewer{}, sent.Message.ID)
	if err != nil {
		t.Fatal(err)
	}
	batch := message.QuestionBatch
	if batch.State != QuestionBatchAnswered || batch.Sequence != result.Sequence || batch.ClosedByMemberID != room.boot.Human.ID ||
		batch.ClosedAt == nil || batch.ReplyMessageID != result.ReplyMessageID || len(batch.Answers) != 2 ||
		batch.Answers[0].QuestionID != "q1" || batch.Answers[1].QuestionID != "q2" {
		t.Fatalf("answered batch = %+v", batch)
	}
	reply, err := room.repo.GetMessageFor(room.ctx, EventViewer{}, result.ReplyMessageID)
	if err != nil {
		t.Fatal(err)
	}
	wantText := "Answers to your questions:\n\n1. Which default?\n   Choice: last_state\n\n2. Anything else?\n   Answer:\nKeep the CLI wording.\nSecond line kept as typed."
	if reply.ContentText != wantText || reply.SenderMemberID != room.boot.Human.ID || reply.ReplyToMessageID != sent.Message.ID ||
		len(reply.RecipientIDs) != 1 || reply.RecipientIDs[0] != room.asker.Member.ID || reply.ContentFormat != "text/markdown" {
		t.Fatalf("reply = %+v\ntext %q", reply, reply.ContentText)
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM message_receipts WHERE message_id = ? AND member_id = ?", 1, reply.ID, room.asker.Member.ID)
	// The exact replay returns the same result and creates nothing.
	replay, err := room.repo.SubmitQuestionBatch(room.ctx, room.actor, sent.Message.ID, "submit-1", completeAnswers())
	if err != nil || !replay.Replayed || replay.ReplyMessageID != result.ReplyMessageID || replay.Sequence != result.Sequence {
		t.Fatalf("replay = %+v, %v", replay, err)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM messages WHERE reply_to_message_id = '"+sent.Message.ID+"'", 1)
	assertCount(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type = 'message.question_batch.updated'", 1)
	// A different key, or the asker withdrawing, is refused with the state.
	_, err = room.repo.SubmitQuestionBatch(room.ctx, room.actor, sent.Message.ID, "submit-2", completeAnswers())
	var closed *QuestionBatchClosedError
	if !errors.As(err, &closed) || closed.State != QuestionBatchAnswered || closed.Sequence != result.Sequence {
		t.Fatalf("second submit = %v", err)
	}
	if _, err := room.repo.WithdrawQuestionBatch(room.ctx, room.askerActor, sent.Message.ID, "withdraw-late"); !errors.Is(err, ErrQuestionBatchClosed) {
		t.Fatalf("withdraw after answer = %v", err)
	}
	if _, err := room.repo.SubmitQuestionBatch(room.ctx, room.actor, sent.Message.ID, "submit-1", completeAnswers()[:1]); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("same key, different answers = %v", err)
	}
}

func TestQuestionBatchAnswerNormalization(t *testing.T) {
	room := newQARoom(t)
	multi := &QuestionBatchSpec{AnswererMemberID: room.boot.Human.ID, Questions: []Question{
		{ID: "m", Prompt: "Pick some", MultiSelect: true, Choices: []QuestionChoice{{ID: "x", Label: "X"}, {ID: "y", Label: "Y"}, {ID: "z", Label: "Z"}}},
		{ID: "s", Prompt: "Pick one", Choices: []QuestionChoice{{ID: "p", Label: "P"}, {ID: "r", Label: "R"}}},
	}}
	id := room.ask(t, "ask-normalize", multi).Message.ID
	for name, answers := range map[string][]QuestionAnswer{
		"missing question":     {{QuestionID: "m", ChoiceIDs: []string{"x"}}},
		"duplicate question":   {{QuestionID: "m", ChoiceIDs: []string{"x"}}, {QuestionID: "m", ChoiceIDs: []string{"y"}}, {QuestionID: "s", ChoiceIDs: []string{"p"}}},
		"unknown question":     {{QuestionID: "m", ChoiceIDs: []string{"x"}}, {QuestionID: "s", ChoiceIDs: []string{"p"}}, {QuestionID: "q", Text: "?"}},
		"unknown choice":       {{QuestionID: "m", ChoiceIDs: []string{"w"}}, {QuestionID: "s", ChoiceIDs: []string{"p"}}},
		"duplicate choice":     {{QuestionID: "m", ChoiceIDs: []string{"x", "x"}}, {QuestionID: "s", ChoiceIDs: []string{"p"}}},
		"two single choices":   {{QuestionID: "m", ChoiceIDs: []string{"x"}}, {QuestionID: "s", ChoiceIDs: []string{"p", "r"}}},
		"whitespace-only text": {{QuestionID: "m", ChoiceIDs: []string{"x"}}, {QuestionID: "s", Text: " \n\t "}},
	} {
		if _, err := room.repo.SubmitQuestionBatch(room.ctx, room.actor, id, "bad-"+strings.ReplaceAll(name, " ", "-"), answers); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("%s = %v", name, err)
		}
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM question_batch_requests", 0)
	result, err := room.repo.SubmitQuestionBatch(room.ctx, room.actor, id, "good", []QuestionAnswer{
		{QuestionID: "s", ChoiceIDs: []string{"r"}, Text: "  "},
		{QuestionID: "m", ChoiceIDs: []string{"z", "x"}, Text: "  both  "},
	})
	if err != nil {
		t.Fatal(err)
	}
	message, _ := room.repo.GetMessageFor(room.ctx, EventViewer{}, id)
	answers := message.QuestionBatch.Answers
	if answers[0].QuestionID != "m" || strings.Join(answers[0].ChoiceIDs, ",") != "x,z" || answers[0].Text != "  both  " ||
		answers[1].QuestionID != "s" || answers[1].Text != "" {
		t.Fatalf("normalized answers = %+v", answers)
	}
	reply, _ := room.repo.GetMessageFor(room.ctx, EventViewer{}, result.ReplyMessageID)
	if want := "Answers to your questions:\n\n1. Pick some\n   Choice: X, Z\n   Answer:\n  both  \n\n2. Pick one\n   Choice: R"; reply.ContentText != want {
		t.Fatalf("reply text %q", reply.ContentText)
	}
}

func TestQuestionBatchAuthorityAndArchive(t *testing.T) {
	room := newQARoom(t)
	channel, err := room.repo.CreateChannel(room.ctx, room.actor, "qa-channel", "questions", "")
	if err != nil {
		t.Fatal(err)
	}
	request := basicMessageRequest(room.roomFixture, "ask-archived", []string{room.boot.Human.ID})
	request.ChannelID, request.QuestionBatch = channel.ID, sampleBatch(room.boot.Human.ID)
	sent, err := room.repo.SendMessage(room.ctx, room.askerActor, request)
	if err != nil {
		t.Fatal(err)
	}
	id := sent.Message.ID
	if _, err := room.repo.SubmitQuestionBatch(room.ctx, room.askerActor, id, "asker-submits", completeAnswers()); !errors.Is(err, ErrForbidden) {
		t.Fatalf("asker submit = %v", err)
	}
	if _, err := room.repo.WithdrawQuestionBatch(room.ctx, room.actor, id, "answerer-withdraws"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("answerer withdraw = %v", err)
	}
	if _, err := room.repo.ArchiveChannel(room.ctx, room.actor, channel.ID, channel.Revision); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.SubmitQuestionBatch(room.ctx, room.actor, id, "archived-submit", completeAnswers()); !errors.Is(err, ErrChannelArchived) {
		t.Fatalf("submit in an archived channel = %v", err)
	}
	if message, _ := room.repo.GetMessageFor(room.ctx, EventViewer{}, id); message.QuestionBatch.State != QuestionBatchOpen {
		t.Fatalf("archived refusal changed the batch: %+v", message.QuestionBatch)
	}
	withdrawn, err := room.repo.WithdrawQuestionBatch(room.ctx, room.askerActor, id, "archived-withdraw")
	if err != nil || withdrawn.State != QuestionBatchWithdrawn || withdrawn.ReplyStatus != "" {
		t.Fatalf("withdraw in an archived channel = %+v, %v", withdrawn, err)
	}
	if message, _ := room.repo.GetMessageFor(room.ctx, EventViewer{}, id); message.QuestionBatch.State != QuestionBatchWithdrawn ||
		message.QuestionBatch.ClosedByMemberID != room.asker.Member.ID || message.QuestionBatch.Answers != nil {
		t.Fatalf("withdrawn batch = %+v", message.QuestionBatch)
	}
	// A message without a batch has nothing to submit.
	plain := mustSend(t, room.roomFixture, basicMessageRequest(room.roomFixture, "no-batch", []string{room.asker.Member.ID}))
	if _, err := room.repo.WithdrawQuestionBatch(room.ctx, room.actor, plain.Message.ID, "no-batch-withdraw"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("withdraw without a batch = %v", err)
	}
}

// Submit and withdraw race: one commits, and only its key replays its
// result; the loser's key and any new key get the closed state.
func TestQuestionBatchSubmitWithdrawRaceHasOneWinner(t *testing.T) {
	for round := range 6 {
		room := newQARoom(t)
		id := room.ask(t, fmt.Sprintf("ask-race-%d", round), sampleBatch(room.boot.Human.ID)).Message.ID
		var submitErr, withdrawErr error
		var submitted, withdrawn QuestionBatchResult
		var wait sync.WaitGroup
		wait.Add(2)
		go func() {
			defer wait.Done()
			submitted, submitErr = room.repo.SubmitQuestionBatch(room.ctx, room.actor, id, "race-submit", completeAnswers())
		}()
		go func() {
			defer wait.Done()
			withdrawn, withdrawErr = room.repo.WithdrawQuestionBatch(room.ctx, room.askerActor, id, "race-withdraw")
		}()
		wait.Wait()
		if (submitErr == nil) == (withdrawErr == nil) {
			t.Fatalf("round %d: submit %v, withdraw %v", round, submitErr, withdrawErr)
		}
		winnerState, loserErr := QuestionBatchAnswered, withdrawErr
		if submitErr != nil {
			winnerState, loserErr = QuestionBatchWithdrawn, submitErr
		}
		var closed *QuestionBatchClosedError
		if !errors.As(loserErr, &closed) || closed.State != winnerState {
			t.Fatalf("round %d: loser = %v", round, loserErr)
		}
		if winnerState == QuestionBatchAnswered {
			again, err := room.repo.SubmitQuestionBatch(room.ctx, room.actor, id, "race-submit", completeAnswers())
			if err != nil || !again.Replayed || again.ReplyMessageID != submitted.ReplyMessageID {
				t.Fatalf("winner replay = %+v, %v", again, err)
			}
			if _, err := room.repo.WithdrawQuestionBatch(room.ctx, room.askerActor, id, "race-withdraw"); !errors.Is(err, ErrQuestionBatchClosed) {
				t.Fatalf("loser key replay = %v", err)
			}
		} else {
			again, err := room.repo.WithdrawQuestionBatch(room.ctx, room.askerActor, id, "race-withdraw")
			if err != nil || !again.Replayed || again.Sequence != withdrawn.Sequence {
				t.Fatalf("winner replay = %+v, %v", again, err)
			}
			if _, err := room.repo.SubmitQuestionBatch(room.ctx, room.actor, id, "race-submit", completeAnswers()); !errors.Is(err, ErrQuestionBatchClosed) {
				t.Fatalf("loser key replay = %v", err)
			}
		}
		assertCount(t, room.store.DB(), "SELECT count(*) FROM question_batch_requests", 1)
	}
}

func TestQuestionBatchDismissals(t *testing.T) {
	t.Run("dismissed asker", func(t *testing.T) {
		room := newQARoom(t)
		id := room.ask(t, "ask-dismissed", sampleBatch(room.boot.Human.ID)).Message.ID
		if _, err := dismissMember(room.roomFixture, room.actor, room.asker.Member.ID); err != nil {
			t.Fatal(err)
		}
		result, err := room.repo.SubmitQuestionBatch(room.ctx, room.actor, id, "submit-dismissed", completeAnswers())
		var closed *QuestionBatchClosedError
		if !errors.As(err, &closed) || closed.State != QuestionBatchWithdrawn {
			t.Fatalf("submit to a dismissed asker = %+v, %v", result, err)
		}
		assertCount(t, room.store.DB(), "SELECT count(*) FROM messages WHERE reply_to_message_id = '"+id+"'", 0)
		replay, err := room.repo.SubmitQuestionBatch(room.ctx, room.actor, id, "submit-dismissed", completeAnswers())
		if !errors.As(err, &closed) || closed.State != QuestionBatchWithdrawn {
			t.Fatalf("replay = %+v, %v", replay, err)
		}
		assertCount(t, room.store.DB(), "SELECT count(*) FROM question_batch_requests", 0)
	})
	t.Run("dismissed answerer", func(t *testing.T) {
		room := newQARoom(t)
		answerer := mustAttachAgent(t, room.roomFixture, "qa-answerer")
		request := basicMessageRequest(room.roomFixture, "ask-agent", []string{answerer.Member.ID})
		request.QuestionBatch = sampleBatch(answerer.Member.ID)
		id := mustSend(t, room.roomFixture, request).Message.ID
		if _, err := dismissMember(room.roomFixture, room.actor, answerer.Member.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := room.repo.SubmitQuestionBatch(room.ctx, ActorFromSession(answerer.Issued.Session), id, "dismissed-submit", completeAnswers()); err == nil {
			t.Fatal("a dismissed answerer submitted")
		}
		if message, _ := room.repo.GetMessageFor(room.ctx, EventViewer{}, id); message.QuestionBatch.State != QuestionBatchWithdrawn {
			t.Fatalf("batch = %+v", message.QuestionBatch)
		}
		var closed *QuestionBatchClosedError
		if withdrawn, err := room.repo.WithdrawQuestionBatch(room.ctx, room.actor, id, "withdraw-for-dismissed"); !errors.As(err, &closed) || closed.State != QuestionBatchWithdrawn {
			t.Fatalf("asker withdraw = %+v, %v", withdrawn, err)
		}
	})
}

func TestQuestionBatchSizing(t *testing.T) {
	t.Run("text and batch share max_message_bytes, and replays survive a lower limit", func(t *testing.T) {
		room := newQARoom(t)
		batch := sampleBatch(room.boot.Human.ID)
		canonical, err := canonicalQuestionBatch(batch)
		if err != nil {
			t.Fatal(err)
		}
		request := basicMessageRequest(room.roomFixture, "at-limit", []string{room.boot.Human.ID})
		request.QuestionBatch = batch
		room.repo.settings.UpdateForTest(func(s *settings.Settings) { s.MaxMessageBytes = int64(len(request.ContentText) + len(canonical)) })
		sent, err := room.repo.SendMessage(room.ctx, room.askerActor, request)
		if err != nil {
			t.Fatalf("send at the limit = %v", err)
		}
		over := basicMessageRequest(room.roomFixture, "over-limit", []string{room.boot.Human.ID})
		over.ContentText += "x"
		over.QuestionBatch = batch
		var limit *ErrMessageTooLarge
		if _, err := room.repo.SendMessage(room.ctx, room.askerActor, over); !errors.As(err, &limit) || limit.Setting != "max_message_bytes" {
			t.Fatalf("send one byte over = %v", err)
		}
		room.repo.settings.UpdateForTest(func(s *settings.Settings) { s.MaxMessageBytes = 16 })
		replay, err := room.repo.SendMessage(room.ctx, room.askerActor, request)
		if err != nil || !replay.Replayed || replay.Message.ID != sent.Message.ID {
			t.Fatalf("replay after lowering = %+v, %v", replay, err)
		}
	})
	t.Run("the receipt is measured with terminal metadata", func(t *testing.T) {
		room := newQARoom(t)
		// Same-length keys give same-size receipts.
		request := basicMessageRequest(room.roomFixture, "receipt-2", []string{room.boot.Human.ID})
		request.QuestionBatch = sampleBatch(room.boot.Human.ID)
		sent := room.ask(t, "receipt-1", sampleBatch(room.boot.Human.ID))
		document := sent.Message.Document()
		open, _ := messagewire.SendReceiptBytes(document, "receipt-2")
		terminal := messagewire.TerminalQuestionBatchForMeasure(*document.QuestionBatch, document.ID)
		document.QuestionBatch = &terminal
		closed, _ := messagewire.SendReceiptBytes(document, "receipt-2")
		if closed <= open {
			t.Fatalf("terminal measure %d is not larger than open %d", closed, open)
		}
		// A limit that fits the open receipt but not the terminal one refuses.
		room.repo.settings.UpdateForTest(func(s *settings.Settings) { s.MaxToolResultBytes = closed - 1 })
		var limit *ErrMessageTooLarge
		if _, err := room.repo.SendMessage(room.ctx, room.askerActor, request); !errors.As(err, &limit) || limit.Setting != "max_tool_result_bytes" {
			t.Fatalf("send = %v", err)
		}
	})
	for _, dismissed := range []bool{false, true} {
		t.Run(fmt.Sprintf("answers over max_message_bytes roll back, dismissed asker %t", dismissed), func(t *testing.T) {
			room := newQARoom(t)
			id := room.ask(t, "ask-big-answer", sampleBatch(room.boot.Human.ID)).Message.ID
			if dismissed {
				if _, err := dismissMember(room.roomFixture, room.actor, room.asker.Member.ID); err != nil {
					t.Fatal(err)
				}
			}
			answers := completeAnswers()
			answers[0].Text = strings.Repeat("y", 900)
			room.repo.settings.UpdateForTest(func(s *settings.Settings) { s.MaxMessageBytes = 800 })
			var limit *ErrMessageTooLarge
			_, err := room.repo.SubmitQuestionBatch(room.ctx, room.actor, id, "big", answers)
			wantState := QuestionBatchOpen
			if dismissed {
				wantState = QuestionBatchWithdrawn
				var closed *QuestionBatchClosedError
				if !errors.As(err, &closed) || closed.State != wantState {
					t.Fatalf("oversized submit after cutoff = %v", err)
				}
			} else if !errors.As(err, &limit) {
				t.Fatalf("submit = %v", err)
			}
			if message, _ := room.repo.GetMessageFor(room.ctx, EventViewer{}, id); message.QuestionBatch.State != wantState {
				t.Fatalf("rolled back batch = %+v", message.QuestionBatch)
			}
			assertCount(t, room.store.DB(), "SELECT count(*) FROM question_batch_requests", 0)
		})
	}
	t.Run("a reply over max_message_bytes rolls back", func(t *testing.T) {
		room := newQARoom(t)
		long := &QuestionBatchSpec{AnswererMemberID: room.boot.Human.ID, Questions: []Question{
			{ID: "q", Prompt: strings.Repeat("p", 300), Choices: []QuestionChoice{{ID: "a", Label: strings.Repeat("l", 300)}}}}}
		id := room.ask(t, "ask-long-reply", long).Message.ID
		answers := []QuestionAnswer{{QuestionID: "q", ChoiceIDs: []string{"a"}}}
		encoded, _ := json.Marshal(answers)
		// The answers fit; the generated reply, with prompt and label, does not.
		room.repo.settings.UpdateForTest(func(s *settings.Settings) { s.MaxMessageBytes = int64(len(encoded)) + 10 })
		var limit *ErrMessageTooLarge
		if _, err := room.repo.SubmitQuestionBatch(room.ctx, room.actor, id, "long-reply", answers); !errors.As(err, &limit) {
			t.Fatalf("submit = %v", err)
		}
		if message, _ := room.repo.GetMessageFor(room.ctx, EventViewer{}, id); message.QuestionBatch.State != QuestionBatchOpen {
			t.Fatalf("batch = %+v", message.QuestionBatch)
		}
		assertCount(t, room.store.DB(), "SELECT count(*) FROM messages WHERE reply_to_message_id = '"+id+"'", 0)
	})
}

func TestQuestionBatchQueuePagesOldestFirst(t *testing.T) {
	room := newQARoom(t)
	var ids []string
	for index := range 5 {
		ids = append(ids, room.ask(t, fmt.Sprintf("queue-%d", index), sampleBatch(room.boot.Human.ID)).Message.ID)
	}
	if _, err := room.repo.SubmitQuestionBatch(room.ctx, room.actor, ids[1], "queue-answer", completeAnswers()); err != nil {
		t.Fatal(err)
	}
	open := []string{ids[0], ids[2], ids[3], ids[4]}
	var seen []string
	after := int64(0)
	for {
		page, err := room.repo.ListQuestionBatches(room.ctx, QuestionBatchFilter{AnswererMemberID: room.boot.Human.ID, AfterSequence: after, Limit: 3})
		if err != nil {
			t.Fatal(err)
		}
		if page.Total == nil || *page.Total != 4 {
			t.Fatalf("total = %v", page.Total)
		}
		for _, item := range page.Items {
			seen = append(seen, item.ID)
		}
		after = page.NextAfterSequence
		if !page.HasMore {
			break
		}
	}
	if strings.Join(seen, ",") != strings.Join(open, ",") {
		t.Fatalf("open queue = %v, want %v", seen, open)
	}
	empty, err := room.repo.ListQuestionBatches(room.ctx, QuestionBatchFilter{AnswererMemberID: room.boot.Human.ID, AfterSequence: after})
	if err != nil || len(empty.Items) != 0 || empty.HasMore || empty.NextAfterSequence != after || empty.Total == nil || *empty.Total != 4 {
		t.Fatalf("empty continuation = %+v, %v", empty, err)
	}
	answered, err := room.repo.ListQuestionBatches(room.ctx, QuestionBatchFilter{AnswererMemberID: room.boot.Human.ID, State: QuestionBatchAnswered})
	if err != nil || answered.Total != nil || len(answered.Items) != 1 || answered.Items[0].ID != ids[1] {
		t.Fatalf("answered queue = %+v, %v", answered, err)
	}
	if _, err := room.repo.ListQuestionBatches(room.ctx, QuestionBatchFilter{AnswererMemberID: room.boot.Human.ID, State: "closed"}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("unknown state = %v", err)
	}
}

func TestQuestionBatchChannelDeletePurges(t *testing.T) {
	room := newQARoom(t)
	channel, err := room.repo.CreateChannel(room.ctx, room.actor, "qa-purge", "questions", "")
	if err != nil {
		t.Fatal(err)
	}
	request := basicMessageRequest(room.roomFixture, "ask-purge", []string{room.boot.Human.ID})
	request.ChannelID, request.QuestionBatch = channel.ID, sampleBatch(room.boot.Human.ID)
	sent, err := room.repo.SendMessage(room.ctx, room.askerActor, request)
	if err != nil {
		t.Fatal(err)
	}
	id := sent.Message.ID
	if _, err := room.repo.SubmitQuestionBatch(room.ctx, room.actor, id, "purge-submit", completeAnswers()); err != nil {
		t.Fatal(err)
	}
	archived, err := room.repo.ArchiveChannel(room.ctx, room.actor, channel.ID, channel.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if err := room.repo.DeleteChannel(room.ctx, room.actor, channel.ID, archived.Revision, nil); err != nil {
		t.Fatal(err)
	}
	waitChannelPurge(t, room.roomFixture)
	for _, table := range []string{"question_batches", "question_batch_requests"} {
		assertCount(t, room.store.DB(), "SELECT count(*) FROM "+table, 0)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM messages WHERE channel_id = '"+channel.ID+"'", 0)
	if _, err := room.repo.SubmitQuestionBatch(room.ctx, room.actor, id, "purge-submit", completeAnswers()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("replay after purge = %v", err)
	}
	if _, err := room.repo.WithdrawQuestionBatch(room.ctx, room.askerActor, id, "purge-withdraw"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("withdraw after purge = %v", err)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM pragma_foreign_key_check", 0)
}

// Bypass QCLOSE to expose an inconsistent open batch.
func TestQuestionBatchSubmitInactiveAskerIsInvariant(t *testing.T) {
	room := newQARoom(t)
	sent := room.ask(t, "invariant-ask", sampleBatch(room.boot.Human.ID))
	if _, err := room.store.DB().Exec(`UPDATE members SET status='dismissed', dismissed_at_us=updated_at_us WHERE member_id=?`, room.asker.Member.ID); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	defer log.SetOutput(previous)
	_, err := room.repo.SubmitQuestionBatch(room.ctx, room.actor, sent.Message.ID, "invariant-submit", completeAnswers())
	want := fmt.Sprintf("question batch %s: asker %s is not active", sent.Message.ID, room.asker.Member.ID)
	if !errors.Is(err, ErrInvariant) || !strings.Contains(err.Error(), want) {
		t.Errorf("submit = %v, want invariant %q", err, want)
	}
	wantLog := fmt.Sprintf("question batch %s submit refused: asker %s is dismissed", sent.Message.ID, room.asker.Member.ID)
	if !strings.Contains(output.String(), wantLog) || strings.Count(output.String(), "submit refused:") != 1 {
		t.Errorf("log = %q", output.String())
	}
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM question_batches WHERE message_id=? AND state='open' AND answers_json IS NULL`, 1, sent.Message.ID)
	assertCount(t, room.store.DB(), `SELECT count(*) FROM question_batch_requests`, 0)
	assertCount(t, room.store.DB(), `SELECT count(*) FROM durable_events WHERE event_type='message.question_batch.updated'`, 0)
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM messages WHERE reply_to_message_id=?`, 0, sent.Message.ID)
}

// Ledger JSON is outside the table's reply CHECK.
func TestQuestionBatchReplayRefusesUnsupportedResult(t *testing.T) {
	for _, status := range []string{"asker_unavailable", "sent"} {
		t.Run(status, func(t *testing.T) {
			room := newQARoom(t)
			sent := room.ask(t, "replay-ask", sampleBatch(room.boot.Human.ID))
			result, err := room.repo.SubmitQuestionBatch(room.ctx, room.actor, sent.Message.ID, "replay-submit", completeAnswers())
			if err != nil {
				t.Fatal(err)
			}
			result.ReplyStatus = status
			if status == "sent" {
				result.ReplyMessageID = ""
			}
			encoded, err := json.Marshal(result)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := room.store.DB().Exec(`UPDATE question_batch_requests SET result_json=? WHERE message_id=?`, string(encoded), sent.Message.ID); err != nil {
				t.Fatal(err)
			}
			var output bytes.Buffer
			previous := log.Writer()
			log.SetOutput(&output)
			defer log.SetOutput(previous)
			_, err = room.repo.SubmitQuestionBatch(room.ctx, room.actor, sent.Message.ID, "replay-submit", completeAnswers())
			if !errors.Is(err, ErrInvariant) {
				t.Errorf("replay = %v", err)
			}
			if !strings.Contains(output.String(), "question batch "+sent.Message.ID+" replay refused: unsupported recorded result") {
				t.Errorf("log = %q", output.String())
			}
			assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM messages WHERE reply_to_message_id=?`, 1, sent.Message.ID)
			assertCount(t, room.store.DB(), `SELECT count(*) FROM durable_events WHERE event_type='message.question_batch.updated'`, 1)
		})
	}
}

func TestDismissQuestionBatchClearsDeadlinesWithoutSending(t *testing.T) {
	room := newQARoom(t)
	channel, err := room.repo.CreateChannel(room.ctx, room.actor, "old-questions", "Old questions", "")
	if err != nil {
		t.Fatal(err)
	}
	answerer := mustAttachAgent(t, room.roomFixture, "answerer")
	request := basicMessageRequest(room.roomFixture, "ask-before-archive", []string{answerer.Member.ID})
	request.ChannelID = channel.ID
	request.QuestionBatch = sampleBatch(answerer.Member.ID)
	within := int64(time.Minute / time.Millisecond)
	request.ReplyWithinMS = &within
	sent, err := room.repo.SendMessage(room.ctx, room.askerActor, request)
	if err != nil {
		t.Fatal(err)
	}
	id := sent.Message.ID
	db := room.store.DB()
	assertCountArgs(t, db, `SELECT count(*) FROM message_receipts WHERE message_id=? AND open_reply_by_us IS NOT NULL`, 1, id)
	if _, err := room.repo.ArchiveChannel(room.ctx, room.actor, channel.ID, channel.Revision); err != nil {
		t.Fatal(err)
	}

	actor := ActorFromSession(answerer.Issued.Session)
	room.repo.deletingChannels[channel.ID] = struct{}{}
	if _, err := room.repo.DismissQuestionBatch(room.ctx, actor, id, "dismiss"); !errors.Is(err, ErrChannelBusy) {
		t.Fatalf("dismiss during deletion: %v", err)
	}
	delete(room.repo.deletingChannels, channel.ID)

	var messageCount int
	if err := db.QueryRow(`SELECT count(*) FROM messages`).Scan(&messageCount); err != nil {
		t.Fatal(err)
	}
	result, err := room.repo.DismissQuestionBatch(room.ctx, actor, id, "dismiss")
	if err != nil {
		t.Fatal(err)
	}
	if result.State != QuestionBatchDismissed || result.ReplyMessageID != "" || result.ReplyStatus != "" {
		t.Fatalf("dismiss result = %+v", result)
	}
	assertCountArgs(t, db, `SELECT count(*) FROM durable_events WHERE event_type='message.question_batch.updated' AND affected_entity_id=?`, 1, id)
	assertCountArgs(t, db, `SELECT count(*) FROM question_batches WHERE message_id=? AND closed_by_member_id=? AND closed_sequence=? AND closed_at_us=?`, 1,
		id, answerer.Member.ID, result.Sequence, room.clock.Now().UnixMicro())
	assertCountArgs(t, db, `SELECT count(*) FROM message_receipts WHERE message_id=? AND open_reply_by_us IS NOT NULL`, 0, id)
	room.clock.Advance(time.Minute)
	if err := room.repo.ReconcileReplyDeadlines(room.ctx); err != nil {
		t.Fatal(err)
	}
	assertCount(t, db, `SELECT count(*) FROM messages`, messageCount)
}
