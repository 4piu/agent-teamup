package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
)

const messageBatchRoute = "/v1/messages:batch-get"

func TestBatchGetMessagesMatchesSingleReads(t *testing.T) {
	f := newMailboxAPIFixture(t)
	first := admitMailboxMessage(t, f, "batch-first").Message.ID
	second := admitMailboxMessage(t, f, "batch-second").Message.ID
	createInChannel := func(name string) (channelID, messageID string) {
		t.Helper()
		response := f.api.request(http.MethodPost, "/v1/channels", fmt.Sprintf(`{"name":%q}`, name),
			f.operator, map[string]string{"Idempotency-Key": "channel-" + name})
		if response.Code != http.StatusCreated {
			t.Fatalf("create channel: %d %s", response.Code, response.Body)
		}
		var channel channelDocument
		decodeResponse(t, response, &channel)
		inChannel := f
		inChannel.channelID = channel.ID
		return channel.ID, admitMailboxMessage(t, inChannel, name).Message.ID
	}
	privateChannel, private := createInChannel("batch-private")
	deletingChannel, deleted := createInChannel("batch-deleted")
	if _, err := f.api.store.DB().Exec("UPDATE channels SET kind='private_mail', private_member_id=? WHERE channel_id=?", f.agentMember, privateChannel); err != nil {
		t.Fatal(err)
	}
	if _, err := f.api.store.DB().Exec("INSERT INTO channel_deletions(channel_id,started_at_us) VALUES(?,1)", deletingChannel); err != nil {
		t.Fatal(err)
	}
	if code, body := reactionRequest(t, f, http.MethodPost, second, reactionThumbsUp, "batch-reaction", f.agentHandle); code != http.StatusOK {
		t.Fatalf("react: %d %s", code, body)
	}

	const malformed = " malformed; with spaces "
	const unknown = "msg_00000000000000000000000000"
	ids := []string{second, malformed, private, deleted, first, unknown}
	for _, tc := range []struct {
		name, handle string
		ids          []string
		missing      []string
	}{
		{"person", f.operator, ids, []string{malformed, private, deleted, unknown}},
		{"agent", f.agentHandle, ids, []string{malformed, deleted, unknown}},
		{"all readable", f.operator, []string{second, first}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ids := tc.ids
			response := f.api.request(http.MethodGet, messageBatchRoute+"?message_ids="+url.QueryEscape(strings.Join(ids, ",")), "", tc.handle, nil)
			if response.Code != http.StatusOK {
				t.Fatalf("batch read: %d %s", response.Code, response.Body)
			}
			assertContractSchema(t, "/paths/~1v1~1messages:batch-get/get/responses/200/content/application~1json/schema", response.Body.Bytes())
			var got struct {
				Messages []json.RawMessage `json:"messages"`
				Missing  []string          `json:"missing_message_ids"`
			}
			decodeResponse(t, response, &got)
			if !slices.Equal(got.Missing, tc.missing) || len(got.Messages)+len(got.Missing) != len(ids) {
				t.Fatalf("batch results: %s", response.Body)
			}
			found := 0
			for _, id := range ids {
				single := f.api.request(http.MethodGet, "/v1/messages/"+url.PathEscape(id), "", tc.handle, nil)
				if slices.Contains(tc.missing, id) {
					if single.Code != http.StatusNotFound {
						t.Fatalf("single read of missing ID %s = %d %s", id, single.Code, single.Body)
					}
					continue
				}
				if single.Code != http.StatusOK || !bytes.Equal(got.Messages[found], bytes.TrimSpace(single.Body.Bytes())) {
					t.Fatalf("batch message %s = %s, single read = %d %s", id, got.Messages[found], single.Code, single.Body)
				}
				found++
			}
		})
	}
}

func TestBatchGetMessagesQueryRefusals(t *testing.T) {
	f := newMailboxAPIFixture(t)
	distinct := make([]string, 101)
	for i := range distinct {
		distinct[i] = fmt.Sprintf("id%d", i)
	}
	const listError = "message_ids must name 1 to 100 distinct message IDs."
	for _, tc := range []struct{ name, query, message string }{
		{"absent", "", listError},
		{"empty", "?message_ids=", listError},
		{"too many", "?message_ids=" + strings.Join(distinct, ","), listError},
		{"too long", "?message_ids=" + url.QueryEscape(strings.Repeat("é", 4001)), listError},
		{"duplicate ID", "?message_ids=x,y,x", listError},
		{"empty entry", "?message_ids=x,,y", listError},
		{"raw semicolon", "?message_ids=a;b", listError},
		{"invalid percent escape", "?message_ids=%zz", listError},
		{"invalid UTF-8", "?message_ids=%ff", listError},
		{"repeated parameter", "?message_ids=x&message_ids=y", `query parameter "message_ids" must appear exactly once`},
		{"extra parameter", "?message_ids=x&other=y", `unsupported query parameter "other"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := f.api.request(http.MethodGet, messageBatchRoute+tc.query, "", f.operator, nil)
			var body struct {
				Error struct{ Code, Message string }
			}
			decodeResponse(t, r, &body)
			if r.Code != http.StatusBadRequest || body.Error.Code != "invalid_request" || body.Error.Message != tc.message {
				t.Fatalf("response = %d %s", r.Code, r.Body)
			}
		})
	}
	r := f.api.request(http.MethodGet, messageBatchRoute+"?message_ids="+strings.Join(distinct[:100], ","), "", f.operator, nil)
	if r.Code != http.StatusOK {
		t.Fatalf("100 IDs = %d %s", r.Code, r.Body)
	}
	var body struct {
		Messages []json.RawMessage `json:"messages"`
		Missing  []string          `json:"missing_message_ids"`
	}
	decodeResponse(t, r, &body)
	if body.Messages == nil || len(body.Messages) != 0 || !slices.Equal(body.Missing, distinct[:100]) {
		t.Fatalf("100 missing IDs = %s", r.Body)
	}
	maxLength := strings.Repeat("é", 4000)
	r = f.api.request(http.MethodGet, messageBatchRoute+"?message_ids="+url.QueryEscape(maxLength), "", f.operator, nil)
	if r.Code != http.StatusOK {
		t.Fatalf("4000 decoded characters = %d %s", r.Code, r.Body)
	}
	decodeResponse(t, r, &body)
	if !slices.Equal(body.Missing, []string{maxLength}) {
		t.Fatal("maximum-length malformed ID was not returned verbatim")
	}
}
