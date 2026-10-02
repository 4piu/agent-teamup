package httpapi

import (
	"context"
	"fmt"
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
	status := `{"status":"idle","reason":null,"observed_at":"` + evidence + `","native_support":{"start":true,"queue":true,"steer":true,"interrupt":true}}`
	published := api.request(http.MethodPut, "/v1/session/agent-status", status, bootstrap.SessionHandle, nil)
	if published.Code != http.StatusOK {
		t.Fatalf("publish status=%d body=%s", published.Code, published.Body.String())
	}
	return deliveryAPIFixture{api: api, operator: operator, humanID: humanID,
		agentHandle: bootstrap.SessionHandle, agentMember: bootstrap.Member.ID,
		channelID: channelList.Channels[0].ID}
}

type messageAdmissionDocument struct {
	Message          messageDocument           `json:"message"`
	RecipientResults []recipientResultDocument `json:"recipient_results"`
	Replayed         bool                      `json:"idempotency_replayed"`
}

func messageBody(f deliveryAPIFixture, key string) string {
	return `{"channel_id":"` + f.channelID + `","recipient_member_ids":["` + f.agentMember + `"],"priority":"normal","content":{"format":"text/plain","text":"perform ` + key + `"}}`
}
func admitDeliveryMessage(t *testing.T, f deliveryAPIFixture, key string) messageAdmissionDocument {
	t.Helper()
	r := f.api.request(http.MethodPost, "/v1/messages", messageBody(f, key), f.operator, map[string]string{"Idempotency-Key": key})
	if r.Code != http.StatusCreated {
		t.Fatalf("admission=%d %s", r.Code, r.Body.String())
	}
	assertContractSchema(t, "/components/schemas/MessageAdmissionResponse", r.Body.Bytes())
	var d messageAdmissionDocument
	decodeResponse(t, r, &d)
	if len(d.RecipientResults) != 1 || d.RecipientResults[0].DeliveryID == nil || d.RecipientResults[0].Disposition != "queued" {
		t.Fatalf("admission=%#v", d)
	}
	return d
}
func startBacklog(t *testing.T, f deliveryAPIFixture, key string) chat.DeliveryInput {
	t.Helper()
	r := f.api.request(http.MethodPost, "/v1/session/delivery-inputs:start", `{"kind":"backlog"}`, f.agentHandle, map[string]string{"Idempotency-Key": key})
	if r.Code != http.StatusOK {
		t.Fatalf("start=%d %s", r.Code, r.Body.String())
	}
	assertContractSchema(t, "/components/schemas/DeliveryInputResponse", r.Body.Bytes())
	var d struct {
		Input chat.DeliveryInput `json:"input"`
	}
	decodeResponse(t, r, &d)
	return d.Input
}

const acceptedInputProof = `{"expected_revision":1,"outcome":"succeeded","boundary":"accepted","reason":null,"priority_result":null,"native_correlation":"fixture-input"}`

