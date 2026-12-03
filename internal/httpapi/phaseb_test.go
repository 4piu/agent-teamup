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
	"sync/atomic"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/session"
)

func bootstrapTestAgent(t *testing.T, fixture *apiFixture, subject string) (string, string) {
	t.Helper()
	response := fixture.joinAndBootstrap(
		fmt.Sprintf(`{"adapter_id":"fixture.local","adapter_version":"1","subject_namespace":"fixture","subject_value":%q,"display_name":"Agent"}`, subject))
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

func TestEventStreamCursorBelowFloorReturnsResetSnapshot(t *testing.T) {
	fixture := newAPIFixture(t, nil)
	handle, _ := bootstrapOperator(t, fixture, true)
	var watermark int64
	if err := fixture.store.DB().QueryRow(`SELECT next-1 FROM project_sequence`).Scan(&watermark); err != nil {
		t.Fatal(err)
	}
	if watermark < 1 {
		t.Fatal("bootstrap did not allocate a sequence")
	}
	if _, err := fixture.store.DB().Exec(`UPDATE project_sequence SET floor=?`, watermark); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(fixture.handler)
	defer server.Close()
	request, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("%s/v1/events?after_sequence=%d", server.URL, watermark-1), nil)
	request.Header.Set("Authorization", session.AuthorizationScheme+" "+handle)
	request.Header.Set("Accept", "text/event-stream")
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	frame := readSSEEvent(t, bufio.NewReader(response.Body))
	if response.StatusCode != http.StatusOK || !strings.Contains(frame, "event: live.snapshot") ||
		!strings.Contains(frame, fmt.Sprintf("id: %d", watermark)) || !strings.Contains(frame, `"cursor_reset":true`) {
		t.Fatalf("expired cursor status=%d frame=%q", response.StatusCode, frame)
	}
}

func TestEventStreamKeepaliveDoesNotScanDurableStorage(t *testing.T) {
	fixture := newAPIFixture(t, nil)
	handle, _ := bootstrapOperator(t, fixture, true)
	snapshotResponse := fixture.request(http.MethodGet, "/v1/snapshot", "", handle, nil)
	var snapshot snapshotDocument
	decodeResponse(t, snapshotResponse, &snapshot)
	var scans atomic.Int64
	keepalives := make(chan time.Time, 3)
	fixture.server.sseKeepaliveC = keepalives
	fixture.server.onDurableScan = func() { scans.Add(1) }
	httpServer := httptest.NewServer(fixture.handler)
	defer httpServer.Close()
	request, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("%s/v1/events?after_sequence=%d", httpServer.URL, snapshot.ThroughSequence), nil)
	request.Header.Set("Authorization", session.AuthorizationScheme+" "+handle)
	request.Header.Set("Accept", "text/event-stream")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	request = request.WithContext(ctx)
	response, err := httpServer.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	reader := bufio.NewReader(response.Body)
	for offset := 20; offset <= 60; offset += 20 {
		keepalives <- time.Unix(int64(offset), 0)
		_ = readSSEEvent(t, reader)
	}
	if got := scans.Load(); got != 0 {
		t.Fatalf("idle keepalives caused %d durable scans", got)
	}
}

