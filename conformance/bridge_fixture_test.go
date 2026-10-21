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

func startExternalBridgeFixture(t *testing.T, harness *conformanceHarness, project, suffix string) *externalBridgeFixture {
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
	fixture := &externalBridgeFixture{t: t, harness: harness, project: project, pluginID: pluginID, serviceID: serviceID,
		fenceFile: fenceFile, manifestPath: manifestPath, configPath: configPath}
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
	t.Fatalf("bridge fixture %s did not start after enable", pluginID)
	return nil
}

func (fixture *externalBridgeFixture) stop() {
	_, _ = fixture.harness.runResult(fixture.project, "plugin", "stop", fixture.pluginID, "--json")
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
		fixture.t.Fatalf("bridge fixture request: %v", err)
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

func bridgeMessageBody(channelID string, recipients []string, text string) map[string]any {
	body := map[string]any{
		"channel_id": channelID, "recipient_member_ids": recipients, "priority": "normal",
		"content":        map[string]any{"format": "text/plain", "text": text},
		"external_actor": map[string]any{"external_system": "fixture.remote", "external_actor_ref": "owner-1"},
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

	all := startExternalBridgeFixture(t, harness, project, "all")
	waitServiceAvailability(t, api, operator, all.serviceID, "ready")

	t.Run("publishing fixture creates updates tombstones and rolls generation", func(t *testing.T) {
		publish := func(revision int, tombstone bool) map[string]any {
			response := all.request(externalWireRequest{Method: http.MethodPost, Path: "/v1/services/" + all.serviceID + "/changes",
				Body: map[string]any{"changes": []map[string]any{{"resource_type": "fixture_item", "resource_id": "item_alpha", "revision": revision, "tombstone": tombstone}}}})
			body := decodeExternalObject(t, response.Body)
			results, _ := body["results"].([]any)
			if response.Status != http.StatusOK || len(results) != 1 || results[0].(map[string]any)["status"] != "applied" {
				t.Fatalf("publish revision=%d tombstone=%t status=%d body=%#v", revision, tombstone, response.Status, body)
			}
			accepted, err := body["accepted_through_sequence"].(json.Number).Int64()
			if err != nil || accepted < 1 {
				t.Fatalf("accepted sequence=%#v err=%v", body["accepted_through_sequence"], err)
			}
			var stream struct {
				Events []externalSSEEvent `json:"events"`
			}
			if got := all.control("/control/sse", map[string]any{"path": "/v1/events?after_sequence=" + strconv.FormatInt(accepted-1, 10), "count": 2}, &stream); got != http.StatusOK {
				t.Fatalf("read published event status=%d", got)
			}
			if len(stream.Events) != 2 || stream.Events[0].Event != "live.snapshot" || stream.Events[1].Event != "durable.event" || stream.Events[1].ID != strconv.FormatInt(accepted, 10) {
				t.Fatalf("published stream=%#v", stream.Events)
			}
			event := decodeExternalObject(t, stream.Events[1].Data)
			if event["event_type"] != "service.resource.updated" || event["actor_role"] != "service" || event["actor_service_id"] != all.serviceID ||
				event["resource_type"] != "fixture_item" || event["resource_id"] != "item_alpha" || event["resource_revision"] != json.Number(strconv.Itoa(revision)) || event["tombstone"] != tombstone {
				t.Fatalf("published event=%#v", event)
			}
			return event
		}

		created := publish(1, false)
		updated := publish(2, false)
		tombstoned := publish(3, true)
		if created["service_generation"] != updated["service_generation"] || updated["service_generation"] != tombstoned["service_generation"] {
			t.Fatalf("generation changed without restart: create=%#v update=%#v tombstone=%#v", created, updated, tombstoned)
		}
		firstGeneration, err := created["service_generation"].(json.Number).Int64()
		if err != nil || firstGeneration < 1 {
			t.Fatalf("first generation=%#v err=%v", created["service_generation"], err)
		}

		harness.run(t, project, "plugin", "restart", all.pluginID, "--json")
		waitServiceAvailability(t, api, operator, all.serviceID, "ready")
		rolled := publish(1, false)
		rolledGeneration, err := rolled["service_generation"].(json.Number).Int64()
		if err != nil || rolledGeneration <= firstGeneration {
			t.Fatalf("rolled generation=%#v first=%d err=%v", rolled["service_generation"], firstGeneration, err)
		}
	})

	t.Run("enabled services share room APIs but retain distinct identities", func(t *testing.T) {
		other := startExternalBridgeFixture(t, harness, project, "other")
		waitServiceAvailability(t, api, operator, other.serviceID, "ready")
		if got := other.request(externalWireRequest{Method: http.MethodGet, Path: "/v1/snapshot"}).Status; got != http.StatusOK {
			t.Fatalf("enabled service snapshot status=%d", got)
		}
		input := externalWireRequest{Method: http.MethodPost, Path: "/v1/bridge/messages",
			Headers: map[string]string{"Idempotency-Key": "shared-key"}, Body: bridgeMessageBody(channelID, []string{humanID}, "shared authority")}
		first := other.request(input)
		second := all.request(input)
		if first.Status != http.StatusCreated || second.Status != http.StatusCreated {
			t.Fatalf("service-scoped admission statuses=%d,%d", first.Status, second.Status)
		}
		firstMessage := decodeExternalObject(t, first.Body)["message"].(map[string]any)
		secondMessage := decodeExternalObject(t, second.Body)["message"].(map[string]any)
		if firstMessage["id"] == secondMessage["id"] {
			t.Fatal("distinct services shared an idempotency result")
		}
	})

	t.Run("route matrix and attributed admission", func(t *testing.T) {
		for _, path := range []string{
			"/v1/project", "/v1/snapshot", "/v1/members", "/v1/members/" + humanID,
			"/v1/channels", "/v1/channels/" + channelID, "/v1/channels/" + channelID + "/cohort",
			"/v1/channels/" + channelID + "/instructions", "/v1/messages",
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
			{Method: http.MethodGet, Path: "/v1/members/" + humanID + "/inbox/summary"},
			{Method: http.MethodPost, Path: "/v1/members/" + humanID + "/inbox:acknowledge", Body: map[string]any{"ids": []string{"msg_00000000000000000000000000"}}},
			{Method: http.MethodGet, Path: "/v1/members/" + humanID + "/notices/ntc_00000000000000000000000000"},
			{Method: http.MethodPost, Path: "/v1/channels", Body: map[string]any{}},
			{Method: http.MethodPatch, Path: "/v1/channels/" + channelID, Body: map[string]any{}},
			{Method: http.MethodPost, Path: "/v1/channels/" + channelID + ":archive", Body: map[string]any{}},
			{Method: http.MethodPut, Path: "/v1/channels/" + channelID + "/cohort", Body: map[string]any{}},
			{Method: http.MethodPut, Path: "/v1/channels/" + channelID + "/instructions", Body: map[string]any{}},
			{Method: http.MethodGet, Path: "/v1/plugins"},
			{Method: http.MethodGet, Path: "/v1/services"},
			{Method: http.MethodGet, Path: "/v1/service-commands"},
			{Method: http.MethodPost, Path: "/v1/session:heartbeat"},
			{Method: http.MethodDelete, Path: "/v1/session"},
		} {
			got := all.request(request).Status
			if got != http.StatusUnauthorized && got != http.StatusForbidden {
				t.Fatalf("service reached %s %s: %d", request.Method, request.Path, got)
			}
		}
		if got := all.request(externalWireRequest{Method: http.MethodPost, Path: "/v1/service-commands:claim"}).Status; got != http.StatusNoContent {
			t.Fatalf("service claim on empty queue status=%d", got)
		}

		input := externalWireRequest{Method: http.MethodPost, Path: "/v1/bridge/messages",
			Headers: map[string]string{"Idempotency-Key": "concurrent-owner-1"},
			Body:    bridgeMessageBody(channelID, []string{humanID}, "concurrent remote")}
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
		admittedMessage(t, admitted, humanID)
		messageID := message["id"].(string)
		source := message["source"].(map[string]any)
		if message["sender_member_id"] != humanID || source["service_id"] != all.serviceID ||
			source["plugin_id"] != all.pluginID || source["external_system"] != "fixture.remote" ||
			source["external_actor_ref"] != "owner-1" {
			t.Fatalf("attributed offline-human admission=%#v", admitted)
		}
		if got := all.request(externalWireRequest{Method: http.MethodGet, Path: "/v1/messages/" + messageID}).Status; got != http.StatusOK {
			t.Fatalf("bridge message read status=%d", got)
		}

		lostInput := externalWireRequest{Method: http.MethodPost, Path: "/v1/bridge/messages",
			Headers: map[string]string{"Idempotency-Key": "lost-owner-1"},
			Body:    bridgeMessageBody(channelID, []string{humanID}, "lost response")}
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
		status, attached := api.joinAndBootstrap(map[string]any{
			"adapter_id": "fixture.local", "adapter_version": "1", "subject_namespace": "fixture",
			"subject_value": "bridge-offline", "display_name": "Offline worker",
		})
		if status != http.StatusCreated {
			t.Fatalf("agent bootstrap status=%d response=%#v", status, attached)
		}
		agentHandle, _ := attached["session_handle"].(string)
		agent, _ := attached["member"].(map[string]any)
		agentID, _ := agent["id"].(string)
		status, ordinary := api.requestHeaders(http.MethodPost, "/v1/messages", map[string]any{
			"channel_id": channelID, "recipient_member_ids": []string{humanID}, "priority": "normal",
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
			"native_support": map[string]any{"start": false, "queue": true, "steer": false, "interrupt": false},
			"status":         "idle", "reason": nil, "observed_at": evidence,
		}, agentHandle)
		if status != http.StatusOK {
			t.Fatalf("agent status publish=%d response=%#v", status, published)
		}
		deliveryBody := bridgeMessageBody(channelID, []string{agentID}, "deliver online")
		delivered := all.request(externalWireRequest{Method: http.MethodPost, Path: "/v1/bridge/messages",
			Headers: map[string]string{"Idempotency-Key": "online-delivery"}, Body: deliveryBody})
		deliveredBody := decodeExternalObject(t, delivered.Body)
		if delivered.Status != http.StatusCreated {
			t.Fatalf("online delivery admission status=%d response=%#v", delivered.Status, deliveredBody)
		}
		onlineMessage := admittedMessage(t, deliveredBody, agentID)
		if got := all.request(externalWireRequest{Method: http.MethodGet, Path: "/v1/messages/" + onlineMessage["id"].(string)}).Status; got != http.StatusOK {
			t.Fatalf("room.read message status=%d", got)
		}
		status, _ = api.request(http.MethodDelete, "/v1/session", nil, agentHandle)
		if status != http.StatusNoContent {
			t.Fatalf("close agent status=%d", status)
		}

		queued := all.request(externalWireRequest{Method: http.MethodPost, Path: "/v1/bridge/messages",
			Headers: map[string]string{"Idempotency-Key": "offline-inbox"},
			Body:    bridgeMessageBody(channelID, []string{agentID}, "queue offline")})
		var admitted map[string]any
		if err := json.Unmarshal(queued.Body, &admitted); err != nil {
			t.Fatal(err)
		}
		if queued.Status != http.StatusCreated {
			t.Fatalf("offline queue admission status=%d response=%#v", queued.Status, admitted)
		}
		admittedMessage(t, admitted, agentID)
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
	fixture := startExternalBridgeFixture(t, harness, project, "fence")
	waitServiceAvailability(t, api, operator, fixture.serviceID, "ready")

	// Restart fences the old generation before its signal cleanup probe and
	// launches a fresh process with a fresh inherited credential.
	harness.run(t, project, "plugin", "restart", fixture.pluginID, "--json")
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
	if human["presence"] != "offline" {
		t.Fatalf("unattached human started online: %#v", human)
	}
	status, channels := api.request(http.MethodGet, "/v1/channels", nil, operator)
	channelValues, _ := channels["channels"].([]any)
	if status != http.StatusOK || len(channelValues) != 1 {
		t.Fatalf("channels status=%d response=%#v", status, channels)
	}
	channelID := channelValues[0].(map[string]any)["id"].(string)

	fixture := startExternalBridgeFixture(t, harness, project, "expiry")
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
	status, attached := api.joinAndBootstrap(map[string]any{
		"adapter_id": "fixture.local", "adapter_version": "1", "subject_namespace": "fixture",
		"subject_value": "sse-writer", "display_name": "SSE writer",
	})
	if status != http.StatusCreated {
		t.Fatalf("agent bootstrap status=%d response=%#v", status, attached)
	}
	agentHandle := attached["session_handle"].(string)
	for index := 0; index < 3; index++ {
		status, response := api.requestHeaders(http.MethodPost, "/v1/messages", map[string]any{
			"channel_id": channelID, "recipient_member_ids": []string{humanID}, "priority": "normal",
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
	if status != http.StatusOK || member["presence"] != "offline" {
		t.Fatalf("service/SSE created human presence status=%d member=%#v", status, member)
	}
}
