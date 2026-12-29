package httpapi

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// The agent asks the human (the operator) a batch; the human answers.
func askBatchHTTP(t *testing.T, f mailboxAPIFixture, key, batch string) messageAdmissionDocument {
	t.Helper()
	body := fmt.Sprintf(`{"channel_id":%q,"recipient_member_ids":[%q],"content":{"format":"text/plain","text":"Questions for you."},"question_batch":%s}`,
		f.channelID, f.humanID, batch)
	r := f.api.request(http.MethodPost, "/v1/messages", body, f.agentHandle, map[string]string{"Idempotency-Key": key})
	if r.Code != http.StatusCreated {
		t.Fatalf("ask = %d %s", r.Code, r.Body.String())
	}
	assertContractSchema(t, "/components/schemas/MessageAdmissionResponse", r.Body.Bytes())
	var document messageAdmissionDocument
	decodeResponse(t, r, &document)
	return document
}

func qaBatchJSON(f mailboxAPIFixture) string {
	return fmt.Sprintf(`{"answerer_member_id":%q,"questions":[{"id":"q1","prompt":"Which default?","choices":[{"id":"a","label":"last_state","recommended":true},{"id":"b","label":"off"}]},{"id":"q2","prompt":"Anything else?"}]}`, f.humanID)
}

func TestQuestionBatchHTTPRoundTrip(t *testing.T) {
	f := newMailboxAPIFixture(t)
	sent := askBatchHTTP(t, f, "qa-ask", qaBatchJSON(f))
	batch := sent.Message.QuestionBatch
	if batch == nil || batch.State != "open" || batch.Answers != nil || batch.ClosedAt != nil || batch.ReplyStatus != nil ||
		len(batch.Questions[1].Choices) != 0 || batch.Questions[0].MultiSelect || !batch.Questions[0].Choices[0].Recommended {
		t.Fatalf("sent batch = %+v", batch)
	}
	queue := f.api.request(http.MethodGet, "/v1/members/"+f.humanID+"/question-batches", "", f.operator, nil)
	assertContractSchema(t, "/components/schemas/QuestionBatchPage", queue.Body.Bytes())
	if queue.Code != http.StatusOK || !strings.Contains(queue.Body.String(), `"total":1`) || !strings.Contains(queue.Body.String(), sent.Message.ID) {
		t.Fatalf("queue = %d %s", queue.Code, queue.Body.String())
	}
	if other := f.api.request(http.MethodGet, "/v1/members/"+f.humanID+"/question-batches", "", f.agentHandle, nil); other.Code != http.StatusForbidden {
		t.Fatalf("another member's queue = %d %s", other.Code, other.Body.String())
	}
	submit := func(key, body string) (int, string) {
		r := f.api.request(http.MethodPost, "/v1/messages/"+sent.Message.ID+"/question-batch:submit", body, f.operator, map[string]string{"Idempotency-Key": key})
		return r.Code, r.Body.String()
	}
	for name, body := range map[string]string{
		"unknown field":   `{"answers":[],"x":1}`,
		"null text":       `{"answers":[{"question_id":"q1","text":null}]}`,
		"incomplete":      `{"answers":[{"question_id":"q1","choice_ids":["a"]}]}`,
		"two choices":     `{"answers":[{"question_id":"q1","choice_ids":["a","b"]},{"question_id":"q2","text":"x"}]}`,
		"whitespace only": `{"answers":[{"question_id":"q1","choice_ids":["a"]},{"question_id":"q2","text":"  "}]}`,
	} {
		if code, response := submit("bad-"+strings.ReplaceAll(name, " ", "-"), body); code != http.StatusBadRequest {
			t.Fatalf("%s = %d %s", name, code, response)
		}
	}
	answers := `{"answers":[{"question_id":"q2","text":"Keep it."},{"question_id":"q1","choice_ids":["a"]}]}`
	code, body := submit("qa-submit", answers)
	if code != http.StatusOK || !strings.Contains(body, `"state":"answered"`) || !strings.Contains(body, `"reply_status":"sent"`) {
		t.Fatalf("submit = %d %s", code, body)
	}
	assertContractSchema(t, "/components/schemas/QuestionBatchResult", []byte(body))
	if replayCode, replay := submit("qa-submit", answers); replayCode != http.StatusOK || replay != body {
		t.Fatalf("replay = %d %s, original %s", replayCode, replay, body)
	}
	r := f.api.request(http.MethodGet, "/v1/messages/"+sent.Message.ID, "", f.operator, nil)
	assertContractSchema(t, "/components/schemas/Message", r.Body.Bytes())
	if !strings.Contains(r.Body.String(), `"state":"answered"`) || !strings.Contains(r.Body.String(), `"answers":[{"question_id":"q1"`) {
		t.Fatalf("answered message = %s", r.Body.String())
	}
	code, closed := submit("qa-submit-again", answers)
	if code != http.StatusConflict || !strings.Contains(closed, `"code":"question_batch_closed"`) || !strings.Contains(closed, `"state":"answered"`) {
		t.Fatalf("second submit = %d %s", code, closed)
	}
	assertContractSchema(t, "/components/schemas/Error", []byte(closed))
	withdraw := f.api.request(http.MethodPost, "/v1/messages/"+sent.Message.ID+"/question-batch:withdraw", `{}`, f.agentHandle, map[string]string{"Idempotency-Key": "qa-withdraw"})
	if withdraw.Code != http.StatusConflict {
		t.Fatalf("withdraw after answer = %d %s", withdraw.Code, withdraw.Body.String())
	}
}