func TestDurableWakesAreMicroBatched(t *testing.T) {
	fixture := newAPIFixture(t, nil)
	handle, humanID := bootstrapOperator(t, fixture, true)
	snapshotResponse := fixture.request(http.MethodGet, "/v1/snapshot", "", handle, nil)
	var snapshot snapshotDocument
	decodeResponse(t, snapshotResponse, &snapshot)
	gate := make(chan time.Time)
	entered := make(chan struct{}, 1)
	var scans atomic.Int64
	fixture.server.eventBatchWindow = 100 * time.Millisecond
	fixture.server.eventBatchAfter = func(time.Duration) <-chan time.Time { entered <- struct{}{}; return gate }
	fixture.server.onDurableScan = func() { scans.Add(1) }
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
	if first := readSSEEvent(t, reader); !strings.Contains(first, "event: live.snapshot") || !strings.Contains(first, `"cursor_reset":false`) {
		t.Fatalf("first frame=%q", first)
	}
	channels := fixture.request(http.MethodGet, "/v1/channels", "", handle, nil)
	var list struct {
		Channels []channelDocument `json:"channels"`
	}
	decodeResponse(t, channels, &list)
	send := func(key string) {
		body := fmt.Sprintf(`{"channel_id":"%s","recipient_member_ids":["%s"],"priority":"normal","content":{"format":"text/plain","text":"%s"}}`, list.Channels[0].ID, humanID, key)
		if result := fixture.request(http.MethodPost, "/v1/messages", body, handle, map[string]string{"Idempotency-Key": key}); result.Code != http.StatusCreated {
			t.Fatalf("send %s: %d %s", key, result.Code, result.Body.String())
		}
	}
	send("batch-1")
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("batch window was not entered")
	}
	send("batch-2")
	send("batch-3")
	if scans.Load() != 0 {
		t.Fatalf("scan occurred before batch window closed")
	}
	close(gate)
	_ = readSSEEvent(t, reader)
	if scans.Load() != 1 {
		t.Fatalf("scans=%d want 1", scans.Load())
	}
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
	statusBody := fmt.Sprintf(`{"status":"idle","reason":null,"observed_at":%q,"limit_hold":null,"native_support":{"start":true,"queue":true,"steer":false,"interrupt":false}}`, evidence)
	status := fixture.request(http.MethodPut, "/v1/session/agent-status", statusBody, agent, nil)
	if status.Code != http.StatusOK || !bytes.Contains(status.Body.Bytes(), []byte(agentID)) {
		t.Fatalf("status=%d body=%s", status.Code, status.Body.String())
	}
	assertContractSchema(t, "/components/schemas/CurrentAgentStatus", status.Body.Bytes())
	if bytes.Contains(status.Body.Bytes(), []byte(`"fresh_until"`)) {
		t.Fatalf("agent status still carries an expiry: %s", status.Body.String())
	}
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
		fmt.Sprintf(`{"status":"idle","reason":null,"observed_at":%q,"limit_hold":null,"native_support":{"start":true,"queue":true,"steer":false}}`, evidence),
		fmt.Sprintf(`{"status":"idle","reason":null,"observed_at":%q,"limit_hold":null,"native_support":{"start":null,"queue":true,"steer":false,"interrupt":false}}`, evidence),
		fmt.Sprintf(`{"status":"idle","status":"busy","reason":null,"observed_at":%q,"limit_hold":null,"native_support":{"start":true,"queue":true,"steer":false,"interrupt":false}}`, evidence),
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
	if document.Project["project_id"] != apiTestProjectID || document.Caller.MemberID != humanID ||
		len(document.Live.Members) < 2 || bytes.Contains(snapshot.Body.Bytes(), []byte("send_wait_timeout_ms")) ||
		bytes.Contains(snapshot.Body.Bytes(), []byte("inbox_cursor")) {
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
	conflict := fixture.request(http.MethodGet, "/v1/messages?after_sequence=0&at_or_before_sequence=0", "", handle, nil)
	if conflict.Code != http.StatusBadRequest {
		t.Fatalf("cursor conflict status=%d body=%s", conflict.Code, conflict.Body.String())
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
	request, err := http.NewRequest(http.MethodGet, httpServer.URL+"/v1/events", nil)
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
	if !strings.Contains(first, "event: live.snapshot") || !strings.Contains(first, fmt.Sprintf("id: %d", snapshot.ThroughSequence)) ||
		!strings.Contains(first, `"cursor_reset":true`) || !strings.Contains(first, fmt.Sprintf(`"cursor":%d`, snapshot.ThroughSequence)) ||
		strings.Contains(first, "session_id") || strings.Contains(first, handle) {
		t.Fatalf("unsafe first SSE event: %q", first)
	}
	evidence := time.Now().UTC().Add(-time.Second).Format(time.RFC3339Nano)
	statusBody := fmt.Sprintf(`{"status":"busy","reason":null,"observed_at":%q,"limit_hold":null,"native_support":{"start":true,"queue":true,"steer":false,"interrupt":false}}`, evidence)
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
	if err := fixture.repo.SetLiveRuntime("ready"); err != nil {
		t.Fatal(err)
	}
	runtimeEvent := readSSEEvent(t, reader)
	if !strings.Contains(runtimeEvent, "event: live.runtime") || strings.Contains(runtimeEvent, `"idle_grace_active"`) ||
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
		{"/v1/events?after_sequence=-1", ""},
		{"/v1/events?after_sequence=0&unknown=1", ""},
		{"/v1/events?after_sequence=0", "1"},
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
	if _, err := fixture.store.DB().Exec(`UPDATE project_sequence
SET next = (SELECT max(sequence) + 1 FROM durable_events) WHERE singleton = 1`); err != nil {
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
	if first := readSSEEvent(t, reader); !strings.Contains(first, "event: live.snapshot") {
		t.Fatalf("first frame=%q", first)
	}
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

// room.md §3.4: service events go to people, including unattached operators,
// and never to agent streams. The final room event bounds the negative check.
func TestP6EventStreamRoleAudience(t *testing.T) {
	fixture := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
	operator, _ := bootstrapOperator(t, fixture, true)
	unattached, _ := bootstrapOperator(t, fixture, false)
	agent, _ := bootstrapTestAgent(t, fixture, "p6-stream-audience")
	var after int64
	if err := fixture.store.DB().QueryRow(`SELECT next-1 FROM project_sequence`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	serviceID := "svc_00000000000000000000000000"
	now := time.Now().UTC().UnixMicro()
	if _, err := fixture.store.DB().Exec(`INSERT INTO plugin_enablements(plugin_id,component_kind,service_id,enabled,approved_registration_path,approved_registration_revision,revision,created_at_us,updated_at_us) VALUES('fixture.audience','service',?,1,'/fixture',1,1,?,?)`, serviceID, now, now); err != nil {
		t.Fatal(err)
	}
	events := []string{"service.enablement.updated", "service.runtime.updated", "service.resources.reset", "service.command.accepted", "service.command.dispatched", "service.command.succeeded", "service.command.failed", "service.command.outcome_unknown"}
	for i, name := range events {
		kind, id := "service", serviceID
		if strings.HasPrefix(name, "service.command.") {
			kind, id = "service_command", "cmd_00000000000000000000000000"
		}
		if _, err := fixture.store.DB().Exec(`INSERT INTO durable_events(event_id,event_type,schema_version,committed_at_us,actor_role,affected_entity_type,affected_entity_id,operation,payload_json) VALUES(?,?,1,?,'system',?,?,'audience','{}')`, fmt.Sprintf("evt_%026d", i+1), name, now, kind, id); err != nil {
			t.Fatal(err)
		}
	}
	var resourceSequence int64
	if err := fixture.store.DB().QueryRow(`SELECT max(sequence)+1 FROM durable_events`).Scan(&resourceSequence); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.DB().Exec(`INSERT INTO service_resources(service_id,resource_type,resource_id,revision,sequence,updated_at_us) VALUES(?,'fixture','audience',1,?,?)`, serviceID, resourceSequence, now); err != nil {
		t.Fatal(err)
	}
	events = append(events, "service.resource.updated")
	if _, err := fixture.store.DB().Exec(`INSERT INTO durable_events(sequence,event_id,event_type,schema_version,committed_at_us,actor_role,affected_entity_type,affected_entity_id,operation,payload_json) VALUES(?,'evt_00000000000000000000000099','config.changed',1,?,'system','room',?,'audience.end','{}')`, resourceSequence+1, now, apiTestProjectID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.DB().Exec(`UPDATE project_sequence SET next=(SELECT max(sequence)+1 FROM durable_events) WHERE singleton=1`); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(fixture.handler)
	defer server.Close()
	for _, actor := range []struct {
		name, handle string
		person       bool
	}{{"agent", agent, false}, {"operator", operator, true}, {"unattached_operator", unattached, true}} {
		t.Run(actor.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			request, _ := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/v1/events?after_sequence=%d", server.URL, after), nil)
			request.Header.Set("Authorization", session.AuthorizationScheme+" "+actor.handle)
			request.Header.Set("Accept", "text/event-stream")
			response, err := server.Client().Do(request)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			if response.StatusCode != http.StatusOK {
				t.Fatalf("stream status %d", response.StatusCode)
			}
			reader := bufio.NewReader(response.Body)
			seen := map[string]int{}
			for {
				frame := readSSEEvent(t, reader)
				if strings.Contains(frame, `"event_type":"config.changed"`) {
					break
				}
				for _, name := range events {
					if strings.Contains(frame, `"event_type":"`+name+`"`) {
						seen[name]++
					}
				}
			}
			for _, name := range events {
				want := 0
				if actor.person {
					want = 1
				}
				if seen[name] != want {
					t.Errorf("%s count=%d, want %d", name, seen[name], want)
				}
			}
		})
	}
}