func TestDeliveryHTTPAdmissionReadStartFinishAndRedaction(t *testing.T) {
	f := newDeliveryAPIFixture(t)
	a := admitDeliveryMessage(t, f, "http-delivery")
	id := *a.RecipientResults[0].DeliveryID
	for _, path := range []string{"/v1/deliveries/" + id, "/v1/deliveries?message_id=" + a.Message.ID + "&recipient_member_id=" + f.agentMember + "&state=pending&after_creation_sequence=0&limit=1"} {
		r := f.api.request(http.MethodGet, path, "", f.operator, nil)
		if r.Code != http.StatusOK {
			t.Fatalf("read=%d %s", r.Code, r.Body.String())
		}
		for _, secret := range []string{f.agentHandle, "executing_session", "adapter_id", "arguments_schema", "idempotency_key", "method_id", "contract_version", "arguments"} {
			if strings.Contains(r.Body.String(), secret) {
				t.Fatalf("leak %s: %s", secret, r.Body.String())
			}
		}
	}
	denied := f.api.request(http.MethodPost, "/v1/session/delivery-inputs:start", `{"kind":"backlog"}`, f.operator, map[string]string{"Idempotency-Key": "operator-start"})
	if denied.Code != http.StatusForbidden {
		t.Fatalf("operator start=%d %s", denied.Code, denied.Body.String())
	}
	input := startBacklog(t, f, "input-1")
	repeated := f.api.request(http.MethodPost, "/v1/session/delivery-inputs:start", `{"kind":"backlog"}`, f.agentHandle, map[string]string{"Idempotency-Key": "input-1"})
	if repeated.Code != http.StatusOK || !strings.Contains(repeated.Body.String(), input.ID) || !strings.Contains(repeated.Body.String(), `"idempotency_replayed":true`) {
		t.Fatalf("start replay=%d %s", repeated.Code, repeated.Body.String())
	}
	page := f.api.request(http.MethodGet, "/v1/delivery-inputs/"+input.ID+"/messages?limit=1", "", f.agentHandle, nil)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), a.Message.CreatedAt) || !strings.Contains(page.Body.String(), `"index":1`) || !strings.Contains(page.Body.String(), `"next_after_index":null`) {
		t.Fatalf("page=%d %s", page.Code, page.Body.String())
	}
	if denied := f.api.request(http.MethodGet, "/v1/delivery-inputs/"+input.ID+"/messages", "", f.operator, nil); denied.Code != http.StatusForbidden {
		t.Fatalf("operator page=%d %s", denied.Code, denied.Body.String())
	}
	for i := 0; i < 2; i++ {
		r := f.api.request(http.MethodPost, "/v1/delivery-inputs/"+input.ID+":finish", acceptedInputProof, f.agentHandle, nil)
		if r.Code != http.StatusOK || !strings.Contains(r.Body.String(), `"state":"succeeded"`) || !strings.Contains(r.Body.String(), fmt.Sprintf(`"idempotency_replayed":%t`, i == 1)) {
			t.Fatalf("finish=%d %s", r.Code, r.Body.String())
		}
	}
	replay := f.api.request(http.MethodPost, "/v1/messages", messageBody(f, "http-delivery"), f.operator, map[string]string{"Idempotency-Key": "http-delivery"})
	if replay.Code != http.StatusOK || !strings.Contains(replay.Body.String(), `"disposition":"accepted"`) || !strings.Contains(replay.Body.String(), `"idempotency_replayed":true`) {
		t.Fatalf("send replay=%d %s", replay.Code, replay.Body.String())
	}
}
func TestDeliveryHTTPUnsupportedStartRetainsQueueAndFinalPageHasNullCursor(t *testing.T) {
	f := newDeliveryAPIFixture(t)
	admitDeliveryMessage(t, f, "unsupported")
	r := f.api.request(http.MethodPut, "/v1/session/agent-status", `{"status":"idle","reason":null,"observed_at":"`+time.Now().UTC().Format(time.RFC3339Nano)+`","native_support":{"start":false,"queue":false,"steer":false,"interrupt":false}}`, f.agentHandle, nil)
	if r.Code != http.StatusOK {
		t.Fatal(r.Body.String())
	}
	r = f.api.request(http.MethodPost, "/v1/session/delivery-inputs:start", `{"kind":"backlog"}`, f.agentHandle, map[string]string{"Idempotency-Key": "unsupported-input"})
	if r.Code == http.StatusOK {
		t.Fatalf("unsupported input granted execution: %s", r.Body.String())
	}
	r = f.api.request(http.MethodGet, "/v1/deliveries?limit=100", "", f.operator, nil)
	if r.Code != http.StatusOK || !strings.Contains(r.Body.String(), `"state":"pending"`) || !strings.Contains(r.Body.String(), `"next_after_creation_sequence":null`) {
		t.Fatalf("pending=%d %s", r.Code, r.Body.String())
	}
}
func TestDeliveryHTTPRedeliveryReplayErrorsAndStrictness(t *testing.T) {
	f := newDeliveryAPIFixture(t)
	a := admitDeliveryMessage(t, f, "source")
	input := startBacklog(t, f, "failed-input")
	id := *a.RecipientResults[0].DeliveryID
	proof := `{"expected_revision":1,"outcome":"failed","boundary":"no_input_effect","reason":{"code":"no_effect","summary":"Fixture proved no input.","retry_at":null},"priority_result":null,"native_correlation":null}`
	r := f.api.request(http.MethodPost, "/v1/delivery-inputs/"+input.ID+":finish", proof, f.agentHandle, nil)
	if r.Code != http.StatusOK {
		t.Fatal(r.Body.String())
	}
	body := `{"recipient_member_id":"` + f.agentMember + `","predecessor_delivery_id":"` + id + `","priority":"normal"}`
	var successor struct {
		Delivery deliveryDocument `json:"delivery"`
	}
	for i := 0; i < 2; i++ {
		r = f.api.request(http.MethodPost, "/v1/messages/"+a.Message.ID+"/deliveries", body, f.operator, map[string]string{"Idempotency-Key": "redelivery"})
		if r.Code != []int{http.StatusCreated, http.StatusOK}[i] {
			t.Fatalf("redelivery=%d %s", r.Code, r.Body.String())
		}
		decodeResponse(t, r, &successor)
	}
	r = f.api.request(http.MethodPost, "/v1/messages/"+a.Message.ID+"/deliveries", body, f.operator, map[string]string{"Idempotency-Key": "another-redelivery"})
	if r.Code != http.StatusConflict || !strings.Contains(r.Body.String(), successor.Delivery.ID) {
		t.Fatalf("latest=%d %s", r.Code, r.Body.String())
	}
	for _, path := range []string{"/v1/deliveries?unknown=1", "/v1/deliveries?limit=1&limit=2", "/v1/deliveries?after_creation_sequence=-1", "/v1/deliveries?state=unknown"} {
		r = f.api.request(http.MethodGet, path, "", f.agentHandle, nil)
		if r.Code != http.StatusBadRequest {
			t.Fatalf("strict query=%d %s", r.Code, r.Body.String())
		}
	}
}
func TestDeliveryHTTPFinishRenewsWhileReadyAndUsesNonrenewingAuthDuringDrain(t *testing.T) {
	for _, drain := range []bool{false, true} {
		t.Run(fmt.Sprintf("drain=%t", drain), func(t *testing.T) {
			f := newDeliveryAPIFixture(t)
			ready := true
			installReadyHandler(t, f.api, &ready)
			admitDeliveryMessage(t, f, "renew")
			input := startBacklog(t, f, "renew-input")
			credential := credentialFromHandle(t, f.agentHandle)
			before, err := f.api.repo.LookupSession(context.Background(), credential)
			if err != nil {
				t.Fatal(err)
			}
			if drain {
				f.api.repo.BeginDrain()
				ready = false
				ordinary := f.api.request(http.MethodPost, "/v1/session:heartbeat", "", f.agentHandle, nil)
				if ordinary.Code != http.StatusServiceUnavailable {
					t.Fatalf("heartbeat=%d", ordinary.Code)
				}
				invalid := f.api.request(http.MethodPost, "/v1/delivery-inputs/invalid:finish", acceptedInputProof, f.agentHandle, nil)
				if invalid.Code != http.StatusServiceUnavailable {
					t.Fatalf("invalid drain finish=%d", invalid.Code)
				}
			}
			r := f.api.request(http.MethodPost, "/v1/delivery-inputs/"+input.ID+":finish", acceptedInputProof, f.agentHandle, nil)
			if r.Code != http.StatusOK {
				t.Fatalf("finish=%d %s", r.Code, r.Body.String())
			}
			after, err := f.api.repo.LookupSession(context.Background(), credential)
			if err != nil {
				t.Fatal(err)
			}
			if drain {
				if !after.ExpiresAt.Equal(before.ExpiresAt) || !after.LastRenewedAt.Equal(before.LastRenewedAt) {
					t.Fatal("drain finish renewed")
				}
			} else if !after.ExpiresAt.After(before.ExpiresAt) {
				t.Fatal("ready finish did not renew")
			}
		})
	}
}
func TestMessageRejectsRemovedDeliveryFieldsAndRoutes(t *testing.T) {
	f := newDeliveryAPIFixture(t)
	for i, field := range []string{`"importance":"normal"`, `"agent_delivery":{}`, `"method_id":"fixture/queue"`, `"contract_version":1`, `"arguments":{}`, `"offline_agent_behavior":"inbox_only"`, `"correlation_id":"old"`} {
		body := strings.TrimSuffix(messageBody(f, "strict"), "}") + "," + field + "}"
		r := f.api.request(http.MethodPost, "/v1/messages", body, f.operator, map[string]string{"Idempotency-Key": fmt.Sprintf("strict-%d", i)})
		if r.Code != http.StatusBadRequest {
			t.Fatalf("old field %s=%d %s", field, r.Code, r.Body.String())
		}
	}
	for _, path := range []string{"/v1/deliveries/del_00000000000000000000000000:start", "/v1/deliveries/del_00000000000000000000000000:finish", "/v1/managed/members/" + f.agentMember + ":fence-deliveries"} {
		r := f.api.request(http.MethodPost, path, `{}`, f.agentHandle, nil)
		if r.Code != http.StatusNotFound && r.Code != http.StatusMethodNotAllowed {
			t.Fatalf("old route %s=%d %s", path, r.Code, r.Body.String())
		}
	}
	for _, body := range []string{`{"kind":"backlog","delivery_id":"x"}`, `{"kind":"live"}`, `{"kind":"live","delivery_id":"x","expected_revision":0}`, `{"kind":"backlog","method_id":"x"}`} {
		r := f.api.request(http.MethodPost, "/v1/session/delivery-inputs:start", body, f.agentHandle, map[string]string{"Idempotency-Key": "strict-input"})
		if r.Code != http.StatusBadRequest {
			t.Fatalf("start strict=%d %s", r.Code, r.Body.String())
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
