package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/connectorprotocol"
	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/storage"
)

const apiTestProjectID = "prj_00000000000000000000000000"

type apiFixture struct {
	t       *testing.T
	handler http.Handler
	store   *storage.Store
	repo    *chat.Repository
	server  *Server
	// sessions lets a test reopen the repository with other settings.
	sessions *session.Manager
}

func newAPIFixture(t *testing.T, policy AgentBootstrapPolicy) *apiFixture {
	return newAPIFixtureWithSessionConfig(t, policy, session.Config{})
}

func newAPIFixtureWithSessionConfig(t *testing.T, policy AgentBootstrapPolicy, sessionConfig session.Config) *apiFixture {
	t.Helper()
	store, err := storage.Open(apiTestProjectID, filepath.Join(t.TempDir(), "state", "room.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	manager, err := session.NewManager("instance-http-test", sessionConfig)
	if err != nil {
		t.Fatal(err)
	}
	files := chat.NewMemoryInstructions()
	repository, err := chat.New(context.Background(), store, manager, chat.Config{Instructions: files})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repository.BootstrapProject(context.Background(), "Owner", ""); err != nil {
		t.Fatal(err)
	}
	if err := files.Write(chat.RoomInstructionFile, testRoomInstructions); err != nil {
		t.Fatal(err)
	}
	if err := repository.SyncInstructions(context.Background()); err != nil {
		t.Fatal(err)
	}
	server, err := New(Config{Repository: repository, AgentBootstrap: policy})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	server.Register(mux)
	return &apiFixture{t: t, handler: mux, store: store, repo: repository, server: server, sessions: manager}
}

// joinAndBootstrap models a BYOC connector after P3: an explicit join with a
// fixture intent key, then the ordinary (reattach-only) bootstrap. The join
// result is not checked here; the bootstrap response carries the outcome.
func (f *apiFixture) joinAndBootstrap(body string) *httptest.ResponseRecorder {
	f.t.Helper()
	var fields map[string]any
	if err := json.Unmarshal([]byte(body), &fields); err != nil {
		f.t.Fatal(err)
	}
	fields["idempotency_key"] = "fixture-join"
	joinBody, err := json.Marshal(fields)
	if err != nil {
		f.t.Fatal(err)
	}
	f.request(http.MethodPost, "/v1/sessions/agent:join", string(joinBody), "", nil)
	return f.request(http.MethodPost, "/v1/sessions/agent", body, "", nil)
}

func (f *apiFixture) request(method, path, body, handle string, headers map[string]string) *httptest.ResponseRecorder {
	f.t.Helper()
	if method == http.MethodPost && (path == "/v1/sessions/operator" || path == "/v1/sessions/agent" || path == "/v1/sessions/agent:join") &&
		strings.HasSuffix(body, "}") && !strings.Contains(body, `"connector_protocol"`) {
		body = strings.TrimSuffix(body, "}") + fmt.Sprintf(`,"connector_protocol":%d}`, connectorprotocol.Current())
	}
	return f.rawRequest(method, path, body, handle, headers)
}

func (f *apiFixture) rawRequest(method, path, body, handle string, headers map[string]string) *httptest.ResponseRecorder {
	f.t.Helper()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		request.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	if handle != "" {
		request.Header.Set("Authorization", session.AuthorizationScheme+" "+handle)
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response := httptest.NewRecorder()
	f.handler.ServeHTTP(response, request)
	return response
}

func decodeResponse(t *testing.T, response *httptest.ResponseRecorder, target any) {
	t.Helper()
	if err := json.Unmarshal(response.Body.Bytes(), target); err != nil {
		t.Fatalf("decode response %d: %v; body=%q", response.Code, err, response.Body.String())
	}
}

func TestLargeCohortAndSnapshotResponses(t *testing.T) {
	const agentCount = 257 // Cross the former live/snapshot member and cohort ceilings.
	fixture := newAPIFixture(t, nil)
	operator, _ := bootstrapOperator(t, fixture, true)
	created := fixture.request(http.MethodPost, "/v1/channels", `{"name":"large cohort"}`, operator,
		map[string]string{"Idempotency-Key": "large-cohort-channel"})
	if created.Code != http.StatusCreated {
		t.Fatalf("channel create status=%d body=%s", created.Code, created.Body.String())
	}
	var channel channelDocument
	decodeResponse(t, created, &channel)
	memberIDs := make([]string, 0, agentCount)
	for index := 0; index < agentCount; index++ {
		member, _, err := fixture.repo.FindOrCreateAgent(context.Background(),
			chat.AgentSubject{Namespace: "fixture/http-large-cohort", Value: fmt.Sprintf("agent-%03d", index)},
			fmt.Sprintf("Agent %03d", index), "")
		if err != nil {
			t.Fatalf("create agent %d: %v", index, err)
		}
		memberIDs = append(memberIDs, member.ID)
	}
	body, err := json.Marshal(cohortUpdateRequest{ExpectedRevision: channel.Revision, MemberIDs: memberIDs})
	if err != nil {
		t.Fatal(err)
	}
	response := fixture.request(http.MethodPut, "/v1/channels/"+channel.ID+"/cohort", string(body), operator, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("large cohort status=%d body=%s", response.Code, response.Body.String())
	}
	var cohort struct {
		MemberIDs []string `json:"member_ids"`
	}
	decodeResponse(t, response, &cohort)
	if len(cohort.MemberIDs) != len(memberIDs) {
		t.Fatalf("cohort response members=%d, want %d", len(cohort.MemberIDs), len(memberIDs))
	}
	snapshot := fixture.request(http.MethodGet, "/v1/snapshot", "", operator, nil)
	if snapshot.Code != http.StatusOK {
		t.Fatalf("snapshot status=%d body=%s", snapshot.Code, snapshot.Body.String())
	}
	var snapshotBody struct {
		Members []memberDocument `json:"members"`
		Cohorts []cohortDocument `json:"cohorts"`
	}
	decodeResponse(t, snapshot, &snapshotBody)
	var cohortMemberCount int
	for _, item := range snapshotBody.Cohorts {
		if item.ChannelID == channel.ID {
			cohortMemberCount = len(item.MemberIDs)
		}
	}
	if len(snapshotBody.Members) != agentCount+1 || len(snapshotBody.Cohorts) != 2 || cohortMemberCount != agentCount {
		t.Fatalf("snapshot members=%d cohorts=%#v", len(snapshotBody.Members), snapshotBody.Cohorts)
	}
}

func bootstrapOperator(t *testing.T, fixture *apiFixture, attached bool) (string, string) {
	t.Helper()
	response := fixture.request(http.MethodPost, "/v1/sessions/operator", `{"attach_human":`+map[bool]string{true: "true", false: "false"}[attached]+`}`, "", nil)
	if response.Code != http.StatusCreated {
		t.Fatalf("bootstrap status=%d body=%s", response.Code, response.Body.String())
	}
	var value struct {
		SessionHandle string `json:"session_handle"`
		Member        *struct {
			ID string `json:"id"`
		} `json:"member"`
	}
	decodeResponse(t, response, &value)
	memberID := ""
	if value.Member != nil {
		memberID = value.Member.ID
	}
	return value.SessionHandle, memberID
}

func TestStrictBootstrapAndPublicMemberRedaction(t *testing.T) {
	fixture := newAPIFixture(t, nil)
	for _, body := range []string{
		`{}`,
		`{"attach_human":null}`,
		`{"attach_human":true,"unknown":1}`,
		`{"attach_human":true,"attach_human":false}`,
		`{"attach_human":true} {}`,
	} {
		response := fixture.request(http.MethodPost, "/v1/sessions/operator", body, "", nil)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("strict body %q status=%d body=%s", body, response.Code, response.Body.String())
		}
		if response.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("bootstrap failure missing no-store: headers=%v", response.Header())
		}
	}
	handle, _ := bootstrapOperator(t, fixture, true)
	response := fixture.request(http.MethodGet, "/v1/members", "", handle, nil)
	if response.Code != http.StatusOK || response.Header().Get("Teamup-Session-Expires-At") == "" {
		t.Fatalf("members status=%d headers=%v body=%s", response.Code, response.Header(), response.Body.String())
	}
	if bytes.Contains(response.Body.Bytes(), []byte("connector")) || bytes.Contains(response.Body.Bytes(), []byte(handle)) {
		t.Fatalf("ordinary member response leaked private data: %s", response.Body.String())
	}
	unauthorized := fixture.request(http.MethodGet, "/v1/members", "", "", nil)
	if unauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("unauthorized status=%d body=%s", unauthorized.Code, unauthorized.Body.String())
	}
}

