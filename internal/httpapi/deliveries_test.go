package httpapi

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/session"
)

type deliveryAPIFixture struct {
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

func TestDeliveryHTTPFinishRenewsWhileReadyAndUsesNonrenewingAuthDuringDrain(t *testing.T) {
	t.Run("ready finish renews", func(t *testing.T) {
		fixture := newDeliveryAPIFixture(t)
		accepted := admitDeliveryMessage(t, fixture, "http-ready-finish-renew")
		deliveryID := accepted.InitialDeliveries[0].ID
		started := fixture.api.request(http.MethodPost, "/v1/deliveries/"+deliveryID+":start",
			`{"expected_revision":1}`, fixture.agentHandle, nil)
		if started.Code != http.StatusOK {
			t.Fatalf("start status=%d body=%s", started.Code, started.Body.String())
		}
		credential := credentialFromHandle(t, fixture.agentHandle)
		before, err := fixture.api.repo.LookupSession(context.Background(), credential)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
		finished := fixture.api.request(http.MethodPost, "/v1/deliveries/"+deliveryID+":finish",
			`{"expected_revision":2,"outcome":"succeeded","code":"done","summary":"The effect completed."}`,
			fixture.agentHandle, nil)
		if finished.Code != http.StatusOK {
			t.Fatalf("finish status=%d body=%s", finished.Code, finished.Body.String())
		}
		after, err := fixture.api.repo.LookupSession(context.Background(), credential)
		if err != nil {
			t.Fatal(err)
		}
		if !after.ExpiresAt.After(before.ExpiresAt) || !after.LastRenewedAt.After(before.LastRenewedAt) {
			t.Fatalf("ready finish did not renew: before=%#v after=%#v", before, after)
		}
	})

	t.Run("draining finish does not renew", func(t *testing.T) {
		fixture := newDeliveryAPIFixture(t)
		ready := true
		installReadyHandler(t, fixture.api, &ready)
		accepted := admitDeliveryMessage(t, fixture, "http-drain-finish")
		deliveryID := accepted.InitialDeliveries[0].ID
		started := fixture.api.request(http.MethodPost, "/v1/deliveries/"+deliveryID+":start",
			`{"expected_revision":1}`, fixture.agentHandle, nil)
		if started.Code != http.StatusOK {
			t.Fatalf("start status=%d body=%s", started.Code, started.Body.String())
		}
		credential := credentialFromHandle(t, fixture.agentHandle)
		before, err := fixture.api.repo.LookupSession(context.Background(), credential)
		if err != nil {
			t.Fatal(err)
		}
		fixture.api.repo.BeginDrain()
		ready = false
		ordinary := fixture.api.request(http.MethodPost, "/v1/session:heartbeat", "", fixture.agentHandle, nil)
		if ordinary.Code != http.StatusServiceUnavailable || !bytes.Contains(ordinary.Body.Bytes(), []byte(`"server_stopping"`)) {
			t.Fatalf("ordinary drain request status=%d body=%s", ordinary.Code, ordinary.Body.String())
		}
		invalidAction := fixture.api.request(http.MethodPost, "/v1/deliveries/not-a-delivery:finish",
			`{"expected_revision":2,"outcome":"succeeded","code":"done","summary":"No effect."}`,
			fixture.agentHandle, nil)
		if invalidAction.Code != http.StatusServiceUnavailable {
			t.Fatalf("invalid finish used drain privilege: status=%d body=%s", invalidAction.Code, invalidAction.Body.String())
		}
		finished := fixture.api.request(http.MethodPost, "/v1/deliveries/"+deliveryID+":finish",
			`{"expected_revision":2,"outcome":"succeeded","code":"done","summary":"The effect completed during drain."}`,
			fixture.agentHandle, nil)
		if finished.Code != http.StatusOK || !bytes.Contains(finished.Body.Bytes(), []byte(`"state":"succeeded"`)) {
			t.Fatalf("drain finish status=%d body=%s", finished.Code, finished.Body.String())
		}
		after, err := fixture.api.repo.LookupSession(context.Background(), credential)
		if err != nil {
			t.Fatal(err)
		}
		if !after.ExpiresAt.Equal(before.ExpiresAt) || !after.LastRenewedAt.Equal(before.LastRenewedAt) {
			t.Fatalf("drain finish renewed session: before=%#v after=%#v", before, after)
		}
	})
}

func newDeliveryAPIFixture(t *testing.T) deliveryAPIFixture {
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
	agent := api.request(http.MethodPost, "/v1/sessions/agent",
		`{"adapter_id":"fixture.local","adapter_version":"1","subject_namespace":"fixture","subject_value":"delivery-agent","display_name":"Delivery agent"}`,
		"", nil)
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
	status := `{"methods":[{"method_id":"fixture/queue","contract_version":1,"display_label":"Fixture queue","arguments_schema":{"type":"object","required":["value"],"properties":{"value":{"type":"integer"}},"additionalProperties":false},"maximum_arguments_bytes":1024,"success_boundary":"The fixture durably records the request."}],"availability":{"state":"available","evidence_at":"` + evidence + `"},"work_state":"idle"}`
	published := api.request(http.MethodPut, "/v1/session/agent-status", status, bootstrap.SessionHandle, nil)
	if published.Code != http.StatusOK {
		t.Fatalf("publish status=%d body=%s", published.Code, published.Body.String())
	}
	return deliveryAPIFixture{api: api, operator: operator, humanID: humanID,
		agentHandle: bootstrap.SessionHandle, agentMember: bootstrap.Member.ID,
		channelID: channelList.Channels[0].ID}
}

type messageAdmissionDocument struct {
	Message struct {
		ID string `json:"id"`
	} `json:"message"`
	InitialDeliveries []initialDeliveryDocument `json:"initial_deliveries"`
	Replayed          bool                      `json:"idempotency_replayed"`
}

func admitDeliveryMessage(t *testing.T, fixture deliveryAPIFixture, key string) messageAdmissionDocument {
	t.Helper()
	body := `{"channel_id":"` + fixture.channelID + `","recipient_member_ids":["` + fixture.agentMember + `"],"importance":"normal","content":{"format":"text/plain","text":"perform ` + key + `"},"agent_delivery":{"method_id":"fixture/queue","contract_version":1,"arguments":{"value":1}}}`
	response := fixture.api.request(http.MethodPost, "/v1/messages", body, fixture.operator,
		map[string]string{"Idempotency-Key": key})
	if response.Code != http.StatusCreated {
		t.Fatalf("admit delivery status=%d body=%s", response.Code, response.Body.String())
	}
	var document messageAdmissionDocument
	decodeResponse(t, response, &document)
	if len(document.InitialDeliveries) != 1 || document.InitialDeliveries[0].InitialState != "pending" {
		t.Fatalf("admission document = %#v", document)
	}
	return document
}

func TestDeliveryHTTPAdmissionReadStartFinishAndRedaction(t *testing.T) {
	fixture := newDeliveryAPIFixture(t)
	accepted := admitDeliveryMessage(t, fixture, "http-delivery")
	deliveryID := accepted.InitialDeliveries[0].ID

	replayBody := `{"channel_id":"` + fixture.channelID + `","recipient_member_ids":["` + fixture.agentMember + `"],"importance":"normal","content":{"format":"text/plain","text":"perform http-delivery"},"agent_delivery":{"method_id":"fixture/queue","contract_version":1,"arguments":{"value":1}}}`
	replay := fixture.api.request(http.MethodPost, "/v1/messages", replayBody, fixture.operator,
		map[string]string{"Idempotency-Key": "http-delivery"})
	if replay.Code != http.StatusOK || !bytes.Contains(replay.Body.Bytes(), []byte(`"idempotency_replayed":true`)) ||
		!bytes.Contains(replay.Body.Bytes(), []byte(deliveryID)) {
		t.Fatalf("message replay status=%d body=%s", replay.Code, replay.Body.String())
	}

	for _, path := range []string{
		"/v1/deliveries/" + deliveryID,
		"/v1/deliveries?message_id=" + accepted.Message.ID + "&recipient_member_id=" + fixture.agentMember + "&state=pending&after_creation_sequence=0&limit=1",
	} {
		response := fixture.api.request(http.MethodGet, path, "", fixture.operator, nil)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", path, response.Code, response.Body.String())
		}
		for _, forbidden := range []string{fixture.agentHandle, "executing_session", "adapter_id", "arguments_schema", "idempotency_key"} {
			if strings.Contains(response.Body.String(), forbidden) {
				t.Fatalf("GET %s leaked %q: %s", path, forbidden, response.Body.String())
			}
		}
	}

	operatorStart := fixture.api.request(http.MethodPost, "/v1/deliveries/"+deliveryID+":start",
		`{"expected_revision":1}`, fixture.operator, nil)
	if operatorStart.Code != http.StatusForbidden {
		t.Fatalf("operator start status=%d body=%s", operatorStart.Code, operatorStart.Body.String())
	}
	started := fixture.api.request(http.MethodPost, "/v1/deliveries/"+deliveryID+":start",
		`{"expected_revision":1}`, fixture.agentHandle, nil)
	if started.Code != http.StatusOK || !bytes.Contains(started.Body.Bytes(), []byte(`"disposition":"execute"`)) ||
		!bytes.Contains(started.Body.Bytes(), []byte(`"state":"executing"`)) ||
		bytes.Contains(started.Body.Bytes(), []byte(`"state":"succeeded"`)) {
		t.Fatalf("start status=%d body=%s", started.Code, started.Body.String())
	}
	finishedBody := `{"expected_revision":2,"outcome":"succeeded","code":"queued","summary":"The fixture reached its success boundary."}`
	finished := fixture.api.request(http.MethodPost, "/v1/deliveries/"+deliveryID+":finish",
		finishedBody, fixture.agentHandle, nil)
	if finished.Code != http.StatusOK || !bytes.Contains(finished.Body.Bytes(), []byte(`"state":"succeeded"`)) ||
		!bytes.Contains(finished.Body.Bytes(), []byte(`"replayed":false`)) {
		t.Fatalf("finish status=%d body=%s", finished.Code, finished.Body.String())
	}
	replayedFinish := fixture.api.request(http.MethodPost, "/v1/deliveries/"+deliveryID+":finish",
		finishedBody, fixture.agentHandle, nil)
	if replayedFinish.Code != http.StatusOK || !bytes.Contains(replayedFinish.Body.Bytes(), []byte(`"replayed":true`)) {
		t.Fatalf("finish replay status=%d body=%s", replayedFinish.Code, replayedFinish.Body.String())
	}
}