func TestQuestionBatchHTTPWithdrawAndSendRefusals(t *testing.T) {
	f := newMailboxAPIFixture(t)
	sent := askBatchHTTP(t, f, "qa-ask-withdraw", qaBatchJSON(f))
	withdraw := func(body, key, handle string) (int, string) {
		r := f.api.request(http.MethodPost, "/v1/messages/"+sent.Message.ID+"/question-batch:withdraw", body, handle, map[string]string{"Idempotency-Key": key})
		return r.Code, r.Body.String()
	}
	if code, body := withdraw(`{"reason":"x"}`, "w-field", f.agentHandle); code != http.StatusBadRequest {
		t.Fatalf("withdraw with a field = %d %s", code, body)
	}
	if code, body := withdraw(`{}`, "w-answerer", f.operator); code != http.StatusForbidden {
		t.Fatalf("answerer withdraw = %d %s", code, body)
	}
	code, body := withdraw(`{}`, "w-ok", f.agentHandle)
	if code != http.StatusOK || !strings.Contains(body, `"state":"withdrawn"`) || strings.Contains(body, "reply_status") {
		t.Fatalf("withdraw = %d %s", code, body)
	}
	assertContractSchema(t, "/components/schemas/QuestionBatchResult", []byte(body))
	for name, batch := range map[string]string{
		"null choices":             fmt.Sprintf(`{"answerer_member_id":%q,"questions":[{"id":"q","prompt":"p","choices":null}]}`, f.humanID),
		"unknown field":            fmt.Sprintf(`{"answerer_member_id":%q,"questions":[{"id":"q","prompt":"p","due":"now"}]}`, f.humanID),
		"no questions":             fmt.Sprintf(`{"answerer_member_id":%q,"questions":[]}`, f.humanID),
		"answerer not a recipient": fmt.Sprintf(`{"answerer_member_id":%q,"questions":[{"id":"q","prompt":"p"}]}`, f.agentMember),
	} {
		body := fmt.Sprintf(`{"channel_id":%q,"recipient_member_ids":[%q],"content":{"format":"text/plain","text":"x"},"question_batch":%s}`,
			f.channelID, f.humanID, batch)
		r := f.api.request(http.MethodPost, "/v1/messages", body, f.agentHandle, map[string]string{"Idempotency-Key": "bad-" + strings.ReplaceAll(name, " ", "-")})
		if r.Code != http.StatusBadRequest {
			t.Fatalf("%s = %d %s", name, r.Code, r.Body.String())
		}
	}
	// A send without question_batch, or with null, is unchanged.
	plain := fmt.Sprintf(`{"channel_id":%q,"recipient_member_ids":[%q],"content":{"format":"text/plain","text":"plain"},"question_batch":null}`, f.channelID, f.humanID)
	r := f.api.request(http.MethodPost, "/v1/messages", plain, f.agentHandle, map[string]string{"Idempotency-Key": "plain-null"})
	if r.Code != http.StatusCreated || !strings.Contains(r.Body.String(), `"question_batch":null`) {
		t.Fatalf("plain send = %d %s", r.Code, r.Body.String())
	}
}