func TestJSONRoutingErrorsAndQueryValidation(t *testing.T) {
	fixture := newAPIFixture(t, nil)
	handle, _ := bootstrapOperator(t, fixture, true)
	for _, test := range []struct {
		method string
		path   string
		code   int
	}{
		{http.MethodGet, "/v1/does-not-exist", http.StatusNotFound},
		{http.MethodPost, "/v1/members", http.StatusMethodNotAllowed},
		{http.MethodPost, messageBatchRoute, http.StatusMethodNotAllowed},
		{http.MethodGet, "/v1/members?unexpected=1", http.StatusBadRequest},
		{http.MethodGet, "/v1/messages?limit=1&limit=2", http.StatusBadRequest},
		{http.MethodGet, "/v1/messages?importance=urgent", http.StatusBadRequest},
	} {
		response := fixture.request(test.method, test.path, "", handle, nil)
		if response.Code != test.code || response.Header().Get("Content-Type") != "application/json" || !bytes.Contains(response.Body.Bytes(), []byte(`"error"`)) {
			t.Fatalf("%s %s status=%d headers=%v body=%s", test.method, test.path, response.Code, response.Header(), response.Body.String())
		}
	}
}

func TestAgentBootstrapPolicyDefaultsDenyAndCanBeInjected(t *testing.T) {
	body := `{"adapter_id":"fixture.local","adapter_version":"1","subject_namespace":"fixture","subject_value":"one","display_name":"Agent"}`
	denied := newAPIFixture(t, nil).request(http.MethodPost, "/v1/sessions/agent", body, "", nil)
	if denied.Code != http.StatusForbidden {
		t.Fatalf("default policy status=%d body=%s", denied.Code, denied.Body.String())
	}
	allowedFixture := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
	allowed := allowedFixture.joinAndBootstrap(body)
	if allowed.Code != http.StatusCreated {
		t.Fatalf("injected policy status=%d body=%s", allowed.Code, allowed.Body.String())
	}
	if bytes.Contains(allowed.Body.Bytes(), []byte("subject_namespace")) || bytes.Contains(allowed.Body.Bytes(), []byte("subject_value")) {
		t.Fatalf("bootstrap member leaked continuity subject: %s", allowed.Body.String())
	}
	brokenFixture := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error {
		return errors.New("unexpected policy failure")
	}))
	broken := brokenFixture.request(http.MethodPost, "/v1/sessions/agent", body, "", nil)
	if broken.Code != http.StatusInternalServerError || bytes.Contains(broken.Body.Bytes(), []byte("unexpected policy failure")) {
		t.Fatalf("policy failure status=%d body=%s", broken.Code, broken.Body.String())
	}
}

