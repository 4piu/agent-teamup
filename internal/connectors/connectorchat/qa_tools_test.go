package connectorchat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func sampleQuestionBatchInput() *QuestionBatchInput {
	return &QuestionBatchInput{AnswererMemberID: "mem_self", Questions: []QuestionInput{
		{ID: "q1", Prompt: "Which default?", Choices: []QuestionChoiceInput{{ID: "a", Label: "last_state", Recommended: true}, {ID: "b", Label: "off"}}},
		{ID: "q2", Prompt: "Anything else?"},
	}}
}

// A send without question_batch encodes exactly as before; with one, the
// batch is forwarded for the core to validate.
func TestEncodeSendCarriesAQuestionBatchOnlyWhenGiven(t *testing.T) {
	plain := SendRequest{IdempotencyKey: "k", ChannelID: "chn_a", RecipientMemberIDs: []string{"mem_self"}, Text: "hi"}
	body, _, err := EncodeSend(plain)
	if err != nil || strings.Contains(string(body), "question_batch") {
		t.Fatalf("plain body = %s, %v", body, err)
	}
	if want := `{"channel_id":"chn_a","content":{"format":"text/markdown","text":"hi"},"priority":"normal","recipient_member_ids":["mem_self"]}`; string(body) != want {
		t.Fatalf("plain body changed: %s", body)
	}
	asking := plain
	asking.QuestionBatch = sampleQuestionBatchInput()
	body, _, err = EncodeSend(asking)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		QuestionBatch struct {
			AnswererMemberID string `json:"answerer_member_id"`
			Questions        []struct {
				ID      string           `json:"id"`
				Choices []map[string]any `json:"choices"`
			} `json:"questions"`
		} `json:"question_batch"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil || decoded.QuestionBatch.AnswererMemberID != "mem_self" ||
		len(decoded.QuestionBatch.Questions) != 2 || decoded.QuestionBatch.Questions[0].Choices[0]["recommended"] != true ||
		decoded.QuestionBatch.Questions[1].Choices != nil {
		t.Fatalf("batch body = %s, %v", body, err)
	}
	asking.QuestionBatch = &QuestionBatchInput{AnswererMemberID: "mem_self"}
	if _, _, err := EncodeSend(asking); err == nil {
		t.Fatal("a batch without questions was encoded")
	}
	// The strict one-call decode accepts the batch and still refuses unknown fields in it.
	if err := validateOneCallInput("send", []byte(`{"idempotency_key":"k","channel_id":"c","recipient_member_ids":["m"],"text":"x","question_batch":{"answerer_member_id":"m","questions":[{"id":"q","prompt":"p"}]}}`)); err != nil {
		t.Fatalf("send with a batch refused: %v", err)
	}
	if err := validateOneCallInput("send", []byte(`{"idempotency_key":"k","channel_id":"c","recipient_member_ids":["m"],"text":"x","question_batch":{"answerer_member_id":"m","questions":[{"id":"q","prompt":"p","due":"now"}]}}`)); err == nil {
		t.Fatal("unknown batch field accepted")
	}
}

type questionRoom struct {
	submitted [][]QuestionAnswerInput
	withdrawn int
	result    map[string]any
	err       error
	page      map[string]any
}

func (room *questionRoom) SubmitQuestionBatch(_ context.Context, _ string, answers []QuestionAnswerInput, _ string) (map[string]any, error) {
	room.submitted = append(room.submitted, answers)
	return room.result, room.err
}

func (room *questionRoom) WithdrawQuestionBatch(context.Context, string, string) (map[string]any, error) {
	room.withdrawn++
	return room.result, room.err
}

func (room *questionRoom) QuestionBatches(context.Context, QuestionBatchesRequest) (map[string]any, error) {
	return room.page, room.err
}

func TestQuestionBatchToolsReportHonestly(t *testing.T) {
	ctx := context.Background()
	submit := []byte(`{"message_id":"msg_00000000000000000000000000","answers":[{"question_id":"q1","choice_ids":["a"]}],"idempotency_key":"k"}`)
	room := &questionRoom{}
	for _, input := range []string{
		`{"message_id":"nope","answers":[{"question_id":"q1"}],"idempotency_key":"k"}`,
		`{"message_id":"msg_00000000000000000000000000","answers":[],"idempotency_key":"k"}`,
		`{"message_id":"msg_00000000000000000000000000","answers":[{"question_id":"q1"}]}`,
		`{"message_id":"msg_00000000000000000000000000","answers":[{"question_id":"q1","note":"x"}],"idempotency_key":"k"}`,
	} {
		if _, err := ExecuteQuestionBatchTool(ctx, room, ToolQuestionBatchSubmit, []byte(input), reactionPresentation(4096)); err == nil {
			t.Errorf("accepted %s", input)
		}
	}
	if len(room.submitted) != 0 {
		t.Fatalf("invalid input reached the room %d times", len(room.submitted))
	}
	lost := &questionRoom{err: errors.New("connection reset")}
	if _, err := ExecuteQuestionBatchTool(ctx, lost, ToolQuestionBatchSubmit, submit, reactionPresentation(4096)); err == nil ||
		!strings.Contains(err.Error(), "outcome unknown") || !strings.Contains(err.Error(), "same idempotency_key") {
		t.Fatalf("lost answer = %v", err)
	}
	refused := &questionRoom{err: reactionAPIError{"question_batch_closed"}}
	if _, err := ExecuteQuestionBatchTool(ctx, refused, ToolQuestionBatchSubmit, submit, reactionPresentation(4096)); !errors.As(err, &reactionAPIError{}) ||
		strings.Contains(err.Error(), "outcome unknown") {
		t.Fatalf("refusal = %v", err)
	}
	for want, result := range map[string]map[string]any{
		"sent to the asker as msg_reply": {"message_id": "msg_q", "state": "answered", "sequence": 9, "reply_status": "sent", "reply_message_id": "msg_reply"},
	} {
		room := &questionRoom{result: result}
		rendered, err := ExecuteQuestionBatchTool(ctx, room, ToolQuestionBatchSubmit, submit, reactionPresentation(4096))
		if err != nil || !strings.Contains(rendered.Text, want) || room.submitted[0][0].ChoiceIDs[0] != "a" {
			t.Fatalf("submit = %q, %v", rendered.Text, err)
		}
	}
	withdraw := &questionRoom{result: map[string]any{"message_id": "msg_q", "state": "withdrawn", "sequence": 9}}
	rendered, err := ExecuteQuestionBatchTool(ctx, withdraw, ToolQuestionBatchWithdraw,
		[]byte(`{"message_id":"msg_00000000000000000000000000","idempotency_key":"k"}`), reactionPresentation(4096))
	if err != nil || !strings.Contains(rendered.Text, "Withdrew") || withdraw.withdrawn != 1 {
		t.Fatalf("withdraw = %q, %v", rendered.Text, err)
	}
	if _, err := ExecuteQuestionBatchTool(ctx, room, ToolQuestionBatches, []byte(`{"state":"closed"}`), reactionPresentation(4096)); err == nil {
		t.Fatal("unknown queue state accepted")
	}
}

func questionMessage(id string, sequence int64, state string) map[string]any {
	message := renderTestMessage(id, sequence, "chn_a", "2026-10-15T09:00:00Z", "Questions for you.")
	message["sender_member_id"] = "mem_other"
	message["recipient_member_ids"] = []string{"mem_self"}
	message["read_state"] = []any{map[string]any{"member_id": "mem_self", "state": "unread"}}
	batch := map[string]any{"answerer_member_id": "mem_self", "state": state, "sequence": sequence,
		"questions": []any{
			map[string]any{"id": "q1", "prompt": "Which default?", "multi_select": false, "choices": []any{
				map[string]any{"id": "a", "label": "last_state", "recommended": true}, map[string]any{"id": "b", "label": "off", "recommended": false}}},
			map[string]any{"id": "q2", "prompt": "Anything else?", "multi_select": false, "choices": []any{}},
		},
		"answers": nil, "closed_by_member_id": nil, "closed_at": nil, "reply_status": nil, "reply_message_id": nil}
	if state == "answered" {
		batch["answers"] = []any{map[string]any{"question_id": "q1", "choice_ids": []string{"a"}, "text": ""},
			map[string]any{"question_id": "q2", "choice_ids": []string{}, "text": "Line one\nLine two"}}
		batch["closed_by_member_id"], batch["closed_at"] = "mem_self", "2026-10-15T10:00:00Z"
		batch["reply_status"], batch["reply_message_id"] = "sent", "msg_reply"
	}
	message["question_batch"] = batch
	return message
}

// The batch block shows every question and choice with its exact ID, after
// the body, and is never excerpted; answers follow once given.
func TestRenderMessageShowsTheQuestionBatchWithIDs(t *testing.T) {
	rendered, err := RenderFullMessage(questionMessage("msg_q", 7, "open"), renderTestPresentation())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Questions for you (open, sequence 7):",
		`["q1"] Which default?  (single choice)` + "\n" + `  ["a"] last_state (recommended)` + "\n" + `  ["b"] off` + "\n",
		`["q2"] Anything else?  (text answer)` + "\n",
	} {
		if !strings.Contains(rendered.Text, want) {
			t.Fatalf("missing %q in\n%s", want, rendered.Text)
		}
	}
	if strings.Index(rendered.Text, "Questions for you.") > strings.Index(rendered.Text, "Questions for you (open") {
		t.Fatalf("batch precedes the body:\n%s", rendered.Text)
	}
	answered, err := RenderFullMessage(questionMessage("msg_q", 7, "answered"), renderTestPresentation())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`  Answer: ["a"]` + "\n", "  Answer text:\nLine one\nLine two\n", "Answered by you at 2026-10-15 10:00 UTC; reply msg_reply."} {
		if !strings.Contains(answered.Text, want) {
			t.Fatalf("missing %q in\n%s", want, answered.Text)
		}
	}
	// Under a tight budget the batch stays whole: the item is oversized, not cut.
	tight := renderTestPresentation()
	tight.MaxBytes = 200
	whole, err := RenderFullMessage(questionMessage("msg_q", 7, "open"), tight)
	if err != nil || !whole.Oversized || !strings.Contains(whole.Text, `["b"] off`) {
		t.Fatalf("tight render = %+v, %v", whole, err)
	}
}

// A queue page presents the largest prefix that fits; its continuation is
// the last presented accepted_sequence, and has_more stays true for withheld
// items.
func TestRenderQuestionBatchPageContinuesAfterThePresentedItem(t *testing.T) {
	page := QuestionBatchPage{Items: []map[string]any{questionMessage("msg_1", 10, "open"), questionMessage("msg_2", 20, "open"), questionMessage("msg_3", 30, "open")},
		NextAfterSequence: 30, HasMore: false, Total: ptrTotal(3)}
	full, err := RenderQuestionBatchPage(page, QuestionBatchesRequest{}, renderTestPresentation())
	if err != nil || !strings.Contains(full.Text, "3 open question batches for you in total.") || strings.Contains(full.Text, "More question batches") {
		t.Fatalf("full page = %q, %v", full.Text, err)
	}
	one, err := RenderQuestionBatchPage(QuestionBatchPage{Items: page.Items[:1], NextAfterSequence: 10, Total: ptrTotal(3)}, QuestionBatchesRequest{}, renderTestPresentation())
	if err != nil {
		t.Fatal(err)
	}
	p := renderTestPresentation()
	p.MaxBytes = one.EncodedBytes + 160
	partial, err := RenderQuestionBatchPage(page, QuestionBatchesRequest{}, p)
	if err != nil || partial.Oversized || !strings.Contains(partial.Text, `More question batches: call question_batches with {"after_sequence":10}.`) ||
		strings.Contains(partial.Text, "msg_2") {
		t.Fatalf("partial page = %q, %v", partial.Text, err)
	}
	empty, err := RenderQuestionBatchPage(QuestionBatchPage{Items: []map[string]any{}, NextAfterSequence: 30, Total: ptrTotal(0)},
		QuestionBatchesRequest{State: "answered", AfterSequence: 30}, renderTestPresentation())
	if err != nil || !strings.Contains(empty.Text, "No answered question batches in this page.") || !strings.Contains(empty.Text, "0 answered question batches") {
		t.Fatalf("empty page = %q, %v", empty.Text, err)
	}
}

// Explicit null is refused on every agent path (the shared validators and a
// typed decode, as the MCP SDK does) while absent fields keep their defaults.
func TestQuestionBatchAgentInputRefusesExplicitNull(t *testing.T) {
	send := func(question string) string {
		return fmt.Sprintf(`{"idempotency_key":"null-check","channel_id":"chn_00000000000000000000000000","recipient_member_ids":["mem_00000000000000000000000001"],"text":"Ask","question_batch":{"answerer_member_id":"mem_00000000000000000000000001","questions":[%s]}}`, question)
	}
	submit := func(answer string) string {
		return fmt.Sprintf(`{"message_id":"msg_00000000000000000000000000","idempotency_key":"null-check","answers":[%s]}`, answer)
	}
	for name, raw := range map[string]string{
		"choices":        send(`{"id":"q","prompt":"p","choices":null}`),
		"multi_select":   send(`{"id":"q","prompt":"p","multi_select":null}`),
		"recommended":    send(`{"id":"q","prompt":"p","choices":[{"id":"a","label":"A","recommended":null}]}`),
		"question id":    send(`{"id":null,"prompt":"p"}`),
		"choice label":   send(`{"id":"q","prompt":"p","choices":[{"id":"a","label":null}]}`),
		"null question":  send(`null`),
		"null choice":    send(`{"id":"q","prompt":"p","choices":[null]}`),
		"unknown field":  send(`{"id":"q","prompt":"p","due":"now"}`),
		"answer text":    submit(`{"question_id":"q","choice_ids":["a"],"text":null}`),
		"answer choices": submit(`{"question_id":"q","choice_ids":null,"text":"custom"}`),
		"null answer":    submit(`null`),
		"answer unknown": submit(`{"question_id":"q","text":"t","note":"x"}`),
	} {
		method := ToolQuestionBatchSubmit
		var typed any = &QuestionBatchSubmitInput{}
		if strings.HasPrefix(raw, `{"idempotency_key"`) {
			method, typed = "send", &SendRequest{}
		}
		if err := validateOneCallInput(method, []byte(raw)); err == nil {
			t.Errorf("%s: the shared validator accepted %s", name, raw)
		}
		if err := json.Unmarshal([]byte(raw), typed); err == nil {
			t.Errorf("%s: a typed decode accepted %s", name, raw)
		}
	}
	for _, raw := range []string{
		send(`{"id":"q","prompt":"p"}`),
		send(`{"id":"q","prompt":"p","choices":[{"id":"a","label":"A"}],"multi_select":true}`),
		submit(`{"question_id":"q","choice_ids":["a"]}`),
		submit(`{"question_id":"q","text":"custom"}`),
	} {
		method := ToolQuestionBatchSubmit
		if strings.HasPrefix(raw, `{"idempotency_key"`) {
			method = "send"
		}
		if err := validateOneCallInput(method, []byte(raw)); err != nil {
			t.Errorf("absent fields refused: %s: %v", raw, err)
		}
	}
}

// Scoped IDs are arbitrary UTF-8, so each is rendered as a JSON string that
// decodes back to the exact ID, and no two batches render alike.
func TestQuestionBatchIDsRenderAsExactJSONStrings(t *testing.T) {
	render := func(batch map[string]any) string {
		data, _ := json.Marshal(batch)
		var decoded renderQuestionBatch
		if err := json.Unmarshal(data, &decoded); err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		writeRenderedQuestionBatch(&out, &renderMessage{QuestionBatch: &decoded}, map[string]string{"mem_reader": "Reader"}, "mem_reader")
		return out.String()
	}
	batch := func(questionID string, choices []map[string]any) map[string]any {
		return map[string]any{"answerer_member_id": "mem_reader", "state": "open", "sequence": 1,
			"questions": []map[string]any{{"id": questionID, "prompt": "Pick", "choices": choices, "multi_select": true}}}
	}
	first := render(batch("q", []map[string]any{{"id": "a] b", "label": "c"}}))
	second := render(batch("q", []map[string]any{{"id": "a", "label": "b] c"}}))
	if first == second {
		t.Fatalf("different choice IDs render identically:\n%s", first)
	}
	ids := []string{"a] b", `say "hi"`, "line\nbreak", "two words", "café ✅", `back\slash`, "<tag>&", "nul\x00", "bell\a", "del\x7f"}
	choices := make([]map[string]any, len(ids))
	for index, id := range ids {
		choices[index] = map[string]any{"id": id, "label": "label"}
	}
	questionID := "q]\n\"1"
	answered := batch(questionID, choices)
	answered["state"], answered["closed_by_member_id"], answered["reply_status"], answered["reply_message_id"] = "answered", "mem_reader", "sent", "msg_reply"
	answered["answers"] = []map[string]any{{"question_id": questionID, "choice_ids": ids[:3], "text": ""}}
	lines := strings.Split(render(answered), "\n")
	decodeToken := func(line string) string {
		var id string
		if err := json.NewDecoder(strings.NewReader(strings.TrimPrefix(strings.TrimLeft(line, " "), "["))).Decode(&id); err != nil {
			t.Fatalf("line %q: %v", line, err)
		}
		return id
	}
	if got := decodeToken(lines[1]); got != questionID {
		t.Fatalf("question ID decoded %q from %q", got, lines[1])
	}
	for index, id := range ids {
		if got := decodeToken(lines[2+index]); got != id {
			t.Fatalf("choice ID decoded %q, want %q, from %q", got, id, lines[2+index])
		}
	}
	answer := lines[2+len(ids)]
	var submitted []string
	if !strings.HasPrefix(answer, "  Answer: ") || json.Unmarshal([]byte(strings.TrimPrefix(answer, "  Answer: ")), &submitted) != nil ||
		strings.Join(submitted, "\x00") != strings.Join(ids[:3], "\x00") {
		t.Fatalf("submitted choices line %q decoded %q", answer, submitted)
	}
}

func ptrTotal(n int64) *int64 { return &n }

// An answered page carries no count and prints no total line.
func TestRenderQuestionBatchPageOmitsTheTotalWhenNotCounted(t *testing.T) {
	page := QuestionBatchPage{Items: []map[string]any{questionMessage("msg_1", 10, "answered")}, NextAfterSequence: 10}
	got, err := RenderQuestionBatchPage(page, QuestionBatchesRequest{State: "answered"}, renderTestPresentation())
	if err != nil || strings.Contains(got.Text, "in total") {
		t.Fatalf("answered page = %q, %v", got.Text, err)
	}
}

func TestQuestionBatchesListsDismissedSets(t *testing.T) {
	message := questionMessage("msg_q", 7, "dismissed")
	batch := message["question_batch"].(map[string]any)
	batch["closed_by_member_id"] = "mem_self"
	batch["closed_at"] = "2026-10-15T10:00:00Z"
	room := &questionRoom{page: map[string]any{
		"items": []map[string]any{message}, "next_after_sequence": 7, "has_more": false, "total": nil,
	}}
	got, err := ExecuteQuestionBatchTool(context.Background(), room, ToolQuestionBatches,
		[]byte(`{"state":"dismissed"}`), renderTestPresentation())
	if err != nil || !strings.Contains(got.Text, "Dismissed by you.") {
		t.Fatalf("dismissed question list = %q, %v", got.Text, err)
	}
}