func TestDeliveryHTTPUnsupportedStartIsTerminalAndFinalPageHasNullCursor(t *testing.T) {
	fixture := newDeliveryAPIFixture(t)
	accepted := admitDeliveryMessage(t, fixture, "http-unsupported-start")
	page := fixture.api.request(http.MethodGet, "/v1/deliveries?limit=100", "", fixture.operator, nil)
	if page.Code != http.StatusOK || !bytes.Contains(page.Body.Bytes(), []byte(`"next_after_creation_sequence":null`)) {
		t.Fatalf("exhausted delivery page status=%d body=%s", page.Code, page.Body.String())
	}
	evidence := time.Now().UTC().Format(time.RFC3339Nano)
	emptyStatus := `{"methods":[],"availability":{"state":"available","evidence_at":"` + evidence + `"},"work_state":"idle"}`
	published := fixture.api.request(http.MethodPut, "/v1/session/agent-status", emptyStatus, fixture.agentHandle, nil)
	if published.Code != http.StatusOK {
		t.Fatalf("remove method status=%d body=%s", published.Code, published.Body.String())
	}
	started := fixture.api.request(http.MethodPost,
		"/v1/deliveries/"+accepted.InitialDeliveries[0].ID+":start",
		`{"expected_revision":1}`, fixture.agentHandle, nil)
	if started.Code != http.StatusOK || !bytes.Contains(started.Body.Bytes(), []byte(`"disposition":"terminal"`)) ||
		!bytes.Contains(started.Body.Bytes(), []byte(`"state":"failed"`)) ||
		!bytes.Contains(started.Body.Bytes(), []byte(`"terminal_code":"method_unavailable"`)) ||
		bytes.Contains(started.Body.Bytes(), []byte(`"message"`)) {
		t.Fatalf("unsupported start status=%d body=%s", started.Code, started.Body.String())
	}
}

