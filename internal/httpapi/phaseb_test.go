package httpapi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/session"
)

func bootstrapTestAgent(t *testing.T, fixture *apiFixture, subject string) (string, string) {
	t.Helper()
	response := fixture.request(http.MethodPost, "/v1/sessions/agent",
		fmt.Sprintf(`{"adapter_id":"fixture.local","adapter_version":"1","subject_namespace":"fixture","subject_value":%q,"display_name":"Agent"}`, subject), "", nil)
	var value struct {
		SessionHandle string         `json:"session_handle"`
		Member        memberDocument `json:"member"`
	}
	decodeResponse(t, response, &value)
	if response.Code != http.StatusCreated {
		t.Fatalf("agent bootstrap status=%d body=%s", response.Code, response.Body.String())
	}
	return value.SessionHandle, value.Member.ID
}

func TestPhaseBProjectSnapshotAndAgentStatus(t *testing.T) {
	fixture := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
	operator, humanID := bootstrapOperator(t, fixture, true)
	agent, agentID := bootstrapTestAgent(t, fixture, "phase-b-status")

	project := fixture.request(http.MethodGet, "/v1/project", "", operator, nil)
	if project.Code != http.StatusOK || project.Body.String() != `{"project_id":"`+apiTestProjectID+`"}`+"\n" {
		t.Fatalf("project status=%d body=%s", project.Code, project.Body.String())
	}
	evidence := time.Now().UTC().Add(-time.Second).Format(time.RFC3339Nano)
	statusBody := fmt.Sprintf(`{"status":"idle","reason":null,"observed_at":%q,"native_support":{"start":true,"queue":true,"steer":false,"interrupt":false}}`, evidence)
	status := fixture.request(http.MethodPut, "/v1/session/agent-status", statusBody, agent, nil)
	if status.Code != http.StatusOK || !bytes.Contains(status.Body.Bytes(), []byte(agentID)) {
		t.Fatalf("status=%d body=%s", status.Code, status.Body.String())
	}
	assertContractSchema(t, "/components/schemas/CurrentAgentStatus", status.Body.Bytes())
	operatorStatus := fixture.request(http.MethodPut, "/v1/session/agent-status", statusBody, operator, nil)
	if operatorStatus.Code != http.StatusForbidden {
		t.Fatalf("operator status=%d body=%s", operatorStatus.Code, operatorStatus.Body.String())
	}
	missingSupport := fixture.request(http.MethodPut, "/v1/session/agent-status",
		fmt.Sprintf(`{"status":"idle","reason":null,"observed_at":%q}`, evidence), agent, nil)
	if missingSupport.Code != http.StatusBadRequest {
		t.Fatalf("missing support status=%d body=%s", missingSupport.Code, missingSupport.Body.String())
	}
	for _, malformed := range []string{
		fmt.Sprintf(`{"status":"idle","reason":null,"observed_at":%q,"native_support":{"start":true,"queue":true,"steer":false}}`, evidence),
		fmt.Sprintf(`{"status":"idle","reason":null,"observed_at":%q,"native_support":{"start":null,"queue":true,"steer":false,"interrupt":false}}`, evidence),
		fmt.Sprintf(`{"status":"idle","status":"busy","reason":null,"observed_at":%q,"native_support":{"start":true,"queue":true,"steer":false,"interrupt":false}}`, evidence),
		fmt.Sprintf(`{"methods":null,"availability":{"state":"available","evidence_at":%q},"work_state":"idle"}`, evidence),
		fmt.Sprintf(`{"methods":[],"methods":[],"availability":{"state":"available","evidence_at":%q},"work_state":"idle"}`, evidence),
		fmt.Sprintf(`{"methods":[],"availability":{"state":"available","evidence_at":%q},"work_state":"idle","unknown":true}`, evidence),
		statusBody + `{}`,
		string([]byte{'{', '"', 'm', 'e', 't', 'h', 'o', 'd', 's', '"', ':', '[', ']', ',', '"', 'x', '"', ':', 0xff, '}'}),
	} {
		response := fixture.request(http.MethodPut, "/v1/session/agent-status", malformed, agent, nil)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("malformed status=%q code=%d body=%s", malformed, response.Code, response.Body.String())
		}
	}
	tooLarge := fixture.request(http.MethodPut, "/v1/session/agent-status", strings.Repeat(" ", maxAgentStatusBodyBytes+1), agent, nil)
	if tooLarge.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized status=%d body=%s", tooLarge.Code, tooLarge.Body.String())
	}

	snapshot := fixture.request(http.MethodGet, "/v1/snapshot", "", operator, nil)
	if snapshot.Code != http.StatusOK || bytes.Contains(snapshot.Body.Bytes(), []byte(agent)) ||
		bytes.Contains(snapshot.Body.Bytes(), []byte("session_id")) || bytes.Contains(snapshot.Body.Bytes(), []byte("subject_value")) {
		t.Fatalf("snapshot status=%d body=%s", snapshot.Code, snapshot.Body.String())
	}
	var document snapshotDocument
	decodeResponse(t, snapshot, &document)
	if document.SendWaitTimeoutMS != 1 || document.Project["project_id"] != apiTestProjectID || document.Caller.MemberID != humanID ||
		document.Caller.InboxCursor == nil || len(document.Live.Members) < 2 {
		t.Fatalf("snapshot document=%#v", document)
	}
}

