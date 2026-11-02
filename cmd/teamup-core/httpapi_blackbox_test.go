//go:build linux

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// This black-box client intentionally imports no Teamup packages. It discovers
// the Unix endpoint through stable CLI JSON and speaks the public protocol.
type externalAPIClient struct {
	http *http.Client
}

func newExternalAPIClient(socket string) *externalAPIClient {
	transport := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}
	return &externalAPIClient{http: &http.Client{Transport: transport, Timeout: 3 * time.Second}}
}

// joinAndBootstrap is a BYOC agent attach after P3: explicit join
// (enrollment only), then the reattach-only bootstrap.
func (client *externalAPIClient) joinAndBootstrap(t *testing.T, body string) (int, []byte) {
	t.Helper()
	var fields map[string]any
	if err := json.Unmarshal([]byte(body), &fields); err != nil {
		t.Fatal(err)
	}
	fields["idempotency_key"] = "fixture-join"
	fields["connector_protocol"] = 1
	joinBody, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	if code, joined := client.request(t, http.MethodPost, "/v1/sessions/agent:join", string(joinBody), "", nil); code != http.StatusOK || !bytes.Contains(joined, []byte(`"outcome":"enrolled"`)) {
		t.Fatalf("agent join status=%d body=%s", code, joined)
	}
	delete(fields, "idempotency_key")
	bootstrapBody, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return client.request(t, http.MethodPost, "/v1/sessions/agent", string(bootstrapBody), "", nil)
}

// tryRequest is request without failing the test on a transport error, for
// requests that may race a server shutting down.
func (client *externalAPIClient) tryRequest(method, path, body, handle string, headers map[string]string) (int, error) {
	request, err := http.NewRequest(method, "http://teamup.local"+path, strings.NewReader(body))
	if err != nil {
		return 0, err
	}
	if handle != "" {
		request.Header.Set("Authorization", "TeamupSession "+handle)
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response, err := client.http.Do(request)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, response.Body)
	return response.StatusCode, nil
}