func TestDeliveryHTTPRedeliveryReplayErrorsAndStrictness(t *testing.T) {
	fixture := newDeliveryAPIFixture(t)
	accepted := admitDeliveryMessage(t, fixture, "http-redelivery-source")
	predecessor := accepted.InitialDeliveries[0].ID
	start := fixture.api.request(http.MethodPost, "/v1/deliveries/"+predecessor+":start",
		`{"expected_revision":1}`, fixture.agentHandle, nil)
	if start.Code != http.StatusOK {
		t.Fatalf("start status=%d body=%s", start.Code, start.Body.String())
	}
	finish := fixture.api.request(http.MethodPost, "/v1/deliveries/"+predecessor+":finish",
		`{"expected_revision":2,"outcome":"failed","code":"no_effect","summary":"The fixture proved no effect."}`,
		fixture.agentHandle, nil)
	if finish.Code != http.StatusOK {
		t.Fatalf("finish status=%d body=%s", finish.Code, finish.Body.String())
	}
	body := `{"recipient_member_id":"` + fixture.agentMember + `","predecessor_delivery_id":"` + predecessor + `","method":{"method_id":"fixture/queue","contract_version":1,"arguments":{"value":2}}}`
	created := fixture.api.request(http.MethodPost, "/v1/messages/"+accepted.Message.ID+"/deliveries",
		body, fixture.operator, map[string]string{"Idempotency-Key": "http-redelivery"})
	if created.Code != http.StatusCreated || !bytes.Contains(created.Body.Bytes(), []byte(`"state":"pending"`)) ||
		!bytes.Contains(created.Body.Bytes(), []byte(`"idempotency_replayed":false`)) {
		t.Fatalf("redelivery status=%d body=%s", created.Code, created.Body.String())
	}
	var createdDocument struct {
		Delivery deliveryDocument `json:"delivery"`
	}
	decodeResponse(t, created, &createdDocument)
	replay := fixture.api.request(http.MethodPost, "/v1/messages/"+accepted.Message.ID+"/deliveries",
		body, fixture.operator, map[string]string{"Idempotency-Key": "http-redelivery"})
	if replay.Code != http.StatusOK || !bytes.Contains(replay.Body.Bytes(), []byte(`"idempotency_replayed":true`)) {
		t.Fatalf("redelivery replay status=%d body=%s", replay.Code, replay.Body.String())
	}
	lost := fixture.api.request(http.MethodPost, "/v1/messages/"+accepted.Message.ID+"/deliveries",
		body, fixture.operator, map[string]string{"Idempotency-Key": "http-redelivery-lost"})
	if lost.Code != http.StatusConflict || !bytes.Contains(lost.Body.Bytes(), []byte(`"code":"delivery_not_latest"`)) ||
		!bytes.Contains(lost.Body.Bytes(), []byte(`"latest_delivery_id":"`+createdDocument.Delivery.ID+`"`)) ||
		!bytes.Contains(lost.Body.Bytes(), []byte(`"latest_state":"pending"`)) ||
		!bytes.Contains(lost.Body.Bytes(), []byte(`"latest_revision":1`)) {
		t.Fatalf("redelivery latest status=%d body=%s", lost.Code, lost.Body.String())
	}

	for _, test := range []struct {
		method, path, body string
		want               int
	}{
		{http.MethodGet, "/v1/deliveries?unknown=1", "", http.StatusBadRequest},
		{http.MethodGet, "/v1/deliveries?limit=1&limit=2", "", http.StatusBadRequest},
		{http.MethodGet, "/v1/deliveries?after_creation_sequence=-1", "", http.StatusBadRequest},
		{http.MethodGet, "/v1/deliveries?state=unknown", "", http.StatusBadRequest},
		{http.MethodGet, "/v1/deliveries/" + predecessor + ":start", "", http.StatusMethodNotAllowed},
		{http.MethodPost, "/v1/deliveries/" + predecessor + ":start", `{}`, http.StatusBadRequest},
		{http.MethodPost, "/v1/deliveries/" + predecessor + ":start", `{"expected_revision":0}`, http.StatusBadRequest},
		{http.MethodPost, "/v1/deliveries/" + predecessor + ":finish", `{"expected_revision":2,"outcome":"failed","code":"x","summary":"x","result":null}`, http.StatusBadRequest},
		{http.MethodPost, "/v1/messages/" + accepted.Message.ID + "/deliveries", `{"recipient_member_id":"` + fixture.agentMember + `","predecessor_delivery_id":"` + predecessor + `","method":{"method_id":"fixture/queue","method_id":"fixture/queue","contract_version":1,"arguments":{}}}`, http.StatusBadRequest},
	} {
		headers := map[string]string(nil)
		if strings.Contains(test.path, "/messages/") {
			headers = map[string]string{"Idempotency-Key": "strict-redelivery"}
		}
		response := fixture.api.request(test.method, test.path, test.body, fixture.agentHandle, headers)
		if response.Code != test.want || response.Header().Get("Content-Type") != "application/json" || !bytes.Contains(response.Body.Bytes(), []byte(`"error"`)) {
			t.Errorf("%s %s status=%d want=%d body=%s", test.method, test.path, response.Code, test.want, response.Body.String())
		}
	}
}

