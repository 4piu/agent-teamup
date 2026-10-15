package httpapi

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/messagewire"
)

const reactionThumbsUp = "\U0001F44D"

func reactionRequest(t *testing.T, f mailboxAPIFixture, method, messageID, emoji, key, handle string) (int, string) {
	t.Helper()
	headers := map[string]string{}
	if key != "" {
		headers["Idempotency-Key"] = key
	}
	r := f.api.request(method, "/v1/messages/"+messageID+"/reactions", `{"emoji":"`+emoji+`"}`, handle, headers)
	return r.Code, r.Body.String()
}

func TestReactionsHTTPRoundTrip(t *testing.T) {
	f := newMailboxAPIFixture(t)
	id := admitMailboxMessage(t, f, "react-http").Message.ID
	code, body := reactionRequest(t, f, http.MethodPost, id, reactionThumbsUp, "http-add", f.agentHandle)
	if code != http.StatusOK || !strings.Contains(body, `"changed":true`) {
		t.Fatalf("add = %d %s", code, body)
	}
	assertContractSchema(t, "/components/schemas/ReactionReceipt", []byte(body))
	if replayCode, replay := reactionRequest(t, f, http.MethodPost, id, reactionThumbsUp, "http-add", f.agentHandle); replayCode != http.StatusOK || replay != body {
		t.Fatalf("replay = %d %s, original %s", replayCode, replay, body)
	}

	// The same message reads differently only in reacted_by_caller.
	read := func(handle string) messagewire.Message {
		r := f.api.request(http.MethodGet, "/v1/messages/"+id, "", handle, nil)
		if r.Code != http.StatusOK {
			t.Fatalf("get = %d %s", r.Code, r.Body.String())
		}
		assertContractSchema(t, "/components/schemas/Message", r.Body.Bytes())
		var message messagewire.Message
		decodeResponse(t, r, &message)
		return message
	}
	mine, theirs := read(f.agentHandle), read(f.operator)
	if mine.Reactions.Sequence != theirs.Reactions.Sequence || !mine.Reactions.Items[0].ReactedByCaller ||
		theirs.Reactions.Items[0].ReactedByCaller || mine.Reactions.Items[0].MemberIDs[0] != f.agentMember {
		t.Fatalf("agent %+v, operator %+v", mine.Reactions, theirs.Reactions)
	}
	r := f.api.request(http.MethodGet, "/v1/messages?limit=10", "", f.agentHandle, nil)
	if r.Code != http.StatusOK || !strings.Contains(r.Body.String(), `"reacted_by_caller":true`) {
		t.Fatalf("history = %d %s", r.Code, r.Body.String())
	}

	// Remove takes the emoji in a JSON body.
	code, body = reactionRequest(t, f, http.MethodDelete, id, reactionThumbsUp, "http-remove", f.agentHandle)
	if code != http.StatusOK || !strings.Contains(body, `"changed":true`) {
		t.Fatalf("remove = %d %s", code, body)
	}
	r = f.api.request(http.MethodGet, "/v1/messages/"+id+"/reactions", "", f.operator, nil)
	assertContractSchema(t, "/components/schemas/ReactionSummaryPage", r.Body.Bytes())
	if r.Code != http.StatusOK || !strings.Contains(r.Body.String(), `"items":[]`) || strings.Contains(r.Body.String(), `"sequence":0`) {
		t.Fatalf("summaries after removal = %d %s", r.Code, r.Body.String())
	}
}