// Explicit null is refused everywhere the contract gives a default, and a
// refused request commits nothing; absent fields still take their defaults.
func TestQuestionBatchHTTPRefusesExplicitNull(t *testing.T) {
	f := newMailboxAPIFixture(t)
	sent := askBatchHTTP(t, f, "qa-null-ask", qaBatchJSON(f))
	post := func(action, body, key, handle string) (int, string) {
		r := f.api.request(http.MethodPost, "/v1/messages/"+sent.Message.ID+"/question-batch:"+action, body, handle, map[string]string{"Idempotency-Key": key})
		return r.Code, r.Body.String()
	}
	for index, body := range []string{`null`, `[]`, `{"x":1}`, `"{}"`} {
		if code, text := post("withdraw", body, fmt.Sprintf("w-bad-%d", index), f.agentHandle); code != http.StatusBadRequest {
			t.Fatalf("withdraw body %s = %d %s", body, code, text)
		}
	}
	for name, answer := range map[string]string{
		"text":       `{"question_id":"q2","text":null}`,
		"choice_ids": `{"question_id":"q2","choice_ids":null,"text":"custom"}`,
	} {
		body := `{"answers":[{"question_id":"q1","choice_ids":["a"]},` + answer + `]}`
		if code, text := post("submit", body, "s-null-"+strings.ReplaceAll(name, "_", "-"), f.operator); code != http.StatusBadRequest {
			t.Fatalf("submit null %s = %d %s", name, code, text)
		}
	}
	for name, question := range map[string]string{
		"multi_select": `{"id":"q","prompt":"p","multi_select":null}`,
		"recommended":  `{"id":"q","prompt":"p","choices":[{"id":"a","label":"A","recommended":null}]}`,
	} {
		body := fmt.Sprintf(`{"channel_id":%q,"recipient_member_ids":[%q],"content":{"format":"text/plain","text":"x"},"question_batch":{"answerer_member_id":%q,"questions":[%s]}}`,
			f.channelID, f.humanID, f.humanID, question)
		r := f.api.request(http.MethodPost, "/v1/messages", body, f.agentHandle, map[string]string{"Idempotency-Key": "null-" + strings.ReplaceAll(name, "_", "-")})
		if r.Code != http.StatusBadRequest {
			t.Fatalf("send null %s = %d %s", name, r.Code, r.Body.String())
		}
	}
	// Nothing above committed: the batch is still open, and an answer with
	// absent choice_ids and text closes it.
	code, text := post("submit", `{"answers":[{"question_id":"q2","text":"kept"},{"question_id":"q1","choice_ids":["b"]}]}`, "s-absent", f.operator)
	if code != http.StatusOK || !strings.Contains(text, `"state":"answered"`) {
		t.Fatalf("submit with absent fields = %d %s", code, text)
	}
}

func TestQuestionBatchHTTPInactiveAskerIsInternalError(t *testing.T) {
	f := newMailboxAPIFixture(t)
	sent := askBatchHTTP(t, f, "qa-inactive", qaBatchJSON(f))
	if _, err := f.api.store.DB().Exec(`UPDATE members SET status='dismissed', dismissed_at_us=updated_at_us WHERE member_id=?`, f.agentMember); err != nil {
		t.Fatal(err)
	}
	r := f.api.request(http.MethodPost, "/v1/messages/"+sent.Message.ID+"/question-batch:submit", `{"answers":[{"question_id":"q1","choice_ids":["a"]},{"question_id":"q2","text":"x"}]}`, f.operator, map[string]string{"Idempotency-Key": "qa-inactive-submit"})
	if r.Code != http.StatusInternalServerError || !strings.Contains(r.Body.String(), `"code":"internal_error"`) || !strings.Contains(r.Body.String(), "an internal server error occurred") {
		t.Fatalf("submit = %d %s", r.Code, r.Body.String())
	}
}