func TestDeliveryHTTPErrorMappingsAreStableAndBounded(t *testing.T) {
	latest := mapError(&chat.DeliveryNotLatestError{LatestID: "del_00000000000000000000000000", LatestState: chat.DeliveryFailed, LatestRevision: 3})
	if latest.Status != http.StatusConflict || latest.Code != "delivery_not_latest" || len(latest.Details) != 3 {
		t.Fatalf("latest mapping = %#v", latest)
	}
	rate := mapError(&chat.RateLimitError{Scope: "project", RetryAfter: 1500 * time.Microsecond})
	if rate.Status != http.StatusTooManyRequests || rate.Code != "rate_limited" ||
		rate.Details["scope"] != "project" || rate.Details["retry_after_ms"] != int64(2) {
		t.Fatalf("rate mapping = %#v", rate)
	}
	for err, code := range map[error]string{
		chat.ErrDeliveryNotRedeliverable: "delivery_not_redeliverable",
		chat.ErrDeliveryAlreadyStarted:   "delivery_already_started",
	} {
		mapped := mapError(err)
		if mapped.Status != http.StatusConflict || mapped.Code != code {
			t.Errorf("mapping %v = %#v", err, mapped)
		}
	}
}

func TestMessageAgentDeliveryRequiresCompleteStrictObject(t *testing.T) {
	fixture := newDeliveryAPIFixture(t)
	base := `{"channel_id":"` + fixture.channelID + `","recipient_member_ids":["` + fixture.agentMember + `"],"importance":"normal","content":{"format":"text/plain","text":"strict"},"agent_delivery":%s}`
	for index, method := range []string{
		`{"contract_version":1,"arguments":{}}`,
		`{"method_id":"fixture/queue","arguments":{}}`,
		`{"method_id":"fixture/queue","contract_version":1}`,
		`{"method_id":"fixture/queue","contract_version":1,"arguments":null}`,
		`{"method_id":"fixture/queue","contract_version":1,"arguments":{},"unknown":true}`,
	} {
		response := fixture.api.request(http.MethodPost, "/v1/messages", strings.Replace(base, "%s", method, 1),
			fixture.operator, map[string]string{"Idempotency-Key": "strict-agent-delivery-" + string(rune('a'+index))})
		if response.Code != http.StatusBadRequest {
			t.Errorf("agent_delivery %s status=%d body=%s", method, response.Code, response.Body.String())
		}
	}
}
