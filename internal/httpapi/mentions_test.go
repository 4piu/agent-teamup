package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// The operator sends "Hi @Agent" to the agent, mentioning it.
func mentionBody(f mailboxAPIFixture, mentions string) string {
	return fmt.Sprintf(`{"channel_id":%q,"recipient_member_ids":[%q],"content":{"format":"text/plain","text":"Hi @Agent"},"mentions":%s}`,
		f.channelID, f.agentMember, mentions)
}

func TestMentionsHTTPSendReadAndFilter(t *testing.T) {
	f := newMailboxAPIFixture(t)
	span := fmt.Sprintf(`[{"start":3,"length":6,"kind":"member","id":%q}]`, f.agentMember)
	sent := f.api.request(http.MethodPost, "/v1/messages", mentionBody(f, span), f.operator, map[string]string{"Idempotency-Key": "mention-json"})
	if sent.Code != http.StatusCreated || !strings.Contains(sent.Body.String(), `"mentions":[{"start":3,"length":6,"kind":"member","id":"`+f.agentMember+`","name":"Mailbox agent","state":"active","source":"author"}]`) {
		t.Fatalf("send = %d %s", sent.Code, sent.Body.String())
	}
	assertContractSchema(t, "/components/schemas/MessageAdmissionResponse", sent.Body.Bytes())
	// Multipart carries the same field in its message part.
	message := mentionBody(f, span)
	body, contentType := multipartSend(t, message, testFile{name: "note.txt", contentType: "text/plain", data: []byte("x")})
	multipart := f.api.request(http.MethodPost, "/v1/messages", body, f.operator, map[string]string{"Idempotency-Key": "mention-multipart", "Content-Type": contentType})
	if multipart.Code != http.StatusCreated || !strings.Contains(multipart.Body.String(), `"source":"author"`) {
		t.Fatalf("multipart = %d %s", multipart.Code, multipart.Body.String())
	}
	plain := f.api.request(http.MethodPost, "/v1/messages", messageBody(f, "no-mention"), f.operator, map[string]string{"Idempotency-Key": "no-mention"})
	if plain.Code != http.StatusCreated || !strings.Contains(plain.Body.String(), `"mentions":[]`) {
		t.Fatalf("plain = %d %s", plain.Code, plain.Body.String())
	}
	filtered := f.api.request(http.MethodGet, "/v1/messages?mentions_member_id="+f.agentMember, "", f.operator, nil)
	if filtered.Code != http.StatusOK || strings.Count(filtered.Body.String(), `"accepted_sequence"`) != 2 || strings.Contains(filtered.Body.String(), "perform no-mention") {
		t.Fatalf("filter = %d %s", filtered.Code, filtered.Body.String())
	}
	var page struct {
		Messages []json.RawMessage `json:"messages"`
	}
	decodeResponse(t, filtered, &page)
	for _, message := range page.Messages {
		assertContractSchema(t, "/components/schemas/Message", message)
	}
	if bad := f.api.request(http.MethodGet, "/v1/messages?mentions_member_id=nobody", "", f.operator, nil); bad.Code != http.StatusBadRequest {
		t.Fatalf("invalid filter = %d", bad.Code)
	}
}

// null for the list or any field, unknown fields, and invalid spans are
// refused with 400 and commit nothing.
func TestMentionsHTTPRefusals(t *testing.T) {
	f := newMailboxAPIFixture(t)
	for name, mentions := range map[string]string{
		"null list":     `null`,
		"null start":    fmt.Sprintf(`[{"start":null,"length":6,"kind":"member","id":%q}]`, f.agentMember),
		"null id":       `[{"start":3,"length":6,"kind":"member","id":null}]`,
		"missing kind":  fmt.Sprintf(`[{"start":3,"length":6,"id":%q}]`, f.agentMember),
		"unknown field": fmt.Sprintf(`[{"start":3,"length":6,"kind":"member","id":%q,"name":"x"}]`, f.agentMember),
		"null element":  `[null]`,
		"wrong sigil":   fmt.Sprintf(`[{"start":2,"length":6,"kind":"member","id":%q}]`, f.agentMember),
		"unknown id":    `[{"start":3,"length":6,"kind":"member","id":"mem_00000000000000000000000000"}]`,
	} {
		key := "refuse-" + strings.ReplaceAll(name, " ", "-")
		if r := f.api.request(http.MethodPost, "/v1/messages", mentionBody(f, mentions), f.operator, map[string]string{"Idempotency-Key": key}); r.Code != http.StatusBadRequest {
			t.Fatalf("%s = %d %s", name, r.Code, r.Body.String())
		}
	}
	page := f.api.request(http.MethodGet, "/v1/messages?mentions_member_id="+f.agentMember, "", f.operator, nil)
	if strings.Contains(page.Body.String(), `"accepted_sequence"`) {
		t.Fatalf("a refused send committed: %s", page.Body.String())
	}
}
