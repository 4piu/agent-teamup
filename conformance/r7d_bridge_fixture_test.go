//go:build linux

package conformance

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

type externalBridgeFixture struct {
	t            *testing.T
	harness      *conformanceHarness
	project      string
	pluginID     string
	serviceID    string
	client       *http.Client
	run          *exec.Cmd
	output       bytes.Buffer
	waited       bool
	fenceFile    string
	manifestPath string
	configPath   string
}

type externalWireRequest struct {
	Method  string            `json:"method"`
	Path    string            `json:"path"`
	Body    any               `json:"body,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
}

type externalWireResponse struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	Body    json.RawMessage   `json:"body"`
}

type externalSSEEvent struct {
	ID    string          `json:"id"`
	Event string          `json:"event"`
	Data  json.RawMessage `json:"data"`
}

func startExternalBridgeFixture(t *testing.T, harness *conformanceHarness, project, suffix string, permissions ...string) *externalBridgeFixture {
	t.Helper()
	pluginID := "fixture.bridge-" + suffix
	directory := filepath.Join(harness.root, pluginID)
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	buildBinary(t, "fixture-bridge", filepath.Join(directory, "teamup-fixture-bridge"), ".")
	manifestData, err := os.ReadFile(filepath.Join("fixture-bridge", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest map[string]any
	if err := json.Unmarshal(manifestData, &manifest); err != nil {
		t.Fatal(err)
	}
	manifest["plugin_id"] = pluginID
	requested := []any{"service.publish"}
	for _, permission := range permissions {
		requested = append(requested, permission)
	}
	manifest["requested_permissions"] = requested
	manifestData, err = json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(directory, "manifest.json")
	if err := os.WriteFile(manifestPath, manifestData, 0o600); err != nil {
		t.Fatal(err)
	}
	// Keep the AF_UNIX name outside the longer plugin directory so test names
	// cannot push it over Linux's sockaddr_un path limit.
	controlSocket := filepath.Join(harness.root, "b-"+suffix+".sock")
	configPath := filepath.Join(directory, "config.json")
	fenceFile := filepath.Join(directory, "fence-probe")
	config, err := json.Marshal(map[string]string{"control_socket": controlSocket, "fence_probe_file": fenceFile})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, config, 0o600); err != nil {
		t.Fatal(err)
	}
	harness.installBundle(t, project, manifestPath)
	copyPluginActiveConfig(t, project, pluginID, configPath, "config.json")
	enabled := harness.run(t, project, "plugin", "enable", pluginID, "--json")
	serviceID := serviceIDFromEnablement(t, enabled)
	harness.run(t, project, "plugin", "stop", pluginID, "--json")
	run := exec.Command(harness.executableFor(project), "plugin", "run", pluginID, "--json")
	run.Dir, run.Env = project, harness.env
	fixture := &externalBridgeFixture{t: t, harness: harness, project: project, pluginID: pluginID, serviceID: serviceID,
		run: run, fenceFile: fenceFile, manifestPath: manifestPath, configPath: configPath}
	run.Stdout, run.Stderr = &fixture.output, &fixture.output
	if err := run.Start(); err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", controlSocket)
	}}
	fixture.client = &http.Client{Transport: transport, Timeout: 7 * time.Second}
	deadline := time.Now().Add(7 * time.Second)
	for time.Now().Before(deadline) {
		request, _ := http.NewRequest(http.MethodGet, "http://fixture.local/control/bootstrap", nil)
		response, requestErr := fixture.client.Do(request)
		if requestErr == nil {
			response.Body.Close()
			if response.StatusCode == http.StatusOK {
				t.Cleanup(func() { fixture.stop() })
				return fixture
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = run.Process.Kill()
	_ = run.Wait()
	t.Fatalf("bridge fixture %s did not start: %s", pluginID, fixture.output.String())
	return nil
}

func (fixture *externalBridgeFixture) stop() {
	if fixture.waited || fixture.run.Process == nil {
		return
	}
	_, _ = fixture.harness.runResult(fixture.project, "plugin", "stop", fixture.pluginID, "--json")
	done := make(chan error, 1)
	go func() { done <- fixture.run.Wait() }()
	select {
	case <-done:
		fixture.waited = true
	case <-time.After(3 * time.Second):
		_ = fixture.run.Process.Kill()
		<-done
		fixture.waited = true
	}
	fixture.client.CloseIdleConnections()
}

func (fixture *externalBridgeFixture) control(path string, input any, target any) int {
	fixture.t.Helper()
	data, err := json.Marshal(input)
	if err != nil {
		fixture.t.Fatal(err)
	}
	request, err := http.NewRequest(http.MethodPost, "http://fixture.local"+path, bytes.NewReader(data))
	if err != nil {
		fixture.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := fixture.client.Do(request)
	if err != nil {
		fixture.t.Fatalf("bridge fixture request: %v; output=%s", err, fixture.output.String())
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	if err != nil {
		fixture.t.Fatal(err)
	}
	if target != nil && len(bytes.TrimSpace(body)) != 0 {
		decoder := json.NewDecoder(bytes.NewReader(body))
		decoder.UseNumber()
		if err := decoder.Decode(target); err != nil {
			fixture.t.Fatalf("decode fixture response: %v; body=%s", err, body)
		}
	}
	return response.StatusCode
}

func (fixture *externalBridgeFixture) request(input externalWireRequest) externalWireResponse {
	fixture.t.Helper()
	var response externalWireResponse
	if status := fixture.control("/control/request", input, &response); status != http.StatusOK {
		fixture.t.Fatalf("control request status=%d", status)
	}
	return response
}

func bridgeMessageBody(channelID string, recipients []string, text string, allowOffline bool) map[string]any {
	body := map[string]any{
		"channel_id": channelID, "recipient_member_ids": recipients, "importance": "normal",
		"content":        map[string]any{"format": "text/plain", "text": text},
		"external_actor": map[string]any{"external_system": "fixture.remote", "external_actor_ref": "owner-1"},
	}
	if allowOffline {
		body["offline_agent_behavior"] = "inbox_only"
	}
	return body
}

func decodeExternalObject(t *testing.T, data []byte) map[string]any {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value map[string]any
	if err := decoder.Decode(&value); err != nil {
		t.Fatalf("decode public fixture object: %v; data=%s", err, data)
	}
	return value
}

func TestR7DExternalBridgePublicContract(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping external bridge fixture")
	}
	harness := newConformanceHarness(t)
	project := harness.project(t, "bridge-contract")
	harness.run(t, project, "server", "up", "-d")
	api := harness.api(t, project)
	operator := api.operator()
	status, memberPage := api.request(http.MethodGet, "/v1/members", nil, operator)
	members, _ := memberPage["members"].([]any)
	if status != http.StatusOK || len(members) != 1 {
		t.Fatalf("initial members status=%d response=%#v", status, memberPage)
	}
	human, _ := members[0].(map[string]any)
	humanID, _ := human["id"].(string)
	status, channelPage := api.request(http.MethodGet, "/v1/channels", nil, operator)
	channels, _ := channelPage["channels"].([]any)
	if status != http.StatusOK || len(channels) != 1 {
		t.Fatalf("initial channels status=%d response=%#v", status, channelPage)
	}
	channelID, _ := channels[0].(map[string]any)["id"].(string)

	all := startExternalBridgeFixture(t, harness, project, "all", "room.read", "events.read", "bridge.messages")
	waitServiceAvailability(t, api, operator, all.serviceID, "ready")

	t.Run("exact permission separation", func(t *testing.T) {
		room := startExternalBridgeFixture(t, harness, project, "room", "room.read")
		events := startExternalBridgeFixture(t, harness, project, "events", "events.read")
		bridge := startExternalBridgeFixture(t, harness, project, "messages", "bridge.messages")
		none := startExternalBridgeFixture(t, harness, project, "none")
		for _, fixture := range []*externalBridgeFixture{room, events, bridge, none} {
			waitServiceAvailability(t, api, operator, fixture.serviceID, "ready")
		}

		if got := room.request(externalWireRequest{Method: http.MethodGet, Path: "/v1/snapshot"}).Status; got != http.StatusOK {
			t.Fatalf("room.read snapshot status=%d", got)
		}
		bridgeInput := externalWireRequest{Method: http.MethodPost, Path: "/v1/bridge/messages",
			Headers: map[string]string{"Idempotency-Key": "permission-probe"}, Body: bridgeMessageBody(channelID, []string{humanID}, "permission", false)}
		if got := room.request(bridgeInput).Status; got != http.StatusForbidden {
			t.Fatalf("room.read implied bridge.messages: %d", got)
		}
		if got := bridge.request(externalWireRequest{Method: http.MethodGet, Path: "/v1/snapshot"}).Status; got != http.StatusForbidden {
			t.Fatalf("bridge.messages implied room.read: %d", got)
		}
		bridgeCreated := bridge.request(bridgeInput)
		if bridgeCreated.Status != http.StatusCreated {
			t.Fatalf("bridge.messages create status=%d", bridgeCreated.Status)
		}
		allCreated := all.request(bridgeInput)
		if allCreated.Status != http.StatusCreated {
			t.Fatalf("service-scoped same key status=%d", allCreated.Status)
		}
		bridgeMessage := decodeExternalObject(t, bridgeCreated.Body)["message"].(map[string]any)
		allMessage := decodeExternalObject(t, allCreated.Body)["message"].(map[string]any)
		if bridgeMessage["id"] == allMessage["id"] {
			t.Fatalf("distinct services shared an idempotency result: %#v", bridgeMessage)
		}
		if got := none.request(externalWireRequest{Method: http.MethodGet, Path: "/v1/snapshot"}).Status; got != http.StatusForbidden {
			t.Fatalf("service.publish implied room.read: %d", got)
		}
		for _, fixture := range []*externalBridgeFixture{room, bridge, none} {
			response := fixture.request(externalWireRequest{Method: http.MethodGet, Path: "/v1/events?after_sequence=0",
				Headers: map[string]string{"Accept": "text/event-stream"}})
			if response.Status != http.StatusForbidden {
				t.Fatalf("%s reached event stream without events.read: %d", fixture.pluginID, response.Status)
			}
		}
		var stream map[string]any
		if controlStatus := events.control("/control/sse", map[string]any{"path": "/v1/events?after_sequence=0", "count": 1}, &stream); controlStatus != http.StatusOK {
			t.Fatalf("events.read SSE control status=%d response=%#v", controlStatus, stream)
		}
		if got := events.request(externalWireRequest{Method: http.MethodGet, Path: "/v1/snapshot"}).Status; got != http.StatusForbidden {
			t.Fatalf("events.read implied room.read: %d", got)
		}
		if got := events.request(bridgeInput).Status; got != http.StatusForbidden {
			t.Fatalf("events.read implied bridge.messages: %d", got)
		}
	})

	t.Run("route matrix and attributed admission", func(t *testing.T) {
		for _, path := range []string{
			"/v1/project", "/v1/snapshot", "/v1/members", "/v1/members/" + humanID,
			"/v1/channels", "/v1/channels/" + channelID, "/v1/channels/" + channelID + "/cohort",
			"/v1/channels/" + channelID + "/instructions", "/v1/messages", "/v1/deliveries",
		} {
			got := all.request(externalWireRequest{Method: http.MethodGet, Path: path}).Status
			if got != http.StatusOK && !(strings.HasSuffix(path, "/instructions") && got == http.StatusNotFound) {
				t.Fatalf("room.read GET %s status=%d", path, got)
			}
		}
		for _, request := range []externalWireRequest{
			{Method: http.MethodPost, Path: "/v1/messages", Body: map[string]any{}},
			{Method: http.MethodPatch, Path: "/v1/members/" + humanID, Body: map[string]any{}},
			{Method: http.MethodPost, Path: "/v1/members/" + humanID + ":dismiss"},
			{Method: http.MethodPost, Path: "/v1/members/" + humanID + ":restore"},
			{Method: http.MethodPost, Path: "/v1/members/" + humanID + ":detach-current-session", Body: map[string]any{}},
			{Method: http.MethodPut, Path: "/v1/members/" + humanID + "/profile", Body: map[string]any{}},
			{Method: http.MethodGet, Path: "/v1/members/" + humanID + "/inbox"},
			{Method: http.MethodGet, Path: "/v1/members/" + humanID + "/inbox-cursor"},
			{Method: http.MethodPut, Path: "/v1/members/" + humanID + "/inbox-cursor", Body: map[string]any{}},
			{Method: http.MethodPost, Path: "/v1/channels", Body: map[string]any{}},
			{Method: http.MethodPatch, Path: "/v1/channels/" + channelID, Body: map[string]any{}},
			{Method: http.MethodPost, Path: "/v1/channels/" + channelID + ":archive", Body: map[string]any{}},
			{Method: http.MethodPut, Path: "/v1/channels/" + channelID + "/cohort", Body: map[string]any{}},
			{Method: http.MethodPut, Path: "/v1/channels/" + channelID + "/instructions", Body: map[string]any{}},
			{Method: http.MethodPost, Path: "/v1/messages/msg_00000000000000000000000000/deliveries", Body: map[string]any{}},
			{Method: http.MethodPost, Path: "/v1/deliveries/del_00000000000000000000000000:start", Body: map[string]any{}},
			{Method: http.MethodPost, Path: "/v1/deliveries/del_00000000000000000000000000:finish", Body: map[string]any{}},
			{Method: http.MethodGet, Path: "/v1/plugins"},
			{Method: http.MethodGet, Path: "/v1/services"},
			{Method: http.MethodGet, Path: "/v1/service-commands"},
			{Method: http.MethodPost, Path: "/v1/service-commands:claim"},
			{Method: http.MethodPost, Path: "/v1/session:heartbeat"},
			{Method: http.MethodDelete, Path: "/v1/session"},
		} {
			got := all.request(request).Status
			if got != http.StatusUnauthorized && got != http.StatusForbidden {
				t.Fatalf("service reached %s %s: %d", request.Method, request.Path, got)
			}
		}

		input := externalWireRequest{Method: http.MethodPost, Path: "/v1/bridge/messages",
			Headers: map[string]string{"Idempotency-Key": "concurrent-owner-1"},
			Body:    bridgeMessageBody(channelID, []string{humanID}, "concurrent remote", false)}
		var concurrent struct {
			Responses []externalWireResponse `json:"responses"`
		}
		if got := all.control("/control/concurrent", map[string]any{"request": input, "count": 6}, &concurrent); got != http.StatusOK {
			t.Fatalf("concurrent control status=%d", got)
		}
		messageIDs := map[string]bool{}
		created, replayed := 0, 0
		var admitted map[string]any
		for _, response := range concurrent.Responses {
			body := decodeExternalObject(t, response.Body)
			message, _ := body["message"].(map[string]any)
			messageIDs[message["id"].(string)] = true
			if response.Status == http.StatusCreated {
				created++
				admitted = body
			} else if response.Status == http.StatusOK {
				replayed++
			}
		}
		if created != 1 || replayed != 5 || len(messageIDs) != 1 {
			t.Fatalf("concurrent idempotency created=%d replayed=%d IDs=%v", created, replayed, messageIDs)
		}
		message := admitted["message"].(map[string]any)
		messageID := message["id"].(string)
		source := message["source"].(map[string]any)
		if message["sender_member_id"] != humanID || source["service_id"] != all.serviceID ||
			source["plugin_id"] != all.pluginID || source["external_system"] != "fixture.remote" ||
			source["external_actor_ref"] != "owner-1" || len(admitted["initial_deliveries"].([]any)) != 0 {
			t.Fatalf("attributed offline-human admission=%#v", admitted)
		}
		if got := all.request(externalWireRequest{Method: http.MethodGet, Path: "/v1/messages/" + messageID}).Status; got != http.StatusOK {
			t.Fatalf("bridge message read status=%d", got)
		}

		lostInput := externalWireRequest{Method: http.MethodPost, Path: "/v1/bridge/messages",
			Headers: map[string]string{"Idempotency-Key": "lost-owner-1"},
			Body:    bridgeMessageBody(channelID, []string{humanID}, "lost response", false)}
		var lost struct {
			FirstStatus int                  `json:"first_status"`
			Replay      externalWireResponse `json:"replay"`
		}
		if got := all.control("/control/lost-response-replay", lostInput, &lost); got != http.StatusOK {
			t.Fatalf("lost-response control status=%d", got)
		}
		replayBody := decodeExternalObject(t, lost.Replay.Body)
		if lost.FirstStatus != http.StatusCreated || lost.Replay.Status != http.StatusOK || replayBody["idempotency_replayed"] != true {
			t.Fatalf("lost-response replay=%#v body=%#v", lost, replayBody)
		}

		acceptedNumber, ok := message["accepted_sequence"].(json.Number)
		acceptedSequence, parseErr := acceptedNumber.Int64()
		if !ok || parseErr != nil || acceptedSequence < 1 {
			t.Fatalf("invalid accepted sequence: %#v", message["accepted_sequence"])
		}
		var stream struct {
			Events  []externalSSEEvent `json:"events"`
			Headers map[string]string  `json:"headers"`
		}
		if got := all.control("/control/sse", map[string]any{"path": "/v1/events?after_sequence=" + strconv.FormatInt(acceptedSequence-1, 10), "count": 2}, &stream); got != http.StatusOK {
			t.Fatalf("SSE control status=%d", got)
		}
		if len(stream.Events) != 2 || stream.Events[0].Event != "live.snapshot" || stream.Events[0].ID != "" ||
			stream.Events[1].Event != "durable.event" || stream.Events[1].ID != strconv.FormatInt(acceptedSequence, 10) {
			t.Fatalf("ordered SSE events=%#v", stream.Events)
		}
		var durable map[string]any
		if err := json.Unmarshal(stream.Events[1].Data, &durable); err != nil {
			t.Fatal(err)
		}
		if durable["event_type"] != "message.accepted" || durable["actor_role"] != "service" ||
			durable["actor_service_id"] != all.serviceID || durable["represented_member_id"] != humanID ||
			durable["resource_id"] != messageID {
			t.Fatalf("bridge durable attribution=%#v", durable)
		}
		if _, present := stream.Headers["Teamup-Session-Expires-At"]; present {
			t.Fatalf("SSE advertised a renewing expiry header: %#v", stream.Headers)
		}
	})

	t.Run("ordinary source null and offline agent behavior", func(t *testing.T) {
		status, attached := api.request(http.MethodPost, "/v1/sessions/agent", map[string]any{
			"adapter_id": "fixture.local", "adapter_version": "1", "subject_namespace": "fixture",
			"subject_value": "bridge-offline", "display_name": "Offline worker",
		}, "")
		if status != http.StatusCreated {
			t.Fatalf("agent bootstrap status=%d response=%#v", status, attached)
		}
		agentHandle, _ := attached["session_handle"].(string)
		agent, _ := attached["member"].(map[string]any)
		agentID, _ := agent["id"].(string)
		status, ordinary := api.requestHeaders(http.MethodPost, "/v1/messages", map[string]any{
			"channel_id": channelID, "recipient_member_ids": []string{humanID}, "importance": "normal",
			"content": map[string]any{"format": "text/plain", "text": "ordinary agent message"},
		}, agentHandle, map[string]string{"Idempotency-Key": "ordinary-source-null"})
		ordinaryMessage, _ := ordinary["message"].(map[string]any)
		ordinarySource, sourcePresent := ordinaryMessage["source"]
		if status != http.StatusCreated || !sourcePresent || ordinarySource != nil {
			t.Fatalf("ordinary message source status=%d response=%#v", status, ordinary)
		}
		ordinaryID, _ := ordinaryMessage["id"].(string)
		shown := all.request(externalWireRequest{Method: http.MethodGet, Path: "/v1/messages/" + ordinaryID})
		shownMessage := decodeExternalObject(t, shown.Body)
		shownSource, shownPresent := shownMessage["source"]
		if shown.Status != http.StatusOK || !shownPresent || shownSource != nil {
			t.Fatalf("ordinary message get source status=%d response=%#v", shown.Status, shownMessage)
		}
		listed := all.request(externalWireRequest{Method: http.MethodGet, Path: "/v1/messages?sender_member_id=" + agentID})
		listedPage := decodeExternalObject(t, listed.Body)
		listedMessages, _ := listedPage["messages"].([]any)
		listedOrdinary := map[string]any(nil)
		for _, item := range listedMessages {
			candidate, _ := item.(map[string]any)
			if candidate["id"] == ordinaryID {
				listedOrdinary = candidate
				break
			}
		}
		listedSource, listedPresent := listedOrdinary["source"]
		if listed.Status != http.StatusOK || listedOrdinary == nil || !listedPresent || listedSource != nil {
			t.Fatalf("ordinary message list source status=%d response=%#v", listed.Status, listedPage)
		}
		evidence := time.Now().UTC().Add(-time.Second).Format(time.RFC3339Nano)
		status, published := api.request(http.MethodPut, "/v1/session/agent-status", map[string]any{
			"methods": []any{map[string]any{
				"method_id": "fixture/queue", "contract_version": 1, "display_label": "Fixture queue",
				"arguments_schema":        map[string]any{"type": "object", "additionalProperties": true},
				"maximum_arguments_bytes": 1024, "success_boundary": "Fixture accepts the delivery.",
			}},
			"availability": map[string]any{"state": "available", "evidence_at": evidence}, "work_state": "idle",
		}, agentHandle)
		if status != http.StatusOK {
			t.Fatalf("agent status publish=%d response=%#v", status, published)
		}
		deliveryBody := bridgeMessageBody(channelID, []string{agentID}, "deliver online", false)
		deliveryBody["agent_delivery"] = map[string]any{
			"method_id": "fixture/queue", "contract_version": 1, "arguments": map[string]any{"value": "bridge"},
		}
		delivered := all.request(externalWireRequest{Method: http.MethodPost, Path: "/v1/bridge/messages",
			Headers: map[string]string{"Idempotency-Key": "online-delivery"}, Body: deliveryBody})
		deliveredBody := decodeExternalObject(t, delivered.Body)
		initial, _ := deliveredBody["initial_deliveries"].([]any)
		if delivered.Status != http.StatusCreated || len(initial) != 1 {
			t.Fatalf("online delivery admission status=%d response=%#v", delivered.Status, deliveredBody)
		}
		deliveryID, _ := initial[0].(map[string]any)["id"].(string)
		if got := all.request(externalWireRequest{Method: http.MethodGet, Path: "/v1/deliveries/" + deliveryID}).Status; got != http.StatusOK {
			t.Fatalf("room.read delivery status=%d", got)
		}
		status, _ = api.request(http.MethodDelete, "/v1/session", nil, agentHandle)
		if status != http.StatusNoContent {
			t.Fatalf("close agent status=%d", status)
		}

		reject := all.request(externalWireRequest{Method: http.MethodPost, Path: "/v1/bridge/messages",
			Headers: map[string]string{"Idempotency-Key": "offline-reject"},
			Body:    bridgeMessageBody(channelID, []string{agentID}, "reject offline", false)})
		if reject.Status != http.StatusConflict {
			t.Fatalf("offline agent default status=%d body=%s", reject.Status, reject.Body)
		}
		inboxOnly := all.request(externalWireRequest{Method: http.MethodPost, Path: "/v1/bridge/messages",
			Headers: map[string]string{"Idempotency-Key": "offline-inbox"},
			Body:    bridgeMessageBody(channelID, []string{agentID}, "queue offline", true)})
		var admitted map[string]any
		if err := json.Unmarshal(inboxOnly.Body, &admitted); err != nil {
			t.Fatal(err)
		}
		if inboxOnly.Status != http.StatusCreated || len(admitted["initial_deliveries"].([]any)) != 0 {
			t.Fatalf("offline inbox admission status=%d response=%#v", inboxOnly.Status, admitted)
		}
	})
}

func TestR7DExternalBridgeGenerationFencing(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping external bridge fixture")
	}
	harness := newConformanceHarness(t)
	project := harness.project(t, "bridge-fencing")
	harness.run(t, project, "server", "up", "-d")
	api := harness.api(t, project)
	operator := api.operator()
	fixture := startExternalBridgeFixture(t, harness, project, "fence", "room.read", "events.read", "bridge.messages")
	waitServiceAvailability(t, api, operator, fixture.serviceID, "ready")

	// Restart fences the old generation before its signal cleanup probe and
	// launches a fresh process with a fresh inherited credential.
	harness.run(t, project, "plugin", "restart", fixture.pluginID, "--json")
	doneOld := make(chan error, 1)
	go func() { doneOld <- fixture.run.Wait() }()
	select {
	case err := <-doneOld:
		fixture.waited = true
		if err != nil {
			t.Fatalf("restarted old fixture: %v output=%s", err, fixture.output.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("old fixture generation did not exit: %s", fixture.output.String())
	}
	data, err := os.ReadFile(fixture.fenceFile)
	if err != nil || string(data) != "401\n" {
		t.Fatalf("stale generation fence probe data=%q err=%v", data, err)
	}
	if err := os.Remove(fixture.fenceFile); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(filepath.Join(harness.root, "b-fence.sock")); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	waitServiceAvailability(t, api, operator, fixture.serviceID, "ready")
	harness.run(t, project, "plugin", "disable", fixture.pluginID, "--json")
	data, err = os.ReadFile(fixture.fenceFile)
	if err != nil || string(data) != "401\n" {
		t.Fatalf("disabled generation fence probe data=%q err=%v", data, err)
	}
}

func TestR7DExternalBridgeSSEDoesNotRenewLeaseOrPresence(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping external bridge fixture")
	}
	harness := newConformanceHarness(t)
	// These guarded values are scoped to this project-server process only.
	harness.env = append(harness.env,
		"TEAMUP_TEST_SERVICE_LEASE=900ms",
		"TEAMUP_TEST_SERVICE_HEARTBEAT=150ms",
		"TEAMUP_TEST_SERVICE_REAP=50ms",
	)
	project := harness.project(t, "bridge-sse-expiry")
	harness.run(t, project, "server", "up", "-d")
	api := harness.api(t, project)
	operator := api.operator()
	status, members := api.request(http.MethodGet, "/v1/members", nil, operator)
	values, _ := members["members"].([]any)
	if status != http.StatusOK || len(values) != 1 {
		t.Fatalf("members status=%d response=%#v", status, members)
	}
	human := values[0].(map[string]any)
	humanID := human["id"].(string)
	if human["online"] != false {
		t.Fatalf("unattached human started online: %#v", human)
	}
	status, channels := api.request(http.MethodGet, "/v1/channels", nil, operator)
	channelValues, _ := channels["channels"].([]any)
	if status != http.StatusOK || len(channelValues) != 1 {
		t.Fatalf("channels status=%d response=%#v", status, channels)
	}
	channelID := channelValues[0].(map[string]any)["id"].(string)

	fixture := startExternalBridgeFixture(t, harness, project, "expiry", "room.read", "events.read")
	waitServiceAvailability(t, api, operator, fixture.serviceID, "ready")
	snapshotResponse := fixture.request(externalWireRequest{Method: http.MethodGet, Path: "/v1/snapshot"})
	if snapshotResponse.Status != http.StatusOK {
		t.Fatalf("snapshot status=%d", snapshotResponse.Status)
	}
	snapshot := decodeExternalObject(t, snapshotResponse.Body)
	caller := snapshot["caller"].(map[string]any)
	if caller["role"] != "service" || caller["service_id"] != fixture.serviceID {
		t.Fatalf("service snapshot caller=%#v", caller)
	}
	through, err := snapshot["through_sequence"].(json.Number).Int64()
	if err != nil {
		t.Fatal(err)
	}
	var paused map[string]any
	if got := fixture.control("/control/health", map[string]bool{"paused": true}, &paused); got != http.StatusOK {
		t.Fatalf("pause health control status=%d", got)
	}

	type streamResult struct {
		status int
		body   struct {
			Events []externalSSEEvent `json:"events"`
		}
	}
	streamDone := make(chan streamResult, 1)
	go func() {
		var result streamResult
		result.status = fixture.control("/control/sse", map[string]any{
			"path": "/v1/events?after_sequence=" + strconv.FormatInt(through, 10), "count": 0,
		}, &result.body)
		streamDone <- result
	}()
	time.Sleep(100 * time.Millisecond)
	status, attached := api.request(http.MethodPost, "/v1/sessions/agent", map[string]any{
		"adapter_id": "fixture.local", "adapter_version": "1", "subject_namespace": "fixture",
		"subject_value": "sse-writer", "display_name": "SSE writer",
	}, "")
	if status != http.StatusCreated {
		t.Fatalf("agent bootstrap status=%d response=%#v", status, attached)
	}
	agentHandle := attached["session_handle"].(string)
	for index := 0; index < 3; index++ {
		status, response := api.requestHeaders(http.MethodPost, "/v1/messages", map[string]any{
			"channel_id": channelID, "recipient_member_ids": []string{humanID}, "importance": "normal",
			"content": map[string]any{"format": "text/plain", "text": "SSE lease event " + strconv.Itoa(index)},
		}, agentHandle, map[string]string{"Idempotency-Key": "sse-lease-" + strconv.Itoa(index)})
		if status != http.StatusCreated {
			t.Fatalf("event send %d status=%d response=%#v", index, status, response)
		}
		time.Sleep(120 * time.Millisecond)
	}
	select {
	case stream := <-streamDone:
		if stream.status != http.StatusOK {
			t.Fatalf("SSE-until-expiry control status=%d", stream.status)
		}
		if len(stream.body.Events) < 4 || stream.body.Events[0].Event != "live.snapshot" {
			t.Fatalf("SSE expiry events=%#v", stream.body.Events)
		}
		durable := 0
		for _, event := range stream.body.Events {
			if event.Event == "durable.event" {
				durable++
			}
		}
		if durable < 3 {
			t.Fatalf("SSE closed without carrying generated event bytes: %#v", stream.body.Events)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("SSE did not terminate after the service lease expired")
	}
	if got := fixture.request(externalWireRequest{Method: http.MethodGet, Path: "/v1/snapshot"}).Status; got != http.StatusUnauthorized {
		t.Fatalf("expired service read status=%d", got)
	}
	status, member := api.request(http.MethodGet, "/v1/members/"+humanID, nil, operator)
	if status != http.StatusOK || member["online"] != false {
		t.Fatalf("service/SSE created human presence status=%d member=%#v", status, member)
	}
}

func TestR7DBridgePermissionExpansionRequiresReapproval(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping external bridge fixture")
	}
	harness := newConformanceHarness(t)
	project := harness.project(t, "bridge-reapproval")
	harness.run(t, project, "server", "up", "-d")
	api := harness.api(t, project)
	operator := api.operator()
	status, members := api.request(http.MethodGet, "/v1/members", nil, operator)
	memberValues, _ := members["members"].([]any)
	if status != http.StatusOK || len(memberValues) != 1 {
		t.Fatalf("members status=%d response=%#v", status, members)
	}
	humanID := memberValues[0].(map[string]any)["id"].(string)
	status, channels := api.request(http.MethodGet, "/v1/channels", nil, operator)
	channelValues, _ := channels["channels"].([]any)
	if status != http.StatusOK || len(channelValues) != 1 {
		t.Fatalf("channels status=%d response=%#v", status, channels)
	}
	channelID := channelValues[0].(map[string]any)["id"].(string)
	fixture := startExternalBridgeFixture(t, harness, project, "reapproval", "room.read")
	waitServiceAvailability(t, api, operator, fixture.serviceID, "ready")
	input := externalWireRequest{Method: http.MethodPost, Path: "/v1/bridge/messages",
		Headers: map[string]string{"Idempotency-Key": "after-reapproval"},
		Body:    bridgeMessageBody(channelID, []string{humanID}, "approved later", false)}
	if got := fixture.request(input).Status; got != http.StatusForbidden {
		t.Fatalf("unapproved bridge status=%d", got)
	}
	mutateExternalManifest(t, fixture.manifestPath, func(document map[string]any) {
		document["requested_permissions"] = []any{"service.publish", "room.read", "bridge.messages"}
	})
	observed := decodeObject(t, harness.run(t, project, "plugin", "status", fixture.pluginID, "--json"))
	plugin, _ := observed["plugin"].(map[string]any)
	if plugin["state"] != "active" || plugin["service_availability"] != "ready" {
		t.Fatalf("changing the source bundle affected the installed service: %#v", observed)
	}
	// Changing source files cannot grant permission to the installed service.
	if got := fixture.request(input).Status; got != http.StatusForbidden {
		t.Fatalf("unapproved expansion status=%d", got)
	}
	install := exec.Command(harness.manager, "install", filepath.Dir(fixture.manifestPath))
	install.Dir, install.Env = project, harness.env
	if output, err := install.CombinedOutput(); err == nil {
		t.Fatalf("replaced an enabled service: %s", output)
	}
	harness.run(t, project, "plugin", "disable", fixture.pluginID, "--json")
	fixture.stop()
	harness.installBundle(t, project, fixture.manifestPath)
	harness.run(t, project, "plugin", "enable", fixture.pluginID, "--json")
	waitServiceAvailability(t, api, operator, fixture.serviceID, "ready")
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		response, err := fixture.client.Post("http://fixture.local/control/request", "application/json", bytes.NewReader([]byte(`{"method":"GET","path":"/v1/snapshot"}`)))
		if err == nil {
			response.Body.Close()
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := fixture.request(input).Status; got != http.StatusCreated {
		t.Fatalf("reapproved bridge status=%d", got)
	}
}