func TestRoomResourcesMessageReplayAndOwnInbox(t *testing.T) {
	fixture := newAPIFixture(t, nil)
	handle, humanID := bootstrapOperator(t, fixture, true)
	unattached, _ := bootstrapOperator(t, fixture, false)

	channels := fixture.request(http.MethodGet, "/v1/channels", "", handle, nil)
	var channelList struct {
		Channels []channelDocument `json:"channels"`
	}
	decodeResponse(t, channels, &channelList)
	if channels.Code != http.StatusOK || len(channelList.Channels) != 1 {
		t.Fatalf("channels status=%d body=%s", channels.Code, channels.Body.String())
	}
	globalID := channelList.Channels[0].ID
	created := fixture.request(http.MethodPost, "/v1/channels", `{"name":"design","description":"work"}`, handle, map[string]string{"Idempotency-Key": "design-key"})
	if created.Code != http.StatusCreated {
		t.Fatalf("create channel status=%d body=%s", created.Code, created.Body.String())
	}
	var design channelDocument
	decodeResponse(t, created, &design)
	retry := fixture.request(http.MethodPost, "/v1/channels", `{"name":"design","description":"work"}`, handle, map[string]string{"Idempotency-Key": "design-key"})
	if retry.Code != http.StatusOK {
		t.Fatalf("channel retry status=%d body=%s", retry.Code, retry.Body.String())
	}
	conflict := fixture.request(http.MethodPost, "/v1/channels", `{"name":"design","description":"different"}`, handle, map[string]string{"Idempotency-Key": "design-key"})
	if conflict.Code != http.StatusConflict {
		t.Fatalf("channel conflict status=%d body=%s", conflict.Code, conflict.Body.String())
	}

	instruction := fixture.request(http.MethodPut, "/v1/channels/"+design.ID+"/instructions", `{"expected_revision":0,"text":"Be concise."}`, handle, nil)
	if instruction.Code != http.StatusOK {
		t.Fatalf("instruction status=%d body=%s", instruction.Code, instruction.Body.String())
	}
	missingInstructionRevision := fixture.request(http.MethodPut, "/v1/channels/"+design.ID+"/instructions", `{"text":"Missing revision."}`, handle, nil)
	if missingInstructionRevision.Code != http.StatusBadRequest {
		t.Fatalf("missing instruction revision status=%d body=%s", missingInstructionRevision.Code, missingInstructionRevision.Body.String())
	}

	body := `{"channel_id":"` + globalID + `","recipient_member_ids":["` + humanID + `"],"priority":"normal","content":{"format":"text/plain","text":"hello"}}`
	headers := map[string]string{"Idempotency-Key": "message-1"}
	message := fixture.request(http.MethodPost, "/v1/messages", body, handle, headers)
	if message.Code != http.StatusCreated {
		t.Fatalf("message status=%d body=%s", message.Code, message.Body.String())
	}
	var admitted map[string]any
	decodeResponse(t, message, &admitted)
	createdMessage, _ := admitted["message"].(map[string]any)
	messageID, _ := createdMessage["id"].(string)
	if source, present := createdMessage["source"]; !present || source != nil || messageID == "" {
		t.Fatalf("ordinary message source/id projection = %#v", createdMessage)
	}
	getMessage := fixture.request(http.MethodGet, "/v1/messages/"+messageID, "", handle, nil)
	var fetchedMessage map[string]any
	decodeResponse(t, getMessage, &fetchedMessage)
	if source, present := fetchedMessage["source"]; getMessage.Code != http.StatusOK || !present || source != nil {
		t.Fatalf("ordinary get source status=%d message=%#v", getMessage.Code, fetchedMessage)
	}
	listMessage := fixture.request(http.MethodGet, "/v1/messages?limit=1", "", handle, nil)
	var messagePage map[string]any
	decodeResponse(t, listMessage, &messagePage)
	listed, _ := messagePage["messages"].([]any)
	if listMessage.Code != http.StatusOK || len(listed) != 1 {
		t.Fatalf("ordinary list status=%d page=%#v", listMessage.Code, messagePage)
	}
	listedMessage, _ := listed[0].(map[string]any)
	if source, present := listedMessage["source"]; !present || source != nil {
		t.Fatalf("ordinary list source status=%d message=%#v", listMessage.Code, listedMessage)
	}
	replay := fixture.request(http.MethodPost, "/v1/messages", body, handle, headers)
	if replay.Code != http.StatusOK || !bytes.Contains(replay.Body.Bytes(), []byte(`"idempotency_replayed":true`)) {
		t.Fatalf("replay status=%d body=%s", replay.Code, replay.Body.String())
	}
	changed := strings.Replace(body, "hello", "changed", 1)
	reused := fixture.request(http.MethodPost, "/v1/messages", changed, handle, headers)
	if reused.Code != http.StatusConflict {
		t.Fatalf("reuse status=%d body=%s", reused.Code, reused.Body.String())
	}
	for _, path := range []string{"/v1/messages?limit=1", "/v1/members/" + humanID + "/inbox"} {
		response := fixture.request(http.MethodGet, path, "", handle, nil)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", path, response.Code, response.Body.String())
		}
	}
	forbidden := fixture.request(http.MethodGet, "/v1/members/"+humanID+"/inbox", "", unattached, nil)
	if forbidden.Code != http.StatusForbidden {
		t.Fatalf("unattached inbox status=%d body=%s", forbidden.Code, forbidden.Body.String())
	}
	cannotSend := fixture.request(http.MethodPost, "/v1/messages", body, unattached, map[string]string{"Idempotency-Key": "message-2"})
	if cannotSend.Code != http.StatusForbidden {
		t.Fatalf("unattached send status=%d body=%s", cannotSend.Code, cannotSend.Body.String())
	}
	nullSelector := strings.Replace(body, `"priority":"normal"`, `"selector_provenance":null,"priority":"normal"`, 1)
	acceptedNull := fixture.request(http.MethodPost, "/v1/messages", nullSelector, handle, map[string]string{"Idempotency-Key": "message-null-selector"})
	if acceptedNull.Code != http.StatusCreated {
		t.Fatalf("null selector status=%d body=%s", acceptedNull.Code, acceptedNull.Body.String())
	}
	invalidMessage := strings.Replace(body, `"priority":"normal"`, `"importance":"urgent"`, 1)
	invalid := fixture.request(http.MethodPost, "/v1/messages", invalidMessage, handle, map[string]string{"Idempotency-Key": "message-invalid"})
	if invalid.Code != http.StatusBadRequest {
		t.Fatalf("invalid message status=%d body=%s", invalid.Code, invalid.Body.String())
	}
	missingIDs := fixture.request(http.MethodPost, "/v1/members/"+humanID+"/inbox:seen", `{}`, handle, nil)
	if missingIDs.Code != http.StatusBadRequest {
		t.Fatalf("missing acknowledge IDs status=%d body=%s", missingIDs.Code, missingIDs.Body.String())
	}
}