func TestReactionsHTTPErrors(t *testing.T) {
	f := newMailboxAPIFixture(t)
	id := admitMailboxMessage(t, f, "react-errors").Message.ID
	for name, test := range map[string]struct {
		method, messageID, body, key string
		status                       int
		code                         string
	}{
		"invalid emoji":     {http.MethodPost, id, `{"emoji":"a"}`, "e1", http.StatusBadRequest, "invalid_emoji"},
		"unqualified heart": {http.MethodPost, id, `{"emoji":"❤"}`, "e2", http.StatusBadRequest, "invalid_emoji"},
		"missing key":       {http.MethodPost, id, `{"emoji":"` + reactionThumbsUp + `"}`, "", http.StatusBadRequest, "invalid_request"},
		"unknown field":     {http.MethodPost, id, `{"emoji":"` + reactionThumbsUp + `","x":1}`, "e3", http.StatusBadRequest, "invalid_request"},
		"missing emoji":     {http.MethodDelete, id, `{}`, "e4", http.StatusBadRequest, "invalid_request"},
		"unknown message":   {http.MethodPost, "msg_00000000000000000000000000", `{"emoji":"` + reactionThumbsUp + `"}`, "e5", http.StatusNotFound, "not_found"},
	} {
		t.Run(name, func(t *testing.T) {
			headers := map[string]string{}
			if test.key != "" {
				headers["Idempotency-Key"] = test.key
			}
			r := f.api.request(test.method, "/v1/messages/"+test.messageID+"/reactions", test.body, f.agentHandle, headers)
			if r.Code != test.status || !strings.Contains(r.Body.String(), `"code":"`+test.code+`"`) {
				t.Fatalf("%d %s", r.Code, r.Body.String())
			}
			assertContractSchema(t, "/components/schemas/Error", r.Body.Bytes())
		})
	}
	if code, _ := reactionRequest(t, f, http.MethodPost, id, reactionThumbsUp, "conflict", f.agentHandle); code != http.StatusOK {
		t.Fatal(code)
	}
	if code, body := reactionRequest(t, f, http.MethodPost, id, "✅", "conflict", f.agentHandle); code != http.StatusConflict ||
		!strings.Contains(body, `"code":"idempotency_conflict"`) {
		t.Fatalf("digest conflict = %d %s", code, body)
	}
	if r := f.api.request(http.MethodGet, "/v1/messages/"+id+"/reactions?emoji=", "", f.agentHandle, nil); r.Code != http.StatusBadRequest ||
		!strings.Contains(r.Body.String(), `"code":"invalid_emoji"`) {
		t.Fatalf("empty emoji filter = %d %s", r.Code, r.Body.String())
	}
	if r := f.api.request(http.MethodPut, "/v1/messages/"+id+"/reactions", "", f.agentHandle, nil); r.Code != http.StatusMethodNotAllowed {
		t.Fatalf("PUT = %d %s", r.Code, r.Body.String())
	}
}

// A cursor from an earlier reaction state is refused with 409
// reactions_changed; the reactor listing names who reacted.
func TestReactionsHTTPPagingAndReactors(t *testing.T) {
	f := newMailboxAPIFixture(t)
	id := admitMailboxMessage(t, f, "react-paging").Message.ID
	for index, value := range []string{reactionThumbsUp, "✅", "\U0001F440"} {
		if code, body := reactionRequest(t, f, http.MethodPost, id, value, "page-"+string(rune('a'+index)), f.operator); code != http.StatusOK {
			t.Fatalf("add = %d %s", code, body)
		}
	}
	r := f.api.request(http.MethodGet, "/v1/messages/"+id+"/reactions?limit=1", "", f.operator, nil)
	var page struct {
		NextCursor *string `json:"next_cursor"`
	}
	decodeResponse(t, r, &page)
	if r.Code != http.StatusOK || page.NextCursor == nil {
		t.Fatalf("first page = %d %s", r.Code, r.Body.String())
	}
	if code, body := reactionRequest(t, f, http.MethodPost, id, reactionThumbsUp, "page-agent", f.agentHandle); code != http.StatusOK {
		t.Fatalf("change = %d %s", code, body)
	}
	r = f.api.request(http.MethodGet, "/v1/messages/"+id+"/reactions?limit=1&cursor="+url.QueryEscape(*page.NextCursor), "", f.operator, nil)
	if r.Code != http.StatusConflict || !strings.Contains(r.Body.String(), `"code":"reactions_changed"`) {
		t.Fatalf("stale cursor = %d %s", r.Code, r.Body.String())
	}
	assertContractSchema(t, "/components/schemas/Error", r.Body.Bytes())
	r = f.api.request(http.MethodGet, "/v1/messages/"+id+"/reactions?emoji="+url.QueryEscape(reactionThumbsUp), "", f.agentHandle, nil)
	assertContractSchema(t, "/components/schemas/ReactorPage", r.Body.Bytes())
	if r.Code != http.StatusOK || !strings.Contains(r.Body.String(), `"member_id":"`+f.humanID+`"`) ||
		!strings.Contains(r.Body.String(), `"member_id":"`+f.agentMember+`"`) || !strings.Contains(r.Body.String(), `"display_name":"Mailbox agent"`) {
		t.Fatalf("reactors = %d %s", r.Code, r.Body.String())
	}
}
