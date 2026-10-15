package copilotbridge

import (
	"encoding/json"
	"testing"
)

// The mirrored Q&A inputs refuse an explicit null field, a null element and
// unknown fields, and keep defaults for absent fields; a plain send is
// unchanged.
func TestQuestionBatchMirrorsDecodeStrictly(t *testing.T) {
	send := func(question string) string {
		return `{"idempotency_key":"k","channel_id":"chn_global","recipient_member_ids":["mem_other"],"text":"t","question_batch":{"answerer_member_id":"mem_other","questions":[` + question + `]}}`
	}
	submit := func(answer string) string {
		return `{"message_id":"msg_source","idempotency_key":"k","answers":[` + answer + `]}`
	}
	for _, raw := range []string{
		send(`{"id":"q","prompt":"p","choices":null}`),
		send(`{"id":"q","prompt":"p","multi_select":null}`),
		send(`{"id":"q","prompt":"p","choices":[{"id":"a","label":"A","recommended":null}]}`),
		send(`{"id":"q","prompt":"p","choices":[null]}`),
		send(`null`),
		send(`{"id":"q","prompt":"p","due":"now"}`),
		submit(`{"question_id":"q","choice_ids":null,"text":"t"}`),
		submit(`{"question_id":"q","choice_ids":["a"],"text":null}`),
		submit(`null`),
	} {
		var input any = &sendInput{}
		if raw[2] == 'm' {
			input = &questionSubmitInput{}
		}
		if err := json.Unmarshal([]byte(raw), input); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	var absent sendInput
	if err := json.Unmarshal([]byte(send(`{"id":"q","prompt":"p"}`)), &absent); err != nil {
		t.Fatalf("absent fields refused: %v", err)
	}
	if encoded, _ := json.Marshal(absent.QuestionBatch.Questions[0]); string(encoded) != `{"id":"q","prompt":"p"}` {
		t.Fatalf("absent question forwarded as %s", encoded)
	}
	var answer questionSubmitInput
	if err := json.Unmarshal([]byte(submit(`{"question_id":"q","text":"t"}`)), &answer); err != nil {
		t.Fatalf("absent choice_ids refused: %v", err)
	}
	plain := `{"idempotency_key":"k","channel_id":"chn_global","recipient_member_ids":["mem_other"],"text":"t"}`
	var decoded sendInput
	if err := json.Unmarshal([]byte(plain), &decoded); err != nil {
		t.Fatal(err)
	}
	if encoded, _ := json.Marshal(decoded); string(encoded) != plain {
		t.Fatalf("plain send forwarded as %s", encoded)
	}
}