func TestInstructionEmptyTextHTTPUpdate(t *testing.T) {
	fixture := newAPIFixture(t, nil)
	handle, _ := bootstrapOperator(t, fixture, true)
	created := fixture.request(http.MethodPost, "/v1/channels", `{"name":"instructions"}`, handle, map[string]string{"Idempotency-Key": "instructions-key"})
	if created.Code != http.StatusCreated {
		t.Fatalf("create channel status=%d body=%s", created.Code, created.Body.String())
	}
	var channel channelDocument
	decodeResponse(t, created, &channel)
	path := "/v1/channels/" + channel.ID + "/instructions"
	set := fixture.request(http.MethodPut, path, `{"expected_revision":0,"text":"Review this"}`, handle, nil)
	if set.Code != http.StatusOK {
		t.Fatalf("set instruction status=%d body=%s", set.Code, set.Body.String())
	}
	var current instructionDocument
	decodeResponse(t, set, &current)
	clear := fixture.request(http.MethodPut, path, fmt.Sprintf(`{"expected_revision":%d,"text":""}`, current.Revision), handle, nil)
	if clear.Code != http.StatusOK {
		t.Fatalf("clear instruction status=%d body=%s", clear.Code, clear.Body.String())
	}
	var cleared instructionDocument
	decodeResponse(t, clear, &cleared)
	if cleared.Text != "" || cleared.Revision != current.Revision+1 {
		t.Fatalf("cleared instruction = %#v", cleared)
	}
	got := fixture.request(http.MethodGet, path, "", handle, nil)
	var stored instructionDocument
	decodeResponse(t, got, &stored)
	if got.Code != http.StatusOK || stored != cleared {
		t.Fatalf("stored instruction status=%d value=%#v; want %#v", got.Code, stored, cleared)
	}
	for _, body := range []string{
		`{"expected_revision":2}`,
		`{"expected_revision":2,"text":null}`,
		`{"expected_revision":2,"text":" \t "}`,
	} {
		response := fixture.request(http.MethodPut, path, body, handle, nil)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("invalid instruction body=%s status=%d response=%s", body, response.Code, response.Body.String())
		}
	}
	stale := fixture.request(http.MethodPut, path, `{"expected_revision":1,"text":""}`, handle, nil)
	if stale.Code != http.StatusConflict {
		t.Fatalf("stale clear status=%d body=%s", stale.Code, stale.Body.String())
	}
}

