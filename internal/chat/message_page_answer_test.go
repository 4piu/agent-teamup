package chat

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
)

func TestMessagePageQuestionAnswersKeepStatementCount(t *testing.T) {
	const pageSize, answerCount = 50, 20
	pr := newPageRoom(t, pageSize, false)
	sources, replies := pr.ids[:answerCount], pr.ids[pageSize-answerCount:]
	db := pr.store.DB()
	for _, reply := range replies {
		if _, err := db.Exec("DELETE FROM question_batches WHERE message_id = ?", reply); err != nil {
			t.Fatal(err)
		}
	}
	filter := MessageFilter{Limit: pageSize, Viewer: EventViewer{MemberID: pr.boot.Human.ID, Kind: ViewerPerson}}
	read := func() ([]string, map[string]string) {
		t.Helper()
		tx := pr.tx(t)
		defer tx.Rollback()
		counter := &countingQueryer{db: tx}
		page, err := listMessages(pr.ctx, counter, filter)
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Messages) != pageSize || page.HasMore {
			t.Fatalf("page size = %d, has_more = %v", len(page.Messages), page.HasMore)
		}
		answers := make(map[string]string)
		for _, message := range page.Messages {
			data, err := json.Marshal(message.Document())
			if err != nil {
				t.Fatal(err)
			}
			var document struct {
				Answer json.RawMessage `json:"question_batch_answer"`
			}
			if err := json.Unmarshal(data, &document); err != nil {
				t.Fatal(err)
			}
			if len(document.Answer) == 0 || bytes.Equal(document.Answer, []byte("null")) {
				continue
			}
			var answer struct {
				SourceID string `json:"source_message_id"`
			}
			if err := json.Unmarshal(document.Answer, &answer); err != nil {
				t.Fatal(err)
			}
			answers[message.ID] = answer.SourceID
		}
		t.Logf("page of %d with %d answers: %d statements", pageSize, len(answers), len(counter.texts))
		return counter.texts, answers
	}
	baseline, empty := read()
	if len(empty) != 0 {
		t.Fatalf("answers before any batch closed = %v", empty)
	}
	want := make(map[string]string, answerCount)
	for i, source := range sources {
		reply := replies[i]
		if _, err := db.Exec(`UPDATE question_batches SET state='answered',
answers_json='[{"question_id":"q1","choice_ids":["a"]}]', closed_sequence=created_sequence+1,
closed_by_member_id=answerer_member_id, closed_at_us=1, reply_status='sent', reply_message_id=?
WHERE message_id=?`, reply, source); err != nil {
			t.Fatal(err)
		}
		want[reply] = source
	}
	withAnswers, answers := read()
	if !reflect.DeepEqual(answers, want) {
		t.Fatalf("answers = %v, want %v", answers, want)
	}
	if len(withAnswers) > 12 || !reflect.DeepEqual(withAnswers, baseline) {
		t.Fatalf("statements with answers = %d, baseline = %d, want the same statements and at most 12",
			len(withAnswers), len(baseline))
	}
}