func TestPhaseBBackwardPaginationAndCursorErrors(t *testing.T) {
	fixture := newAPIFixture(t, nil)
	handle, humanID := bootstrapOperator(t, fixture, true)
	channels := fixture.request(http.MethodGet, "/v1/channels", "", handle, nil)
	var channelList struct {
		Channels []channelDocument `json:"channels"`
	}
	decodeResponse(t, channels, &channelList)
	var last int64
	for index := 0; index < 3; index++ {
		body := fmt.Sprintf(`{"channel_id":"%s","recipient_member_ids":["%s"],"priority":"normal","content":{"format":"text/plain","text":"%d"}}`, channelList.Channels[0].ID, humanID, index)
		response := fixture.request(http.MethodPost, "/v1/messages", body, handle, map[string]string{"Idempotency-Key": fmt.Sprintf("backward-%d", index)})
		var value struct {
			Message messageDocument `json:"message"`
		}
		decodeResponse(t, response, &value)
		last = value.Message.AcceptedSequence
	}
	response := fixture.request(http.MethodGet, fmt.Sprintf("/v1/messages?at_or_before_sequence=%d&limit=2", last), "", handle, nil)
	var page struct {
		Messages               []messageDocument `json:"messages"`
		NextAtOrBeforeSequence *int64            `json:"next_at_or_before_sequence"`
	}
	decodeResponse(t, response, &page)
	if response.Code != http.StatusOK || len(page.Messages) != 2 || page.Messages[0].AcceptedSequence >= page.Messages[1].AcceptedSequence || page.NextAtOrBeforeSequence == nil {
		t.Fatalf("backward page status=%d body=%s", response.Code, response.Body.String())
	}
	inbox := fixture.request(http.MethodGet, fmt.Sprintf("/v1/members/%s/inbox?at_or_before_sequence=%d&limit=2", humanID, last), "", handle, nil)
	if inbox.Code != http.StatusOK || !bytes.Contains(inbox.Body.Bytes(), []byte("next_at_or_before_sequence")) {
		t.Fatalf("backward inbox status=%d body=%s", inbox.Code, inbox.Body.String())
	}
	conflict := fixture.request(http.MethodGet, "/v1/messages?after_sequence=0&at_or_before_sequence=0", "", handle, nil)
	if conflict.Code != http.StatusBadRequest {
		t.Fatalf("cursor conflict status=%d body=%s", conflict.Code, conflict.Body.String())
	}
	beyond := fixture.request(http.MethodPut, "/v1/members/"+humanID+"/inbox-cursor", `{"through_sequence":9223372036854775807}`, handle, nil)
	if beyond.Code != http.StatusBadRequest || !bytes.Contains(beyond.Body.Bytes(), []byte(`"code":"invalid_request"`)) {
		t.Fatalf("beyond cursor status=%d body=%s", beyond.Code, beyond.Body.String())
	}
}