func TestChannelCreateRequiresOneValidOperationKey(t *testing.T) {
	fixture := newAPIFixture(t, nil)
	handle, _ := bootstrapOperator(t, fixture, true)
	path := "/v1/channels"
	body := `{"name":"design","description":"exact"}`
	for _, headers := range []map[string]string{
		nil,
		{"Idempotency-Key": ""},
		{"Idempotency-Key": "bad key"},
		{"Idempotency-Key": "bad/key"},
	} {
		response := fixture.request(http.MethodPost, path, body, handle, headers)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("invalid key %#v status=%d body=%s", headers, response.Code, response.Body.String())
		}
	}
	duplicate := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	duplicate.Header.Set("Content-Type", "application/json")
	duplicate.Header.Set("Authorization", session.AuthorizationScheme+" "+handle)
	duplicate.Header.Add("Idempotency-Key", "a")
	duplicate.Header.Add("Idempotency-Key", "b")
	duplicateResponse := httptest.NewRecorder()
	fixture.handler.ServeHTTP(duplicateResponse, duplicate)
	if duplicateResponse.Code != http.StatusBadRequest {
		t.Fatalf("duplicate key status=%d body=%s", duplicateResponse.Code, duplicateResponse.Body.String())
	}
	assertAPIChannelCount(t, fixture, "design", 0)
	first := fixture.request(http.MethodPost, path, body, handle, map[string]string{"Idempotency-Key": "first-key"})
	if first.Code != http.StatusCreated {
		t.Fatalf("first channel status=%d body=%s", first.Code, first.Body.String())
	}
	var original channelDocument
	decodeResponse(t, first, &original)
	replay := fixture.request(http.MethodPost, path, `{"name":" design ","description":"exact"}`, handle, map[string]string{"Idempotency-Key": "first-key"})
	if replay.Code != http.StatusOK {
		t.Fatalf("canonical replay status=%d body=%s", replay.Code, replay.Body.String())
	}
	var same channelDocument
	decodeResponse(t, replay, &same)
	if same.ID != original.ID {
		t.Fatalf("replay ID %q != %q", same.ID, original.ID)
	}
	changed := fixture.request(http.MethodPost, path, `{"name":"design","description":"other"}`, handle, map[string]string{"Idempotency-Key": "first-key"})
	if changed.Code != http.StatusConflict || !strings.Contains(changed.Body.String(), "idempotency_conflict") {
		t.Fatalf("changed payload status=%d body=%s", changed.Code, changed.Body.String())
	}
	distinct := fixture.request(http.MethodPost, path, body, handle, map[string]string{"Idempotency-Key": "second-key"})
	if distinct.Code != http.StatusCreated {
		t.Fatalf("same-name different-key status=%d body=%s", distinct.Code, distinct.Body.String())
	}
	var other channelDocument
	decodeResponse(t, distinct, &other)
	if other.ID == original.ID {
		t.Fatal("different keys reused channel ID")
	}
	assertAPIChannelCount(t, fixture, "design", 2)
}

func assertAPIChannelCount(t *testing.T, fixture *apiFixture, name string, want int) {
	t.Helper()
	var got int
	if err := fixture.store.DB().QueryRow("SELECT count(*) FROM channels WHERE name = ?", name).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("channels named %q = %d, want %d", name, got, want)
	}
}

func TestChannelDeleteRouteRejectsNonOwnerAndConsumesCreateKey(t *testing.T) {
	fixture := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
	operator, _ := bootstrapOperator(t, fixture, true)
	created := fixture.request(http.MethodPost, "/v1/channels", `{"name":"temporary"}`, operator,
		map[string]string{"Idempotency-Key": "temporary-create"})
	if created.Code != http.StatusCreated {
		t.Fatalf("create status=%d body=%s", created.Code, created.Body.String())
	}
	var channel channelDocument
	decodeResponse(t, created, &channel)
	agent := fixture.joinAndBootstrap(`{"adapter_id":"fixture.local","adapter_version":"1","subject_namespace":"fixture","subject_value":"channel-delete","display_name":"Coordinator"}`)
	var attachment struct {
		SessionHandle string         `json:"session_handle"`
		Member        memberDocument `json:"member"`
	}
	decodeResponse(t, agent, &attachment)
	profile := fixture.request(http.MethodPut, "/v1/members/"+attachment.Member.ID+"/profile",
		fmt.Sprintf(`{"expected_revision":%d,"profile":"coordinator"}`, attachment.Member.Revision), operator, nil)
	if profile.Code != http.StatusOK {
		t.Fatalf("profile status=%d body=%s", profile.Code, profile.Body.String())
	}
	path := "/v1/channels/" + channel.ID + ":delete"
	requestBody := fmt.Sprintf(`{"expected_revision":%d}`, channel.Revision)
	if denied := fixture.request(http.MethodPost, path, requestBody, attachment.SessionHandle, nil); denied.Code != http.StatusForbidden {
		t.Fatalf("coordinator delete status=%d body=%s", denied.Code, denied.Body.String())
	}
	if stale := fixture.request(http.MethodPost, path, `{"expected_revision":999}`, operator, nil); stale.Code != http.StatusConflict {
		t.Fatalf("stale delete status=%d body=%s", stale.Code, stale.Body.String())
	}
	if deleted := fixture.request(http.MethodPost, path, requestBody, operator, nil); deleted.Code != http.StatusOK {
		t.Fatalf("delete status=%d body=%s", deleted.Code, deleted.Body.String())
	}
	if missing := fixture.request(http.MethodGet, "/v1/channels/"+channel.ID, "", operator, nil); missing.Code != http.StatusNotFound {
		t.Fatalf("deleted channel get status=%d body=%s", missing.Code, missing.Body.String())
	}
	if replay := fixture.request(http.MethodPost, "/v1/channels", `{"name":"temporary"}`, operator,
		map[string]string{"Idempotency-Key": "temporary-create"}); replay.Code != http.StatusConflict || !strings.Contains(replay.Body.String(), "channel_deleted") {
		t.Fatalf("deleted create replay status=%d body=%s", replay.Code, replay.Body.String())
	}
}

