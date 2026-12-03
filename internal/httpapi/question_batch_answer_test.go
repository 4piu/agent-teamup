package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"github.com/4piu/agent-teamup/internal/messagewire"
)

func TestQuestionBatchAnswerHTTPReads(t *testing.T) {
	f := newMailboxAPIFixture(t)
	sent := askBatchHTTP(t, f, "answer-source", qaBatchJSON(f))
	sourceID := sent.Message.ID
	submit := f.api.request(http.MethodPost, "/v1/messages/"+sourceID+"/question-batch:submit",
		`{"answers":[{"question_id":"q2","text":"Keep it."},{"question_id":"q1","choice_ids":["a"]}]}`,
		f.operator, map[string]string{"Idempotency-Key": "answer-submit"})
	if submit.Code != http.StatusOK {
		t.Fatalf("submit = %d %s", submit.Code, submit.Body)
	}
	var result struct {
		ReplyID string `json:"reply_message_id"`
	}
	decodeResponse(t, submit, &result)
	if result.ReplyID == "" {
		t.Fatal("submit omitted the generated reply ID")
	}
	source := f.api.request(http.MethodGet, "/v1/messages/"+sourceID, "", f.operator, nil)
	if source.Code != http.StatusOK {
		t.Fatalf("source = %d %s", source.Code, source.Body)
	}
	var closed messageDocument
	decodeResponse(t, source, &closed)
	if closed.QuestionBatch == nil || closed.QuestionBatch.State != "answered" {
		t.Fatalf("source has no answered batch: %s", source.Body)
	}
	type answerDocument struct {
		SourceID  string                       `json:"source_message_id"`
		Questions []messagewire.Question       `json:"questions"`
		Answers   []messagewire.QuestionAnswer `json:"answers"`
		ClosedBy  string                       `json:"closed_by_member_id"`
	}
	want := answerDocument{sourceID, sent.Message.QuestionBatch.Questions, []messagewire.QuestionAnswer{
		{QuestionID: "q1", ChoiceIDs: []string{"a"}},
		{QuestionID: "q2", ChoiceIDs: []string{}, Text: "Keep it."},
	}, f.humanID}
	if !reflect.DeepEqual(closed.QuestionBatch.Questions, want.Questions) ||
		!reflect.DeepEqual(closed.QuestionBatch.Answers, want.Answers) ||
		closed.QuestionBatch.ClosedByMemberID == nil || *closed.QuestionBatch.ClosedByMemberID != want.ClosedBy {
		t.Fatalf("source batch = %+v, want its questions and submitted answers", closed.QuestionBatch)
	}

	const text = "Answers to your questions:\n\n1. Which default?\n   Choice: last_state\n\n2. Anything else?\n   Answer:\nKeep it."
	ordinaryReply := f.api.request(http.MethodPost, "/v1/messages",
		fmt.Sprintf(`{"channel_id":%q,"recipient_member_ids":[%q],"reply_to_message_id":%q,"content":{"format":"text/markdown","text":%q}}`,
			f.channelID, f.agentMember, sourceID, text), f.operator, map[string]string{"Idempotency-Key": "ordinary-reply"})
	if ordinaryReply.Code != http.StatusCreated {
		t.Fatalf("ordinary reply = %d %s", ordinaryReply.Code, ordinaryReply.Body)
	}
	var ordinary messageAdmissionDocument
	decodeResponse(t, ordinaryReply, &ordinary)
	assertMessage := func(t *testing.T, raw json.RawMessage) string {
		t.Helper()
		var message struct {
			ID      string              `json:"id"`
			Content messagewire.Content `json:"content"`
			Answer  json.RawMessage     `json:"question_batch_answer"`
		}
		if err := json.Unmarshal(raw, &message); err != nil {
			t.Fatal(err)
		}
		if len(message.Answer) == 0 {
			t.Fatalf("message %s omitted question_batch_answer", message.ID)
		}
		if message.ID != result.ReplyID {
			if string(message.Answer) != "null" {
				t.Fatalf("non-answer %s has question_batch_answer %s, want null", message.ID, message.Answer)
			}
			return message.ID
		}
		var got answerDocument
		if err := json.Unmarshal(message.Answer, &got); err != nil {
			t.Fatalf("reply question_batch_answer = %s: %v", message.Answer, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("reply answer = %s, want %+v", message.Answer, want)
		}
		if message.Content.Format != "text/markdown" || message.Content.Text != text {
			t.Fatalf("reply content = %+v, want unchanged text %q", message.Content, text)
		}
		return message.ID
	}

	for _, tc := range []struct {
		name, path, viewer, field, schema string
		wantIDs                           []string
	}{
		{"single", "/v1/messages/" + result.ReplyID, f.agentHandle, "", "Message", []string{result.ReplyID}},
		{"batch-get", messageBatchRoute + "?message_ids=" + result.ReplyID + "," + sourceID + "," + ordinary.Message.ID, f.operator, "messages", "MessageBatchResponse", []string{result.ReplyID, sourceID, ordinary.Message.ID}},
		{"channel", "/v1/messages?channel_id=" + f.channelID, f.operator, "messages", "", []string{sourceID, result.ReplyID, ordinary.Message.ID}},
		{"search", "/v1/messages?q=Keep", f.operator, "messages", "", []string{result.ReplyID, ordinary.Message.ID}},
		{"inbox", "/v1/members/" + f.agentMember + "/inbox", f.agentHandle, "messages", "InboxPage", []string{result.ReplyID, ordinary.Message.ID}},
		{"own messages", "/v1/members/" + f.agentMember + "/messages", f.agentHandle, "messages", "MemberMessagePage", []string{result.ReplyID, ordinary.Message.ID}},
		{"question queue", "/v1/members/" + f.humanID + "/question-batches?state=answered", f.operator, "items", "QuestionBatchPage", []string{sourceID}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := f.api.request(http.MethodGet, tc.path, "", tc.viewer, nil)
			if r.Code != http.StatusOK {
				t.Fatalf("read = %d %s", r.Code, r.Body)
			}
			if tc.schema != "" {
				assertContractSchema(t, "/components/schemas/"+tc.schema, r.Body.Bytes())
			}
			items := []json.RawMessage{r.Body.Bytes()}
			if tc.field != "" {
				var page map[string]json.RawMessage
				decodeResponse(t, r, &page)
				if err := json.Unmarshal(page[tc.field], &items); err != nil {
					t.Fatal(err)
				}
			}
			gotIDs := make(map[string]bool, len(items))
			for _, item := range items {
				gotIDs[assertMessage(t, item)] = true
				if tc.schema == "" {
					assertContractSchema(t, "/components/schemas/Message", item)
				}
			}
			for _, id := range tc.wantIDs {
				if !gotIDs[id] {
					t.Errorf("missing message %s in %s", id, r.Body)
				}
			}
		})
	}
}