func TestSSEInitialReplayWakePrivacyAndShutdown(t *testing.T) {
	fixture := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
	handle, humanID := bootstrapOperator(t, fixture, true)
	agentHandle, agentID := bootstrapTestAgent(t, fixture, "sse-agent")
	snapshotResponse := fixture.request(http.MethodGet, "/v1/snapshot", "", handle, nil)
	var snapshot snapshotDocument
	decodeResponse(t, snapshotResponse, &snapshot)

	httpServer := httptest.NewServer(fixture.handler)
	defer httpServer.Close()
	request, err := http.NewRequest(http.MethodGet, fmt.Sprintf("%s/v1/events?after_sequence=%d", httpServer.URL, snapshot.ThroughSequence), nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", session.AuthorizationScheme+" "+handle)
	request.Header.Set("Accept", "text/event-stream")
	response, err := httpServer.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || response.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("SSE status=%d headers=%v", response.StatusCode, response.Header)
	}
	reader := bufio.NewReader(response.Body)
	first := readSSEEvent(t, reader)
	if !strings.Contains(first, "event: live.snapshot") || strings.Contains(first, "id:") || strings.Contains(first, "session_id") || strings.Contains(first, handle) {
		t.Fatalf("unsafe first SSE event: %q", first)
	}
	evidence := time.Now().UTC().Add(-time.Second).Format(time.RFC3339Nano)
	statusBody := fmt.Sprintf(`{"status":"busy","reason":null,"observed_at":%q,"native_support":{"start":true,"queue":true,"steer":false,"interrupt":false}}`, evidence)
	status := fixture.request(http.MethodPut, "/v1/session/agent-status", statusBody, agentHandle, nil)
	if status.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", status.Code, status.Body.String())
	}
	memberEvent := readSSEEvent(t, reader)
	if !strings.Contains(memberEvent, "event: live.member") || !strings.Contains(memberEvent, `"id":"`+agentID+`"`) ||
		strings.Contains(memberEvent, `"member":`) || strings.Contains(memberEvent, "generation") || strings.Contains(memberEvent, "session_id") {
		t.Fatalf("invalid live.member wire event: %q", memberEvent)
	}
	for _, line := range strings.Split(memberEvent, "\n") {
		if strings.HasPrefix(line, "data: ") {
			assertCanonicalMemberSurfaces(t, fixture, handle, agentID, []byte(strings.TrimPrefix(line, "data: ")))
		}
	}
	if err := fixture.repo.SetLiveRuntime("ready", true); err != nil {
		t.Fatal(err)
	}
	runtimeEvent := readSSEEvent(t, reader)
	if !strings.Contains(runtimeEvent, "event: live.runtime") || !strings.Contains(runtimeEvent, `"idle_grace_active":true`) ||
		strings.Contains(runtimeEvent, `"runtime":`) || strings.Contains(runtimeEvent, "generation") {
		t.Fatalf("invalid live.runtime wire event: %q", runtimeEvent)
	}
	channels := fixture.request(http.MethodGet, "/v1/channels", "", handle, nil)
	var channelList struct {
		Channels []channelDocument `json:"channels"`
	}
	decodeResponse(t, channels, &channelList)
	body := fmt.Sprintf(`{"channel_id":"%s","recipient_member_ids":["%s"],"priority":"normal","content":{"format":"text/plain","text":"wake"}}`, channelList.Channels[0].ID, humanID)
	message := fixture.request(http.MethodPost, "/v1/messages", body, handle, map[string]string{"Idempotency-Key": "sse-wake"})
	if message.Code != http.StatusCreated {
		t.Fatalf("message status=%d body=%s", message.Code, message.Body.String())
	}
	durable := readSSEEvent(t, reader)
	if !strings.Contains(durable, "event: durable.event") || !strings.Contains(durable, "message.accepted") || strings.Contains(durable, "idempotency") || strings.Contains(durable, "session_id") {
		t.Fatalf("unsafe durable SSE event: %q", durable)
	}
	fixture.server.StopStreams()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := fixture.server.WaitStreams(ctx); err != nil {
		t.Fatalf("stream did not unregister: %v", err)
	}
}