func TestPhaseARouteConformanceMatrix(t *testing.T) {
	fixture := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
	operator, humanID := bootstrapOperator(t, fixture, true)
	agentBootstrap := fixture.joinAndBootstrap(`{"adapter_id":"fixture.local","adapter_version":"1","subject_namespace":"fixture","subject_value":"matrix","display_name":"Worker"}`)
	var agent struct {
		SessionHandle string         `json:"session_handle"`
		Member        memberDocument `json:"member"`
	}
	decodeResponse(t, agentBootstrap, &agent)
	if agentBootstrap.Code != http.StatusCreated {
		t.Fatalf("agent bootstrap status=%d body=%s", agentBootstrap.Code, agentBootstrap.Body.String())
	}

	getMember := fixture.request(http.MethodGet, "/v1/members/"+agent.Member.ID, "", operator, nil)
	if getMember.Code != http.StatusOK {
		t.Fatalf("member get status=%d body=%s", getMember.Code, getMember.Body.String())
	}
	patchMember := fixture.request(http.MethodPatch, "/v1/members/"+agent.Member.ID,
		fmt.Sprintf(`{"expected_revision":%d,"description":"matrix agent"}`, agent.Member.Revision), operator, nil)
	var patched memberDocument
	decodeResponse(t, patchMember, &patched)
	if patchMember.Code != http.StatusOK {
		t.Fatalf("member patch status=%d body=%s", patchMember.Code, patchMember.Body.String())
	}
	stale := fixture.request(http.MethodPatch, "/v1/members/"+agent.Member.ID,
		fmt.Sprintf(`{"expected_revision":%d,"description":"stale"}`, agent.Member.Revision), operator, nil)
	if stale.Code != http.StatusConflict {
		t.Fatalf("stale member patch status=%d body=%s", stale.Code, stale.Body.String())
	}
	// AT-368: the picture family is saved in the member's revision.
	family := fixture.request(http.MethodPatch, "/v1/members/"+agent.Member.ID,
		fmt.Sprintf(`{"expected_revision":%d,"avatar_family":"robots","avatar_seed":"fox"}`, patched.Revision), operator, nil)
	var familied memberDocument
	decodeResponse(t, family, &familied)
	if family.Code != http.StatusOK || familied.AvatarFamily == nil || *familied.AvatarFamily != "robots" || familied.Revision != patched.Revision+1 {
		t.Fatalf("family patch status=%d body=%s", family.Code, family.Body.String())
	}
	assertContractSchema(t, "/components/schemas/Member", family.Body.Bytes())
	for _, bad := range []string{"Robots", "a b", strings.Repeat("a", 33)} {
		refused := fixture.request(http.MethodPatch, "/v1/members/"+agent.Member.ID,
			fmt.Sprintf(`{"expected_revision":%d,"avatar_family":%q}`, familied.Revision, bad), operator, nil)
		if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), "invalid_request") || !strings.Contains(refused.Body.String(), "avatar_family must be 1 to 32 lowercase letters, digits or -") {
			t.Fatalf("family %q status=%d body=%s", bad, refused.Code, refused.Body.String())
		}
	}
	absent := fixture.request(http.MethodPatch, "/v1/members/"+agent.Member.ID,
		fmt.Sprintf(`{"expected_revision":%d,"description":"again"}`, familied.Revision), operator, nil)
	var kept memberDocument
	decodeResponse(t, absent, &kept)
	if absent.Code != http.StatusOK || kept.AvatarFamily == nil || *kept.AvatarFamily != "robots" {
		t.Fatalf("absent family status=%d body=%s", absent.Code, absent.Body.String())
	}
	cleared := fixture.request(http.MethodPatch, "/v1/members/"+agent.Member.ID,
		fmt.Sprintf(`{"expected_revision":%d,"avatar_family":""}`, kept.Revision), operator, nil)
	var none memberDocument
	decodeResponse(t, cleared, &none)
	if cleared.Code != http.StatusOK || none.AvatarFamily != nil || !strings.Contains(cleared.Body.String(), `"avatar_family":null`) {
		t.Fatalf("clear family status=%d body=%s", cleared.Code, cleared.Body.String())
	}
	patched = none
	profile := fixture.request(http.MethodPut, "/v1/members/"+agent.Member.ID+"/profile",
		fmt.Sprintf(`{"expected_revision":%d,"profile":"coordinator"}`, patched.Revision), operator, nil)
	var profiled memberDocument
	decodeResponse(t, profile, &profiled)
	if profile.Code != http.StatusOK || profiled.Profile != "coordinator" {
		t.Fatalf("profile status=%d body=%s", profile.Code, profile.Body.String())
	}

	createChannel := fixture.request(http.MethodPost, "/v1/channels", `{"name":"matrix"}`, operator, map[string]string{"Idempotency-Key": "matrix-key"})
	var channel channelDocument
	decodeResponse(t, createChannel, &channel)
	if createChannel.Code != http.StatusCreated {
		t.Fatalf("channel create status=%d body=%s", createChannel.Code, createChannel.Body.String())
	}
	if response := fixture.request(http.MethodGet, "/v1/channels/"+channel.ID, "", operator, nil); response.Code != http.StatusOK {
		t.Fatalf("channel get status=%d body=%s", response.Code, response.Body.String())
	}
	updateChannel := fixture.request(http.MethodPatch, "/v1/channels/"+channel.ID,
		fmt.Sprintf(`{"expected_revision":%d,"description":"updated"}`, channel.Revision), operator, nil)
	decodeResponse(t, updateChannel, &channel)
	if updateChannel.Code != http.StatusOK {
		t.Fatalf("channel patch status=%d body=%s", updateChannel.Code, updateChannel.Body.String())
	}
	putCohort := fixture.request(http.MethodPut, "/v1/channels/"+channel.ID+"/cohort",
		fmt.Sprintf(`{"expected_revision":%d,"member_ids":["%s"]}`, channel.Revision, agent.Member.ID), operator, nil)
	var cohort struct {
		Channel   channelDocument `json:"channel"`
		MemberIDs []string        `json:"member_ids"`
	}
	decodeResponse(t, putCohort, &cohort)
	if putCohort.Code != http.StatusOK || len(cohort.MemberIDs) != 1 {
		t.Fatalf("cohort put status=%d body=%s", putCohort.Code, putCohort.Body.String())
	}
	if response := fixture.request(http.MethodGet, "/v1/channels/"+channel.ID+"/cohort", "", operator, nil); response.Code != http.StatusOK {
		t.Fatalf("cohort get status=%d body=%s", response.Code, response.Body.String())
	}
	if response := fixture.request(http.MethodPut, "/v1/channels/"+channel.ID+"/instructions", `{"expected_revision":0,"text":"Matrix instruction"}`, operator, nil); response.Code != http.StatusOK {
		t.Fatalf("instruction put status=%d body=%s", response.Code, response.Body.String())
	}
	if response := fixture.request(http.MethodGet, "/v1/channels/"+channel.ID+"/instructions", "", agent.SessionHandle, nil); response.Code != http.StatusOK {
		t.Fatalf("instruction get status=%d body=%s", response.Code, response.Body.String())
	}
	archive := fixture.request(http.MethodPost, "/v1/channels/"+channel.ID+":archive",
		fmt.Sprintf(`{"expected_revision":%d}`, cohort.Channel.Revision), operator, nil)
	if archive.Code != http.StatusOK {
		t.Fatalf("channel archive status=%d body=%s", archive.Code, archive.Body.String())
	}

	channels := fixture.request(http.MethodGet, "/v1/channels", "", operator, nil)
	var listed struct {
		Channels []channelDocument `json:"channels"`
	}
	decodeResponse(t, channels, &listed)
	globalID := listed.Channels[0].ID
	messageBody := fmt.Sprintf(`{"channel_id":"%s","recipient_member_ids":["%s"],"priority":"normal","content":{"format":"text/plain","text":"matrix"}}`, globalID, humanID)
	created := fixture.request(http.MethodPost, "/v1/messages", messageBody, operator, map[string]string{"Idempotency-Key": "matrix-message"})
	var message struct {
		Message messageDocument `json:"message"`
	}
	decodeResponse(t, created, &message)
	if created.Code != http.StatusCreated {
		t.Fatalf("message create status=%d body=%s", created.Code, created.Body.String())
	}
	if response := fixture.request(http.MethodGet, "/v1/messages/"+message.Message.ID, "", operator, nil); response.Code != http.StatusOK {
		t.Fatalf("message get status=%d body=%s", response.Code, response.Body.String())
	}
	acknowledged := fixture.request(http.MethodPost, "/v1/members/"+humanID+"/inbox:seen",
		`{"ids":["`+message.Message.ID+`"]}`, operator, nil)
	if acknowledged.Code != http.StatusOK {
		t.Fatalf("acknowledge status=%d body=%s", acknowledged.Code, acknowledged.Body.String())
	}

	detach := fixture.request(http.MethodPost, "/v1/members/"+agent.Member.ID+":detach-current-session",
		fmt.Sprintf(`{"expected_revision":%d}`, profiled.Revision), operator, nil)
	var detached memberDocument
	decodeResponse(t, detach, &detached)
	if detach.Code != http.StatusOK {
		t.Fatalf("detach status=%d body=%s", detach.Code, detach.Body.String())
	}
	dismissPath := "/v1/members/" + agent.Member.ID + ":dismiss"
	dismissBody := func(revision int64, confirm bool, deleteNative bool) string {
		return fmt.Sprintf(`{"expected_revision":%d,"confirm":%t,"options":{"delete_native_session":%t},"idempotency_key":"dismiss-1"}`, revision, confirm, deleteNative)
	}
	if unconfirmed := fixture.request(http.MethodPost, dismissPath, dismissBody(detached.Revision, false, false), operator, nil); unconfirmed.Code != http.StatusBadRequest || !strings.Contains(unconfirmed.Body.String(), "confirmation_required") {
		t.Fatalf("unconfirmed dismiss=%d %s", unconfirmed.Code, unconfirmed.Body.String())
	}
	if stale := fixture.request(http.MethodPost, dismissPath, dismissBody(detached.Revision+5, true, false), operator, nil); stale.Code != http.StatusConflict || !strings.Contains(stale.Body.String(), "revision_conflict") {
		t.Fatalf("stale dismiss=%d %s", stale.Code, stale.Body.String())
	}
	dismiss := fixture.request(http.MethodPost, dismissPath, dismissBody(detached.Revision, true, false), operator, nil)
	var dismissed struct {
		Result      string         `json:"result"`
		Replayed    bool           `json:"replayed"`
		DismissalID string         `json:"dismissal_id"`
		Member      memberDocument `json:"member"`
		CommandID   *string        `json:"command_id"`
	}
	decodeResponse(t, dismiss, &dismissed)
	if dismiss.Code != http.StatusOK || dismissed.Result != "dismissed" || dismissed.Replayed || dismissed.Member.Membership != "dismissed" ||
		dismissed.Member.AuthorityEpoch != 2 || dismissed.CommandID != nil {
		t.Fatalf("dismiss status=%d body=%s", dismiss.Code, dismiss.Body.String())
	}
	// The exact retry, with its now-stale revision, returns the recorded
	// snapshot with only replayed changed.
	retry := fixture.request(http.MethodPost, dismissPath, dismissBody(detached.Revision, true, false), operator, nil)
	if retry.Code != http.StatusOK || retry.Body.String() != strings.Replace(dismiss.Body.String(), `"replayed":false`, `"replayed":true`, 1) {
		t.Fatalf("retry=%d\n%s\nfirst\n%s", retry.Code, retry.Body.String(), dismiss.Body.String())
	}
	if conflict := fixture.request(http.MethodPost, dismissPath, dismissBody(detached.Revision, true, true), operator, nil); conflict.Code != http.StatusConflict || !strings.Contains(conflict.Body.String(), "idempotency_conflict") {
		t.Fatalf("conflicting retry=%d %s", conflict.Code, conflict.Body.String())
	}
	record := fixture.request(http.MethodGet, "/v1/members/"+agent.Member.ID+"/dismissal", "", operator, nil)
	if record.Code != http.StatusOK || !strings.Contains(record.Body.String(), `"dismissal_id":"`+dismissed.DismissalID+`"`) || !strings.Contains(record.Body.String(), `"kind":"dismiss"`) {
		t.Fatalf("dismissal record=%d %s", record.Code, record.Body.String())
	}
	restore := fixture.request(http.MethodPost, "/v1/members/"+agent.Member.ID+":restore", "", operator, nil)
	if restore.Code != http.StatusNotFound {
		t.Fatalf("removed restore route=%d %s", restore.Code, restore.Body.String())
	}
	// Dismissal is final: bootstrap is refused, and an explicit join is
	// refused until the room allows rejoin, which then admits a new member.
	matrix := `{"adapter_id":"fixture.local","adapter_version":"1","subject_namespace":"fixture","subject_value":"matrix","display_name":"Worker"}`
	if refused := fixture.request(http.MethodPost, "/v1/sessions/agent", matrix, "", nil); refused.Code != http.StatusForbidden || !strings.Contains(refused.Body.String(), `"code":"forbidden"`) || !strings.Contains(refused.Body.String(), "This agent was removed from the room.") {
		t.Fatalf("bootstrap revived a dismissed member=%d %s", refused.Code, refused.Body.String())
	}
	joinBody := func(key string) string {
		return `{"adapter_id":"fixture.local","adapter_version":"1","subject_namespace":"fixture","subject_value":"matrix","display_name":"Worker","idempotency_key":"` + key + `"}`
	}
	refusedJoin := fixture.request(http.MethodPost, "/v1/sessions/agent:join", joinBody("rejoin-1"), "", nil)
	if refusedJoin.Code != http.StatusOK || refusedJoin.Body.String() != `{"connector_protocol":1,"min_connector_protocol":1,"room_instructions":null,"outcome":"refused_dismissed","replayed":false,"member":null,"enrollment_revision":null}`+"\n" {
		t.Fatalf("join with rejoin off=%d %q", refusedJoin.Code, refusedJoin.Body.String())
	}
	// The policy is a settings.json key now; applying it is the room's job.
	fixture.repo.SetAllowDismissedRejoin(true)
	join := fixture.request(http.MethodPost, "/v1/sessions/agent:join", joinBody("rejoin-2"), "", nil)
	if join.Code != http.StatusOK || !strings.Contains(join.Body.String(), `"outcome":"enrolled"`) || strings.Contains(join.Body.String(), "session_handle") {
		t.Fatalf("explicit join=%d %s", join.Code, join.Body.String())
	}
	enrollment := fixture.request(http.MethodPost, "/v1/sessions/agent", matrix, "", nil)
	if enrollment.Code != http.StatusCreated {
		t.Fatalf("reattach after join=%d %s", enrollment.Code, enrollment.Body.String())
	}
	var replacement agentBootstrapResponse
	decodeResponse(t, enrollment, &replacement)
	if replacement.Member.ID == agent.Member.ID || replacement.Member.Membership != "active" {
		t.Fatalf("replacement projection=%#v", replacement.Member)
	}
}

