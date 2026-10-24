package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/activity"
	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/session"
)

type mailboxAPIFixture struct {
	api         *apiFixture
	operator    string
	humanID     string
	agentHandle string
	agentMember string
	channelID   string
}

func credentialFromHandle(t *testing.T, handle string) session.Credential {
	t.Helper()
	credential, err := session.ParseAuthorizationValues([]string{session.AuthorizationScheme + " " + handle})
	if err != nil {
		t.Fatal(err)
	}
	return credential
}

func installReadyHandler(t *testing.T, fixture *apiFixture, ready *bool) {
	t.Helper()
	server, err := New(Config{Repository: fixture.repo, Ready: func() bool { return *ready }})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	server.Register(mux)
	fixture.server = server
	fixture.handler = mux
}

func newMailboxAPIFixture(t *testing.T) mailboxAPIFixture {
	t.Helper()
	api := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
	operator, humanID := bootstrapOperator(t, api, true)
	channels := api.request(http.MethodGet, "/v1/channels", "", operator, nil)
	var channelList struct {
		Channels []channelDocument `json:"channels"`
	}
	decodeResponse(t, channels, &channelList)
	if channels.Code != http.StatusOK || len(channelList.Channels) != 1 {
		t.Fatalf("channels status=%d body=%s", channels.Code, channels.Body.String())
	}
	agent := api.joinAndBootstrap(
		`{"adapter_id":"fixture.local","adapter_version":"1","subject_namespace":"fixture","subject_value":"mailbox-agent","display_name":"Mailbox agent"}`)
	if agent.Code != http.StatusCreated {
		t.Fatalf("agent bootstrap status=%d body=%s", agent.Code, agent.Body.String())
	}
	var bootstrap struct {
		SessionHandle string `json:"session_handle"`
		Member        struct {
			ID string `json:"id"`
		} `json:"member"`
	}
	decodeResponse(t, agent, &bootstrap)
	evidence := time.Now().UTC().Format(time.RFC3339Nano)
	status := `{"status":"idle","reason":null,"observed_at":"` + evidence + `","native_support":{"start":true,"queue":true,"steer":true,"interrupt":true}}`
	published := api.request(http.MethodPut, "/v1/session/agent-status", status, bootstrap.SessionHandle, nil)
	if published.Code != http.StatusOK {
		t.Fatalf("publish status=%d body=%s", published.Code, published.Body.String())
	}
	return mailboxAPIFixture{api: api, operator: operator, humanID: humanID,
		agentHandle: bootstrap.SessionHandle, agentMember: bootstrap.Member.ID,
		channelID: channelList.Channels[0].ID}
}

type messageAdmissionDocument struct {
	Message  messageDocument `json:"message"`
	Replayed bool            `json:"idempotency_replayed"`
}

func messageBody(f mailboxAPIFixture, key string) string {
	return `{"channel_id":"` + f.channelID + `","recipient_member_ids":["` + f.agentMember + `"],"priority":"normal","content":{"format":"text/plain","text":"perform ` + key + `"}}`
}

func admitMailboxMessage(t *testing.T, f mailboxAPIFixture, key string) messageAdmissionDocument {
	t.Helper()
	r := f.api.request(http.MethodPost, "/v1/messages", messageBody(f, key), f.operator, map[string]string{"Idempotency-Key": key})
	if r.Code != http.StatusCreated {
		t.Fatalf("admission=%d %s", r.Code, r.Body.String())
	}
	assertContractSchema(t, "/components/schemas/MessageAdmissionResponse", r.Body.Bytes())
	var d messageAdmissionDocument
	decodeResponse(t, r, &d)
	if len(d.Message.ReadState) != 1 || d.Message.ReadState[0].MemberID != f.agentMember || d.Message.ReadState[0].State != chat.EntryUnread {
		t.Fatalf("admission=%#v", d)
	}
	return d
}