func readSSEEvent(t *testing.T, reader *bufio.Reader) string {
	t.Helper()
	var result strings.Builder
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read SSE event: %v; partial=%q", err, result.String())
		}
		result.WriteString(line)
		if line == "\n" {
			return result.String()
		}
	}
}

func TestEventCursorValidationBeforeHeaders(t *testing.T) {
	fixture := newAPIFixture(t, nil)
	handle, _ := bootstrapOperator(t, fixture, true)
	for _, test := range []struct {
		path   string
		header string
	}{
		{"/v1/events", ""},
		{"/v1/events?after_sequence=-1", ""},
		{"/v1/events?after_sequence=0&unknown=1", ""},
		{"/v1/events?after_sequence=0", "1"},
		{"/v1/events?after_sequence=9223372036854775807", ""},
	} {
		request := httptest.NewRequest(http.MethodGet, test.path, nil)
		request.Header.Set("Authorization", session.AuthorizationScheme+" "+handle)
		request.Header.Set("Accept", "text/event-stream")
		if test.header != "" {
			request.Header.Set("Last-Event-ID", test.header)
		}
		response := httptest.NewRecorder()
		fixture.handler.ServeHTTP(response, request)
		if response.Code != http.StatusBadRequest || response.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("%s status=%d headers=%v body=%s", test.path, response.Code, response.Header(), response.Body.String())
		}
	}
}

func TestEventCursorLastEventIDAndMatchingDualResume(t *testing.T) {
	fixture := newAPIFixture(t, nil)
	handle, _ := bootstrapOperator(t, fixture, true)
	snapshotResponse := fixture.request(http.MethodGet, "/v1/snapshot", "", handle, nil)
	var snapshot snapshotDocument
	decodeResponse(t, snapshotResponse, &snapshot)
	httpServer := httptest.NewServer(fixture.handler)
	defer httpServer.Close()
	for _, path := range []string{"/v1/events", fmt.Sprintf("/v1/events?after_sequence=%d", snapshot.ThroughSequence)} {
		request, err := http.NewRequest(http.MethodGet, httpServer.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", session.AuthorizationScheme+" "+handle)
		request.Header.Set("Accept", "text/event-stream")
		request.Header.Set("Last-Event-ID", fmt.Sprint(snapshot.ThroughSequence))
		response, err := httpServer.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != http.StatusOK {
			t.Fatalf("resume %s status=%d", path, response.StatusCode)
		}
		if first := readSSEEvent(t, bufio.NewReader(response.Body)); !strings.Contains(first, "event: live.snapshot") {
			t.Fatalf("resume first event=%q", first)
		}
		response.Body.Close()
	}
}

func TestSSEDoesNotRenewLeaseAndClosesAtDeadline(t *testing.T) {
	fixture := newAPIFixtureWithSessionConfig(t, nil, session.Config{
		LeaseDuration: 500 * time.Millisecond, HeartbeatRecommendation: 100 * time.Millisecond, ReapInterval: 100 * time.Millisecond,
	})
	handle, _ := bootstrapOperator(t, fixture, true)
	snapshotResponse := fixture.request(http.MethodGet, "/v1/snapshot", "", handle, nil)
	var snapshot snapshotDocument
	decodeResponse(t, snapshotResponse, &snapshot)
	httpServer := httptest.NewServer(fixture.handler)
	defer httpServer.Close()
	request, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("%s/v1/events?after_sequence=%d", httpServer.URL, snapshot.ThroughSequence), nil)
	request.Header.Set("Authorization", session.AuthorizationScheme+" "+handle)
	request.Header.Set("Accept", "text/event-stream")
	response, err := httpServer.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if response.Header.Get("Teamup-Session-Expires-At") != "" {
		t.Fatalf("SSE advertised a renewed lease: %v", response.Header)
	}
	reader := bufio.NewReader(response.Body)
	_ = readSSEEvent(t, reader)
	done := make(chan error, 1)
	go func() {
		_, readErr := io.ReadAll(reader)
		done <- readErr
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		response.Body.Close()
		t.Fatal("SSE remained open beyond the nonrenewed lease deadline")
	}
	response.Body.Close()
}