func TestQuestionBatchResultSchemaRequiresReplyExactlyWhenAnswered(t *testing.T) {
	schema := compileContractSchema(t, "/components/schemas/QuestionBatchResult")
	base := map[string]any{"message_id": "msg_00000000000000000000000000", "sequence": float64(1)}
	for _, state := range []string{"answered", "withdrawn", "dismissed"} {
		for _, status := range []bool{false, true} {
			for _, reply := range []bool{false, true} {
				value := map[string]any{}
				for key, v := range base {
					value[key] = v
				}
				value["state"] = state
				if status {
					value["reply_status"] = "sent"
				}
				if reply {
					value["reply_message_id"] = "msg_00000000000000000000000004"
				}
				valid := state == "answered" && status && reply || state != "answered" && !status && !reply
				if err := schema.Validate(value); (err == nil) != valid {
					t.Errorf("%v: valid=%v, error=%v", value, valid, err)
				}
			}
		}
	}
	for _, reply := range []any{nil, float64(1)} {
		value := map[string]any{"message_id": base["message_id"], "sequence": float64(1), "state": "answered", "reply_status": "sent", "reply_message_id": reply}
		if err := schema.Validate(value); err == nil {
			t.Errorf("accepted reply ID %v", reply)
		}
	}
}

func TestQuestionBatchHTTPDismiss(t *testing.T) {
	f := newMailboxAPIFixture(t)
	sent := askBatchHTTP(t, f, "ask-to-dismiss", qaBatchJSON(f))
	base := "/v1/messages/" + sent.Message.ID + "/question-batch:"
	post := func(action, body, key, handle string) (int, string) {
		r := f.api.request(http.MethodPost, base+action, body, handle, map[string]string{"Idempotency-Key": key})
		return r.Code, r.Body.String()
	}
	if code, body := post("dismiss", "{}", "dismiss-asker", f.agentHandle); code != http.StatusForbidden {
		t.Fatalf("asker dismiss = %d %s", code, body)
	}
	if code, body := post("dismiss", "null", "dismiss-null", f.operator); code != http.StatusBadRequest {
		t.Fatalf("dismiss with null body = %d %s", code, body)
	}
	code, body := post("dismiss", "{}", "dismiss", f.operator)
	if code != http.StatusOK || !strings.Contains(body, `"state":"dismissed"`) {
		t.Fatalf("dismiss = %d %s", code, body)
	}
	assertContractSchema(t, "/components/schemas/QuestionBatchResult", []byte(body))
	if code, replay := post("dismiss", "{}", "dismiss", f.operator); code != http.StatusOK || replay != body {
		t.Fatalf("dismiss replay = %d %s, want %s", code, replay, body)
	}
	for _, change := range []struct{ action, body, handle string }{
		{"dismiss", "{}", f.operator},
		{"withdraw", "{}", f.agentHandle},
		{"submit", `{"answers":[{"question_id":"q1","choice_ids":["a"]},{"question_id":"q2","text":"Yes"}]}`, f.operator},
	} {
		code, body := post(change.action, change.body, "after-dismiss", change.handle)
		if code != http.StatusConflict || !strings.Contains(body, `"code":"question_batch_closed"`) ||
			!strings.Contains(body, `"state":"dismissed"`) {
			t.Fatalf("%s after dismiss = %d %s", change.action, code, body)
		}
		assertContractSchema(t, "/components/schemas/Error", []byte(body))
	}
	for _, state := range []string{"open", "answered", "dismissed"} {
		queue := f.api.request(http.MethodGet, "/v1/members/"+f.humanID+"/question-batches?state="+state, "", f.operator, nil)
		body := queue.Body.String()
		if queue.Code != http.StatusOK || strings.Contains(body, sent.Message.ID) != (state == "dismissed") ||
			strings.Contains(body, `"total":null`) != (state != "open") {
			t.Fatalf("%s queue = %d %s", state, queue.Code, body)
		}
		assertContractSchema(t, "/components/schemas/QuestionBatchPage", queue.Body.Bytes())
	}
}