func TestReplyDeadlineHTTPDistinguishesEmptyInvalidAndOversized(t *testing.T) {
	f := newMailboxAPIFixture(t)
	for _, tc := range []struct{ name, field, reason string }{
		{"empty", `,"reply_by":""`, "invalid_time"},
		{"oversized", `,"reply_within_ms":9223372036854775808`, "out_of_range"},
		{"fraction", `,"reply_within_ms":1.5`, "invalid_duration"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := strings.TrimSuffix(messageBody(f, "deadline-"+tc.name), "}") + tc.field + "}"
			response := f.api.request(http.MethodPost, "/v1/messages", body, f.operator, map[string]string{"Idempotency-Key": "deadline-" + tc.name})
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"invalid_reply_deadline"`) || !strings.Contains(response.Body.String(), `"reason":"`+tc.reason+`"`) {
				t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
			}
		})
	}
}

type inboxPageDocument struct {
	Messages          []messageDocument `json:"messages"`
	Notices           []noticeDocument  `json:"notices"`
	HasMore           bool              `json:"has_more"`
	NextAfterSequence int64             `json:"next_after_sequence"`
	UnreadTotal       int64             `json:"unread_total"`
	UnreadNotices     int64             `json:"unread_notices"`
}

func TestInboxObserveFalseIsNeutralAndHasOrdinaryResponseShape(t *testing.T) {
	f := newMailboxAPIFixture(t)
	message := admitMailboxMessage(t, f, "observe-false")
	coverage := func() sql.NullInt64 {
		var value sql.NullInt64
		if err := f.api.store.DB().QueryRow(`SELECT wake_covered_at_us FROM mailbox_entries WHERE message_id=? AND recipient_member_id=?`, message.Message.ID, f.agentMember).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	before := coverage()
	response := f.api.request(http.MethodGet, "/v1/members/"+f.agentMember+"/inbox?limit=100&observe=false", "", f.agentHandle, nil)
	var raw map[string]json.RawMessage
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &raw) != nil {
		t.Fatalf("observe=false=%d %s", response.Code, response.Body.String())
	}
	if _, present := raw["wake_budget"]; present {
		t.Fatalf("retired wake_budget returned: %s", response.Body.String())
	}
	if coverage() != before {
		t.Fatalf("non-observing read changed coverage: before=%+v after=%+v", before, coverage())
	}
	ordinary := f.api.request(http.MethodGet, "/v1/members/"+f.agentMember+"/inbox?observe=true", "", f.agentHandle, nil)
	if ordinary.Code != http.StatusOK || !coverage().Valid {
		t.Fatalf("ordinary observation changed: %d %s coverage=%+v", ordinary.Code, ordinary.Body.String(), coverage())
	}
}

func TestInboxObserveValidationHasNoEffect(t *testing.T) {
	f := newMailboxAPIFixture(t)
	message := admitMailboxMessage(t, f, "observe-invalid")
	coverage := func() sql.NullInt64 {
		var value sql.NullInt64
		if err := f.api.store.DB().QueryRow(`SELECT wake_covered_at_us FROM mailbox_entries WHERE message_id=? AND recipient_member_id=?`, message.Message.ID, f.agentMember).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	before := coverage()
	for _, value := range []string{"0", "TRUE", "false&observe=false"} {
		response := f.api.request(http.MethodGet, "/v1/members/"+f.agentMember+"/inbox?observe="+value, "", f.agentHandle, nil)
		if response.Code != http.StatusBadRequest || coverage() != before {
			t.Fatalf("observe=%q status=%d body=%s coverage=%+v", value, response.Code, response.Body.String(), coverage())
		}
	}
}

func TestMailboxHTTPAdmissionInboxSummaryAndAcknowledge(t *testing.T) {
	f := newMailboxAPIFixture(t)
	first := admitMailboxMessage(t, f, "mailbox-first")
	second := admitMailboxMessage(t, f, "mailbox-second")
	inboxPath := "/v1/members/" + f.agentMember + "/inbox"

	r := f.api.request(http.MethodGet, inboxPath+"?limit=1", "", f.agentHandle, nil)
	if r.Code != http.StatusOK {
		t.Fatalf("inbox=%d %s", r.Code, r.Body.String())
	}
	assertContractSchema(t, "/components/schemas/InboxPage", r.Body.Bytes())
	var page inboxPageDocument
	decodeResponse(t, r, &page)
	if len(page.Messages) != 1 || page.Messages[0].ID != first.Message.ID || !page.HasMore || page.UnreadTotal != 2 {
		t.Fatalf("inbox page=%#v", page)
	}
	r = f.api.request(http.MethodGet, inboxPath+"/summary", "", f.agentHandle, nil)
	if r.Code != http.StatusOK {
		t.Fatalf("summary=%d %s", r.Code, r.Body.String())
	}
	assertContractSchema(t, "/components/schemas/InboxSummary", r.Body.Bytes())
	if !strings.Contains(r.Body.String(), `"unread_total":2`) {
		t.Fatalf("summary=%s", r.Body.String())
	}

	ack := `{"ids":["` + first.Message.ID + `","` + first.Message.ID + `"]}`
	r = f.api.request(http.MethodPost, "/v1/members/"+f.agentMember+"/inbox:acknowledge", ack, f.agentHandle, nil)
	if r.Code != http.StatusOK {
		t.Fatalf("acknowledge=%d %s", r.Code, r.Body.String())
	}
	assertContractSchema(t, "/components/schemas/AcknowledgeResponse", r.Body.Bytes())
	if strings.Count(r.Body.String(), `"state":"acknowledged"`) != 1 {
		t.Fatalf("duplicate IDs were not processed once: %s", r.Body.String())
	}
	r = f.api.request(http.MethodGet, "/v1/messages/"+first.Message.ID, "", f.operator, nil)
	assertContractSchema(t, "/components/schemas/Message", r.Body.Bytes())
	var message messageDocument
	decodeResponse(t, r, &message)
	if len(message.ReadState) != 1 || message.ReadState[0].State != chat.EntryAcknowledged || message.ReadState[0].AcknowledgedAt == nil {
		t.Fatalf("read state visible to another member=%#v", message.ReadState)
	}
	r = f.api.request(http.MethodGet, inboxPath, "", f.agentHandle, nil)
	decodeResponse(t, r, &page)
	if len(page.Messages) != 1 || page.Messages[0].ID != second.Message.ID || page.HasMore {
		t.Fatalf("inbox after acknowledge=%#v", page)
	}

	// The mailbox is the caller's own.
	for _, request := range []struct{ method, path, body string }{
		{http.MethodGet, inboxPath, ""},
		{http.MethodGet, inboxPath + "/summary", ""},
		{http.MethodPost, "/v1/members/" + f.agentMember + "/inbox:acknowledge", ack},
	} {
		if r := f.api.request(request.method, request.path, request.body, f.operator, nil); r.Code != http.StatusForbidden {
			t.Fatalf("%s %s by another member=%d %s", request.method, request.path, r.Code, r.Body.String())
		}
	}
	for _, body := range []string{`{"ids":[]}`, `{"ids":["chn_00000000000000000000000000"]}`, `{"ids":["` + first.Message.ID + `"],"through_sequence":3}`} {
		if r := f.api.request(http.MethodPost, "/v1/members/"+f.agentMember+"/inbox:acknowledge", body, f.agentHandle, nil); r.Code != http.StatusBadRequest {
			t.Fatalf("acknowledge %s=%d %s", body, r.Code, r.Body.String())
		}
	}
	if r := f.api.request(http.MethodGet, inboxPath+"?at_or_before_sequence=5", "", f.agentHandle, nil); r.Code != http.StatusBadRequest {
		t.Fatalf("backward inbox query=%d %s", r.Code, r.Body.String())
	}
}

func TestMailboxHTTPNoticeIsOwnedAndSurvivesPurge(t *testing.T) {
	f := newMailboxAPIFixture(t)
	created := f.api.request(http.MethodPost, "/v1/channels", `{"name":"purge","description":""}`, f.operator,
		map[string]string{"Idempotency-Key": "purge-channel"})
	if created.Code != http.StatusCreated {
		t.Fatalf("create channel=%d %s", created.Code, created.Body.String())
	}
	var channel channelDocument
	decodeResponse(t, created, &channel)
	f.channelID = channel.ID
	sent := admitMailboxMessage(t, f, "purged-unread")
	deleted := f.api.request(http.MethodPost, "/v1/channels/"+channel.ID+":delete",
		fmt.Sprintf(`{"expected_revision":%d}`, channel.Revision), f.operator, nil)
	if deleted.Code != http.StatusOK && deleted.Code != http.StatusNoContent {
		t.Fatalf("delete channel=%d %s", deleted.Code, deleted.Body.String())
	}
	r := f.api.request(http.MethodGet, "/v1/members/"+f.humanID+"/inbox", "", f.operator, nil)
	assertContractSchema(t, "/components/schemas/InboxPage", r.Body.Bytes())
	var page inboxPageDocument
	decodeResponse(t, r, &page)
	if len(page.Notices) != 1 || page.UnreadNotices != 1 {
		t.Fatalf("sender inbox=%#v", page)
	}
	notice := page.Notices[0]
	path := "/v1/members/" + f.humanID + "/notices/" + notice.ID
	r = f.api.request(http.MethodGet, path, "", f.operator, nil)
	if r.Code != http.StatusOK {
		t.Fatalf("notice=%d %s", r.Code, r.Body.String())
	}
	assertContractSchema(t, "/components/schemas/Notice", r.Body.Bytes())
	if !strings.Contains(r.Body.String(), sent.Message.ID) || !strings.Contains(r.Body.String(), `"closed_reason":"channel_deleted"`) {
		t.Fatalf("notice body=%s", r.Body.String())
	}
	if r := f.api.request(http.MethodGet, "/v1/members/"+f.agentMember+"/notices/"+notice.ID, "", f.agentHandle, nil); r.Code != http.StatusNotFound {
		t.Fatalf("another member read the notice=%d %s", r.Code, r.Body.String())
	}
	if r := f.api.request(http.MethodGet, path, "", f.agentHandle, nil); r.Code != http.StatusForbidden {
		t.Fatalf("notice through another member's path=%d %s", r.Code, r.Body.String())
	}
}

func TestMailboxHTTPRemovedDeliveryRoutesAndFields(t *testing.T) {
	f := newMailboxAPIFixture(t)
	for i, field := range []string{`"importance":"normal"`, `"agent_delivery":{}`, `"method_id":"fixture/queue"`, `"offline_agent_behavior":"inbox_only"`, `"correlation_id":"old"`} {
		body := strings.TrimSuffix(messageBody(f, "strict"), "}") + "," + field + "}"
		r := f.api.request(http.MethodPost, "/v1/messages", body, f.operator, map[string]string{"Idempotency-Key": fmt.Sprintf("strict-%d", i)})
		if r.Code != http.StatusBadRequest {
			t.Fatalf("old field %s=%d %s", field, r.Code, r.Body.String())
		}
	}
	member := "/v1/members/" + f.agentMember
	for _, request := range []struct{ method, path string }{
		{http.MethodGet, "/v1/deliveries"},
		{http.MethodGet, "/v1/deliveries/del_00000000000000000000000000"},
		{http.MethodPost, "/v1/messages/msg_00000000000000000000000000/deliveries"},
		{http.MethodPost, member + "/queue:clear"},
		{http.MethodGet, member + "/inbox-cursor"},
		{http.MethodPut, member + "/inbox-cursor"},
		{http.MethodPost, "/v1/session/delivery-inputs:start"},
		{http.MethodGet, "/v1/delivery-inputs/inp_00000000000000000000000000/messages"},
		{http.MethodPost, "/v1/delivery-inputs/inp_00000000000000000000000000:finish"},
	} {
		r := f.api.request(request.method, request.path, `{}`, f.agentHandle, nil)
		if r.Code != http.StatusNotFound && r.Code != http.StatusMethodNotAllowed {
			t.Fatalf("removed route %s %s=%d %s", request.method, request.path, r.Code, r.Body.String())
		}
	}
}

// A UI's presentation reads and acknowledgments are passive: viewing a page
// never extends the idle deadline (M1 wire §10).
func TestMailboxPresentationReadsAndAcknowledgmentsArePassive(t *testing.T) {
	f := newMailboxAPIFixture(t)
	gate := activity.New(activity.Config{StartupGrace: time.Millisecond, IdleTimeout: time.Hour, Recheck: time.Millisecond})
	gate.SetReady()
	f.api.server.gate = gate
	sent := admitMailboxMessage(t, f, "presented")
	passive := map[string]string{activity.IntentHeader: activity.IntentPassive}
	before := gate.Snapshot().LastUse
	for _, request := range []struct{ method, path, body string }{
		{http.MethodGet, "/v1/members/" + f.agentMember + "/inbox", ""},
		{http.MethodGet, "/v1/members/" + f.agentMember + "/inbox/summary", ""},
		{http.MethodGet, "/v1/messages/" + sent.Message.ID, ""},
		{http.MethodPost, "/v1/members/" + f.agentMember + "/inbox:acknowledge", `{"ids":["` + sent.Message.ID + `"]}`},
	} {
		if r := f.api.request(request.method, request.path, request.body, f.agentHandle, passive); r.Code != http.StatusOK {
			t.Fatalf("%s %s=%d %s", request.method, request.path, r.Code, r.Body.String())
		}
	}
	if got := gate.Snapshot().LastUse; !got.Equal(before) {
		t.Fatal("a passive presentation read or acknowledgment counted as a use")
	}
	// An acknowledgment sent with a use header is still a finalizer, never a use.
	use := map[string]string{activity.IntentHeader: activity.IntentUse}
	if r := f.api.request(http.MethodPost, "/v1/members/"+f.agentMember+"/inbox:acknowledge",
		`{"ids":["`+sent.Message.ID+`"]}`, f.agentHandle, use); r.Code != http.StatusOK {
		t.Fatalf("acknowledge with use header=%d %s", r.Code, r.Body.String())
	}
	if got := gate.Snapshot().LastUse; !got.Equal(before) {
		t.Fatal("an acknowledgment counted as a use")
	}
}

func TestMailboxWakeSSEFrameMatchesOpenAPI(t *testing.T) {
	encoded, err := encodeLiveEvents([]chat.LiveEvent{{Kind: "mailbox.wake", Wake: &chat.MailboxWake{
		WakeID: "wke_00000000000000000000000000",
		Type:   "mailbox.wake", MemberID: "mem_00000000000000000000000002", SessionID: "ses_00000000000000000000000003",
		Kind: "priority", Reason: "reset", UnreadTotal: 2, UnreadPriority: 1,
		Senders:     []chat.SenderHint{{MemberID: "mem_00000000000000000000000004", Label: "Owner"}},
		PriorityIDs: []string{"msg_00000000000000000000000005"}, More: false,
	}}})
	if err != nil {
		t.Fatal(err)
	}
	text := string(encoded)
	if !strings.HasPrefix(text, "event: mailbox.wake\n") || strings.Contains(text, "\nid:") {
		t.Fatalf("frame = %q", text)
	}
	data := strings.TrimSuffix(strings.TrimPrefix(strings.SplitN(text, "\n", 3)[1], "data: "), "\n")
	assertContractSchema(t, "/components/schemas/MailboxWake", []byte(data))
}
