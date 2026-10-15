package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// The backfill route is operator-only, strict, and pages a dry run that an
// apply then writes once.
func TestMentionBackfillHTTP(t *testing.T) {
	f := newMailboxAPIFixture(t)
	if sent := f.api.request(http.MethodPost, "/v1/messages", messageBody(f, "@Mailbox hello"), f.operator, map[string]string{"Idempotency-Key": "old"}); sent.Code != http.StatusCreated {
		t.Fatalf("send = %d %s", sent.Code, sent.Body.String())
	}
	mapping := fmt.Sprintf(`[{"id":"agent","token":"@Mailbox","member_id":%q}]`, f.agentMember)
	post := func(handle, body string, headers map[string]string) (int, string) {
		r := f.api.request(http.MethodPost, "/v1/operator/mentions-backfill", body, handle, headers)
		return r.Code, r.Body.String()
	}
	if code, body := post(f.agentHandle, `{"mode":"dry_run","mapping":`+mapping+`}`, nil); code != http.StatusForbidden {
		t.Fatalf("agent dry run = %d %s", code, body)
	}
	for name, body := range map[string]string{
		"unknown mode":  `{"mode":"preview","mapping":` + mapping + `}`,
		"null mapping":  `{"mode":"dry_run","mapping":null}`,
		"null rule ID":  `{"mode":"dry_run","mapping":[{"id":null,"current_names":true}]}`,
		"unknown field": `{"mode":"dry_run","mapping":[{"id":"a","current_names":true,"regex":"x"}]}`,
		"bad before":    `{"mode":"dry_run","mapping":[{"id":"a","token":"@M","member_id":"` + f.agentMember + `","before":"yesterday"}]}`,
		"top unknown":   `{"mode":"dry_run","mapping":` + mapping + `,"force":true}`,
	} {
		if code, text := post(f.operator, body, nil); code != http.StatusBadRequest {
			t.Errorf("%s = %d %s", name, code, text)
		}
	}
	code, text := post(f.operator, `{"mode":"dry_run","mapping":`+mapping+`}`, nil)
	if code != http.StatusOK {
		t.Fatalf("dry run = %d %s", code, text)
	}
	assertContractSchema(t, "/components/schemas/MentionBackfillPreview", []byte(text))
	var preview struct {
		ThroughSequence int64  `json:"through_sequence"`
		Digest          string `json:"digest"`
		Items           []struct {
			Kind string `json:"kind"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(text), &preview); err != nil || len(preview.Items) != 1 || preview.Items[0].Kind != "candidate" {
		t.Fatalf("preview = %s", text)
	}
	apply := fmt.Sprintf(`{"mode":"apply","mapping":%s,"through_sequence":%d,"expected_digest":%q}`, mapping, preview.ThroughSequence, preview.Digest)
	if code, text := post(f.operator, apply, nil); code != http.StatusBadRequest {
		t.Fatalf("apply without a key = %d %s", code, text)
	}
	wrong := strings.Replace(apply, preview.Digest, strings.Repeat("0", 64), 1)
	if code, text := post(f.operator, wrong, map[string]string{"Idempotency-Key": "wrong"}); code != http.StatusConflict || !strings.Contains(text, `"backfill_digest_mismatch"`) {
		t.Fatalf("wrong digest = %d %s", code, text)
	}
	code, text = post(f.operator, apply, map[string]string{"Idempotency-Key": "apply"})
	if code != http.StatusOK || !strings.Contains(text, `"applied_spans":1,"changed_messages":1`) {
		t.Fatalf("apply = %d %s", code, text)
	}
	assertContractSchema(t, "/components/schemas/MentionBackfillResult", []byte(text))
	if code, replay := post(f.operator, apply, map[string]string{"Idempotency-Key": "apply"}); code != http.StatusOK || replay != text {
		t.Fatalf("replay = %d %s", code, replay)
	}
	// A continuation whose set changed is refused with 409.
	stale := fmt.Sprintf(`{"mode":"dry_run","mapping":%s,"through_sequence":%d,"expected_digest":%q,"cursor":"MTow"}`, mapping, preview.ThroughSequence, preview.Digest)
	if code, text := post(f.operator, stale, nil); code != http.StatusConflict || !strings.Contains(text, `"backfill_preview_changed"`) {
		t.Fatalf("stale continuation = %d %s", code, text)
	}
}