func (client *externalAPIClient) request(t *testing.T, method, path, body, handle string, headers map[string]string) (int, []byte) {
	t.Helper()
	request, err := http.NewRequest(method, "http://teamup.local"+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	if handle != "" {
		request.Header.Set("Authorization", "TeamupSession "+handle)
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response, err := client.http.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, data
}

type externalRuntimeStatus struct {
	ProjectID  string  `json:"project_id"`
	State      string  `json:"state"`
	PID        int     `json:"pid"`
	SocketPath string  `json:"socket_path"`
	OnDemand   bool    `json:"on_demand"`
	ManualHold bool    `json:"manual_hold"`
	Phase      *string `json:"phase"`
}

func externalStatus(t *testing.T, harness *runtimeHarness, project string) externalRuntimeStatus {
	t.Helper()
	output := harness.mustRun(t, project, "server", "status", "--json")
	var status externalRuntimeStatus
	if err := json.Unmarshal([]byte(output), &status); err != nil {
		t.Fatalf("decode server status: %v; output=%q", err, output)
	}
	if status.ProjectID == "" || status.State != "running" || status.PID <= 0 || status.SocketPath == "" {
		t.Fatalf("incomplete runtime discovery: %#v", status)
	}
	if bytes.Contains([]byte(output), []byte("session_handle")) || bytes.Contains([]byte(output), []byte("TeamupSession")) {
		t.Fatalf("runtime discovery leaked a credential: %s", output)
	}
	return status
}

func externalOperator(t *testing.T, client *externalAPIClient, attached bool) (handle, memberID string) {
	t.Helper()
	code, data := client.request(t, http.MethodPost, "/v1/sessions/operator", fmt.Sprintf(`{"attach_human":%t,"connector_protocol":1}`, attached), "", nil)
	if code != http.StatusCreated {
		t.Fatalf("operator bootstrap status=%d body=%s", code, data)
	}
	var response struct {
		SessionHandle string `json:"session_handle"`
		Member        *struct {
			ID string `json:"id"`
		} `json:"member"`
	}
	if err := json.Unmarshal(data, &response); err != nil {
		t.Fatal(err)
	}
	if response.Member != nil {
		memberID = response.Member.ID
	}
	return response.SessionHandle, memberID
}

func TestHTTPAPIExternalBlackBox(t *testing.T) {
	harness := newRuntimeHarness(t)
	first := harness.newProject(t, "api-first")
	second := harness.newProject(t, "api-second")
	harness.deferDown(t, first)
	harness.deferDown(t, second)
	harness.mustRun(t, first, "server", "up", "-d")
	harness.mustRun(t, second, "server", "up", "-d")
	firstStatus := externalStatus(t, harness, first)
	secondStatus := externalStatus(t, harness, second)
	if firstStatus.ProjectID == secondStatus.ProjectID || firstStatus.SocketPath == secondStatus.SocketPath {
		t.Fatalf("projects shared runtime identity: first=%#v second=%#v", firstStatus, secondStatus)
	}
	firstClient := newExternalAPIClient(firstStatus.SocketPath)
	secondClient := newExternalAPIClient(secondStatus.SocketPath)
	attached, humanID := externalOperator(t, firstClient, true)
	unattached, _ := externalOperator(t, firstClient, false)
	_, secondHumanID := externalOperator(t, secondClient, true)
	if humanID == secondHumanID {
		t.Fatal("isolated projects shared the bootstrap human ID")
	}

	code, channelsBody := firstClient.request(t, http.MethodGet, "/v1/channels", "", attached, nil)
	var channels struct {
		Channels []struct {
			ID string `json:"id"`
		} `json:"channels"`
	}
	if code != http.StatusOK || json.Unmarshal(channelsBody, &channels) != nil || len(channels.Channels) != 1 {
		t.Fatalf("list channels status=%d body=%s", code, channelsBody)
	}
	messageBody := fmt.Sprintf(`{"channel_id":"%s","recipient_member_ids":["%s"],"priority":"normal","content":{"format":"text/plain","text":"black box"}}`, channels.Channels[0].ID, humanID)
	headers := map[string]string{"Idempotency-Key": "external-1"}
	code, body := firstClient.request(t, http.MethodPost, "/v1/messages", messageBody, attached, headers)
	if code != http.StatusCreated {
		t.Fatalf("create message status=%d body=%s", code, body)
	}
	var firstMessage struct {
		Message struct {
			AcceptedSequence int64 `json:"accepted_sequence"`
		} `json:"message"`
	}
	if err := json.Unmarshal(body, &firstMessage); err != nil {
		t.Fatal(err)
	}
	code, backward := firstClient.request(t, http.MethodGet,
		fmt.Sprintf("/v1/messages?at_or_before_sequence=%d&limit=1", firstMessage.Message.AcceptedSequence), "", attached, nil)
	if code != http.StatusOK || !bytes.Contains(backward, []byte("next_at_or_before_sequence")) {
		t.Fatalf("backward history status=%d body=%s", code, backward)
	}
	code, projectBody := firstClient.request(t, http.MethodGet, "/v1/project", "", attached, nil)
	if code != http.StatusOK || !bytes.Contains(projectBody, []byte(firstStatus.ProjectID)) {
		t.Fatalf("project status=%d body=%s", code, projectBody)
	}
	code, replay := firstClient.request(t, http.MethodPost, "/v1/messages", messageBody, attached, headers)
	if code != http.StatusOK || !bytes.Contains(replay, []byte(`"idempotency_replayed":true`)) {
		t.Fatalf("message replay status=%d body=%s", code, replay)
	}
	code, body = firstClient.request(t, http.MethodPost, "/v1/messages", strings.Replace(messageBody, "black box", "changed", 1), attached, headers)
	if code != http.StatusConflict {
		t.Fatalf("conflicting replay status=%d body=%s", code, body)
	}
	code, _ = firstClient.request(t, http.MethodGet, "/v1/members/"+humanID+"/inbox", "", unattached, nil)
	if code != http.StatusForbidden {
		t.Fatalf("unattached operator inbox status=%d", code)
	}
	code, ordinary := firstClient.request(t, http.MethodGet, "/v1/members", "", attached, nil)
	if code != http.StatusOK || bytes.Contains(ordinary, []byte(attached)) || bytes.Contains(ordinary, []byte("subject_value")) {
		t.Fatalf("ordinary response leaked secret/private subject: status=%d body=%s", code, ordinary)
	}

	agentRequest := `{"adapter_id":"fixture.local","adapter_version":"1","subject_namespace":"fixture","subject_value":"continuity","display_name":"Worker"}`
	code, agentOne := firstClient.joinAndBootstrap(t, agentRequest)
	if code != http.StatusCreated {
		t.Fatalf("agent bootstrap status=%d body=%s", code, agentOne)
	}
	var firstAgent struct {
		SessionHandle string `json:"session_handle"`
		Member        struct {
			ID string `json:"id"`
		} `json:"member"`
	}
	if err := json.Unmarshal(agentOne, &firstAgent); err != nil {
		t.Fatal(err)
	}
	code, _ = firstClient.request(t, http.MethodDelete, "/v1/session", "", firstAgent.SessionHandle, nil)
	if code != http.StatusNoContent {
		t.Fatalf("agent close status=%d", code)
	}
	code, agentTwo := firstClient.joinAndBootstrap(t, agentRequest)
	var secondAgent struct {
		SessionHandle string `json:"session_handle"`
		Member        struct {
			ID string `json:"id"`
		} `json:"member"`
	}
	if code != http.StatusCreated || json.Unmarshal(agentTwo, &secondAgent) != nil || secondAgent.Member.ID != firstAgent.Member.ID {
		t.Fatalf("agent continuity status=%d first=%s second=%s body=%s", code, firstAgent.Member.ID, secondAgent.Member.ID, agentTwo)
	}
	distinctAgentRequest := `{"adapter_id":"fixture.local","adapter_version":"1","subject_namespace":"fixture","subject_value":"distinct-agent","display_name":"Reviewer"}`
	code, distinctAgentBody := firstClient.joinAndBootstrap(t, distinctAgentRequest)
	var distinctAgent struct {
		SessionHandle string `json:"session_handle"`
		Member        struct {
			ID string `json:"id"`
		} `json:"member"`
	}
	if code != http.StatusCreated || json.Unmarshal(distinctAgentBody, &distinctAgent) != nil ||
		distinctAgent.Member.ID == "" || distinctAgent.Member.ID == secondAgent.Member.ID {
		t.Fatalf("distinct agent status=%d stable=%s distinct=%s body=%s", code, secondAgent.Member.ID, distinctAgent.Member.ID, distinctAgentBody)
	}
	statusBody := fmt.Sprintf(`{"status":"idle","reason":null,"observed_at":%q,"native_support":{"start":false,"queue":false,"steer":false,"interrupt":false}}`,
		time.Now().UTC().Add(-time.Second).Format(time.RFC3339Nano))
	for _, agent := range []struct {
		name, handle, memberID string
	}{
		{"stable", secondAgent.SessionHandle, secondAgent.Member.ID},
		{"distinct", distinctAgent.SessionHandle, distinctAgent.Member.ID},
	} {
		code, published := firstClient.request(t, http.MethodPut, "/v1/session/agent-status", statusBody, agent.handle, nil)
		if code != http.StatusOK || !bytes.Contains(published, []byte(agent.memberID)) {
			t.Fatalf("%s agent status=%d body=%s", agent.name, code, published)
		}
	}
	agentMessageBody := fmt.Sprintf(`{"channel_id":"%s","recipient_member_ids":["%s"],"priority":"normal","content":{"format":"text/plain","text":"agent-authored durable message"}}`, channels.Channels[0].ID, humanID)
	code, agentMessageResponse := firstClient.request(t, http.MethodPost, "/v1/messages", agentMessageBody,
		secondAgent.SessionHandle, map[string]string{"Idempotency-Key": "external-agent-message"})
	var agentMessage struct {
		Message struct {
			ID string `json:"id"`
		} `json:"message"`
	}
	if code != http.StatusCreated || json.Unmarshal(agentMessageResponse, &agentMessage) != nil || agentMessage.Message.ID == "" {
		t.Fatalf("agent message status=%d body=%s", code, agentMessageResponse)
	}
	code, queriedAgentMessage := firstClient.request(t, http.MethodGet,
		"/v1/messages?sender_member_id="+secondAgent.Member.ID, "", distinctAgent.SessionHandle, nil)
	if code != http.StatusOK || !bytes.Contains(queriedAgentMessage, []byte(agentMessage.Message.ID)) ||
		!bytes.Contains(queriedAgentMessage, []byte("agent-authored durable message")) {
		t.Fatalf("distinct agent query status=%d body=%s", code, queriedAgentMessage)
	}
	code, snapshotBody := firstClient.request(t, http.MethodGet, "/v1/snapshot", "", attached, nil)
	var synchronization struct {
		ThroughSequence int64 `json:"through_sequence"`
	}
	if code != http.StatusOK || json.Unmarshal(snapshotBody, &synchronization) != nil ||
		bytes.Contains(snapshotBody, []byte(attached)) || bytes.Contains(snapshotBody, []byte(secondAgent.SessionHandle)) ||
		bytes.Contains(snapshotBody, []byte("session_id")) || bytes.Contains(snapshotBody, []byte("subject_value")) {
		t.Fatalf("snapshot status=%d body=%s", code, snapshotBody)
	}

	// This connection needs an initial live snapshot; omit the replay cursor.
	streamRequest, err := http.NewRequest(http.MethodGet,
		"http://teamup.local/v1/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	streamRequest.Header.Set("Authorization", "TeamupSession "+attached)
	streamRequest.Header.Set("Accept", "text/event-stream")
	streamResponse, err := firstClient.http.Do(streamRequest)
	if err != nil {
		t.Fatal(err)
	}
	streamReader := bufio.NewReader(streamResponse.Body)
	if event := externalReadSSE(t, streamReader); !strings.Contains(event, "event: live.snapshot") || strings.Contains(event, "session_id") {
		t.Fatalf("initial external SSE=%q", event)
	}
	// A republished observation with the same time is silent; only a newer
	// observation changes the member and emits live.member.
	newerStatusBody := fmt.Sprintf(`{"status":"busy","reason":null,"observed_at":%q,"native_support":{"start":false,"queue":false,"steer":false,"interrupt":false}}`,
		time.Now().UTC().Format(time.RFC3339Nano))
	code, statusBodyResponse := firstClient.request(t, http.MethodPut, "/v1/session/agent-status", newerStatusBody, secondAgent.SessionHandle, nil)
	if code != http.StatusOK {
		t.Fatalf("agent status status=%d body=%s", code, statusBodyResponse)
	}
	if event := externalReadSSE(t, streamReader); !strings.Contains(event, "event: live.member") ||
		!strings.Contains(event, secondAgent.Member.ID) || strings.Contains(event, `"member":`) || strings.Contains(event, "session_id") {
		t.Fatalf("external live member=%q", event)
	}
	streamMessageHeaders := map[string]string{"Idempotency-Key": "external-stream-message"}
	code, _ = firstClient.request(t, http.MethodPost, "/v1/messages", strings.Replace(messageBody, "black box", "stream replay", 1), attached, streamMessageHeaders)
	if code != http.StatusCreated {
		t.Fatalf("stream message status=%d", code)
	}
	if event := externalReadSSE(t, streamReader); !strings.Contains(event, "event: durable.event") ||
		!strings.Contains(event, "message.accepted") || strings.Contains(event, "idempotency") {
		t.Fatalf("external durable event=%q", event)
	}
	streamResponse.Body.Close()

	harness.mustRun(t, first, "server", "down")
	harness.mustRun(t, first, "server", "up", "-d")
	restarted := externalStatus(t, harness, first)
	restartedClient := newExternalAPIClient(restarted.SocketPath)
	code, _ = restartedClient.request(t, http.MethodGet, "/v1/members", "", attached, nil)
	if code != http.StatusUnauthorized {
		t.Fatalf("pre-restart handle status=%d, want 401", code)
	}
	newOperator, _ := externalOperator(t, restartedClient, true)
	code, durableHistory := restartedClient.request(t, http.MethodGet, "/v1/messages", "", newOperator, nil)
	if code != http.StatusOK || !bytes.Contains(durableHistory, []byte("black box")) {
		t.Fatalf("post-restart durable history status=%d body=%s", code, durableHistory)
	}

	onDemand := harness.newProject(t, "api-demand")
	harness.deferDown(t, onDemand)
	ensureOutput := harness.mustRun(t, onDemand, "server", "ensure", "--json")
	var demandStatus externalRuntimeStatus
	if err := json.Unmarshal([]byte(ensureOutput), &demandStatus); err != nil {
		t.Fatal(err)
	}
	demandClient := newExternalAPIClient(demandStatus.SocketPath)
	demandHandle, _ := externalOperator(t, demandClient, true)
	// S1: an attached session is presence, not use. While it stays open and
	// only heartbeats, the server still idles out after the idle timeout.
	passive := map[string]string{"Teamup-Intent": "passive"}
	stopped := false
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if output, err := harness.run(onDemand, nil, "server", "status"); err == nil && statusField(output, "State") == "not_running" {
			stopped = true
			break
		}
		_, _ = demandClient.tryRequest(http.MethodPost, "/v1/session:heartbeat", "", demandHandle, passive)
	}
	if !stopped {
		t.Fatal("an attached, heartbeating session kept an unused server up")
	}
}

func externalReadSSE(t *testing.T, reader *bufio.Reader) string {
	t.Helper()
	var result strings.Builder
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read external SSE: %v; partial=%q", err, result.String())
		}
		result.WriteString(line)
		if line == "\n" {
			return result.String()
		}
	}
}