func TestSSEFilteredSuffixEmitsDurableCursor(t *testing.T) {
	fixture := newAPIFixture(t, nil)
	handle, _ := bootstrapOperator(t, fixture, true)
	snapshotResponse := fixture.request(http.MethodGet, "/v1/snapshot", "", handle, nil)
	var snapshot snapshotDocument
	decodeResponse(t, snapshotResponse, &snapshot)
	if _, err := fixture.store.DB().Exec(`INSERT INTO durable_events(
event_id, event_type, schema_version, committed_at_us, actor_role,
affected_entity_type, affected_entity_id, operation, payload_json
) VALUES('evt_00000000000000000000000000', 'session.closed', 1, ?, 'system',
'session', 'ses_00000000000000000000000000', 'private.close', '{}')`, time.Now().UTC().UnixMicro()); err != nil {
		t.Fatal(err)
	}
	var through int64
	if err := fixture.store.DB().QueryRow("SELECT max(sequence) FROM durable_events").Scan(&through); err != nil {
		t.Fatal(err)
	}
	httpServer := httptest.NewServer(fixture.handler)
	defer httpServer.Close()
	request, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("%s/v1/events?after_sequence=%d", httpServer.URL, snapshot.ThroughSequence), nil)
	request.Header.Set("Authorization", session.AuthorizationScheme+" "+handle)
	request.Header.Set("Accept", "text/event-stream")
	response, err := httpServer.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	reader := bufio.NewReader(response.Body)
	_ = readSSEEvent(t, reader)
	cursor := readSSEEvent(t, reader)
	wantID := fmt.Sprintf("id: %d", through)
	wantData := fmt.Sprintf(`"through_sequence":%d`, through)
	if !strings.Contains(cursor, "event: durable.cursor") || !strings.Contains(cursor, wantID) || !strings.Contains(cursor, wantData) || strings.Contains(cursor, "session") {
		t.Fatalf("filtered cursor event=%q", cursor)
	}
}

func TestSnapshotEncodeLimitAndErrorMappings(t *testing.T) {
	fixture := newAPIFixture(t, nil)
	handle, _ := bootstrapOperator(t, fixture, true)
	fixture.server.maxSnapshotBytes = 1
	response := fixture.request(http.MethodGet, "/v1/snapshot", "", handle, nil)
	if response.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("snapshot limit status=%d body=%s", response.Code, response.Body.String())
	}
	encoded, _ := json.Marshal(mapError(fmt.Errorf("wrapped: %w", chat.ErrLiveSessionEnded)))
	if !bytes.Contains(encoded, []byte("unauthenticated")) {
		t.Fatalf("terminal live auth mapping=%s", encoded)
	}
}

func TestEventRoomAuthenticationFallbackClassification(t *testing.T) {
	for _, err := range []error{
		session.ErrUnauthenticated,
		session.ErrSessionClosed,
		session.ErrSessionExpired,
		session.ErrSessionRevoked,
		fmt.Errorf("wrapped: %w", session.ErrUnauthenticated),
	} {
		if !isRoomAuthenticationError(err) {
			t.Fatalf("expected service-auth fallback for %v", err)
		}
	}
	for _, err := range []error{
		chat.ErrResourceLimit,
		chat.ErrServerStopping,
		chat.ErrSessionFence,
		errors.New("storage unavailable"),
	} {
		if isRoomAuthenticationError(err) {
			t.Fatalf("unexpected service-auth fallback for %v", err)
		}
	}
}