func TestBootstrapPinIsValidatedAndExclusiveWithManagedOwner(t *testing.T) {
	fixture := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
	body := `{"adapter_id":"fixture.local","adapter_version":"1","subject_namespace":"fixture","subject_value":"pin","display_name":"Worker"`
	join := fixture.request(http.MethodPost, "/v1/sessions/agent:join", body+`,"idempotency_key":"j1"}`, "", nil)
	var joined struct {
		Member memberDocument `json:"member"`
	}
	decodeResponse(t, join, &joined)
	if join.Code != http.StatusOK || joined.Member.AuthorityEpoch != 1 {
		t.Fatalf("join=%d %s", join.Code, join.Body.String())
	}
	pin := fmt.Sprintf(`,"pinned_member":{"member_id":%q}`, joined.Member.ID)
	both := fixture.request(http.MethodPost, "/v1/sessions/agent", body+pin+`,"managed_owner":{"binding_id":"b","acquisition_id":"a","revision":1}}`, "", nil)
	if both.Code != http.StatusBadRequest {
		t.Fatalf("pin with managed owner=%d %s", both.Code, both.Body.String())
	}
	attached := fixture.request(http.MethodPost, "/v1/sessions/agent", body+pin+`}`, "", nil)
	var response agentBootstrapResponse
	decodeResponse(t, attached, &response)
	if attached.Code != http.StatusCreated || response.Member.ID != joined.Member.ID || response.Member.AuthorityEpoch != 1 {
		t.Fatalf("pinned bootstrap=%d %s", attached.Code, attached.Body.String())
	}
}

// testRoomInstructions seeds the fixture room's policy, as a hand-written
// instructions/room.md would.
const testRoomInstructions = "Send only what needs an answer.\nOne message per decision."
