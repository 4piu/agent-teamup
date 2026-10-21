package teamup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/4piu/agent-teamup/protocol/limits"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (function roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return function(request)
}

func TestClientPublishClaimAndReportUnknown(t *testing.T) {
	document, err := DecodeBootstrap(strings.NewReader(validBootstrap))
	if err != nil {
		t.Fatal(err)
	}
	steps := 0
	client := &Client{document: document, http: &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		steps++
		if request.Header.Get("Authorization") != "TeamupSession opaque-secret" {
			t.Fatalf("authorization = %q", request.Header.Get("Authorization"))
		}
		var body []byte
		if request.Body != nil {
			var err error
			body, err = io.ReadAll(request.Body)
			if err != nil {
				t.Fatal(err)
			}
		}
		switch steps {
		case 1:
			if request.URL.Path != "/v1/services/"+document.ServiceID+":health-and-operations" ||
				!bytes.Contains(body, []byte(`"ready":true`)) {
				t.Fatalf("publish request path=%q body=%s", request.URL.Path, body)
			}
			return response(http.StatusOK, `{}`), nil
		case 2:
			return response(http.StatusOK, `{"command":{"command_id":"cmd_0123456789abcdefghjkmnpqrs","service_id":"`+document.ServiceID+`","operation_id":"worker.spawn","operation_version":1,"arguments":{"profile_id":"reviewer"},"requester_role":"operator","state":"dispatched","revision":2,"future_command_field":true},"future_envelope_field":{"value":1}}`), nil
		case 3:
			if !bytes.Contains(body, []byte(`"outcome":"outcome_unknown"`)) || !bytes.Contains(body, []byte(`"failure_code":"native_result_unknown"`)) ||
				!bytes.Contains(body, []byte(`"report_key":"rpt_ord_cmd_0123456789abcdefghjkmnpqrs"`)) || !bytes.Contains(body, []byte(`"kind":"ordinary"`)) {
				t.Fatalf("unknown report body=%s", body)
			}
			return response(http.StatusOK, `{"report":{"report_key":"rpt_ord_cmd_0123456789abcdefghjkmnpqrs","application":"applied"}}`), nil
		default:
			t.Fatalf("unexpected request %d", steps)
			return nil, nil
		}
	})}}
	if err := client.Publish(context.Background(), true, []PublishedOperation{{ID: "worker.spawn", Version: 1, AllowedCallers: []string{"operator"}}}); err != nil {
		t.Fatal(err)
	}
	command, err := client.Claim(context.Background())
	if err != nil || command == nil || command.OperationID != "worker.spawn" {
		t.Fatalf("claim = %#v, %v", command, err)
	}
	application, err := client.ReportResult(context.Background(), command.ID, Report{Key: "rpt_ord_" + command.ID, Kind: "ordinary", Outcome: "outcome_unknown",
		Code: "native_result_unknown", Summary: "native result was not observed"})
	if err != nil || application != "applied" {
		t.Fatalf("report application=%q err=%v", application, err)
	}
}

func TestClientClaimEmpty(t *testing.T) {
	document, err := DecodeBootstrap(strings.NewReader(validBootstrap))
	if err != nil {
		t.Fatal(err)
	}
	client := &Client{document: document, http: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return response(http.StatusNoContent, ""), nil
	})}}
	command, err := client.Claim(context.Background())
	if err != nil || command != nil {
		t.Fatalf("empty claim = %#v, %v", command, err)
	}
}

func TestClientServiceContextUsesServiceSessionAndValidatesAuthority(t *testing.T) {
	document, err := DecodeBootstrap(strings.NewReader(validBootstrap))
	if err != nil {
		t.Fatal(err)
	}
	requests := 0
	client := &Client{document: document, http: &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		requests++
		if request.Method != http.MethodGet || request.URL.Path != "/v1/session/service-context" || request.Body != nil {
			t.Fatalf("service context request = %s %s body=%v", request.Method, request.URL.Path, request.Body)
		}
		if request.Header.Get("Authorization") != "TeamupSession opaque-secret" {
			t.Fatalf("authorization = %q", request.Header.Get("Authorization"))
		}
		if requests == 1 {
			return response(http.StatusOK, `{"service_id":"`+document.ServiceID+`","enablement_revision":7,"intentional_stop_count":3,"future_field":true}`), nil
		}
		return response(http.StatusOK, `{"service_id":"svc_00000000000000000000000000","enablement_revision":7,"intentional_stop_count":3}`), nil
	})}}
	serviceContext, err := client.ServiceContext(context.Background())
	if err != nil || serviceContext.ServiceID != document.ServiceID || serviceContext.EnablementRevision != 7 || serviceContext.IntentionalStopCount != 3 {
		t.Fatalf("service context = %#v, %v", serviceContext, err)
	}
	if _, err := client.ServiceContext(context.Background()); err == nil || !strings.Contains(err.Error(), "invalid service context") {
		t.Fatalf("mismatched service context error = %v", err)
	}
}

// Only a 409 that carries this report's key with conflict_recorded
// acknowledges a report. A bare 409 to an ordinary report is the core
// refusing a report from a session that is no longer the command's dispatch
// session: the same proof is sent once more as a reconciliation under its own
// key, which is acknowledged only by its own matching receipt. Every other
// answer leaves the report pending.
func TestReportIsAcknowledgedOnlyByAMatchingReceipt(t *testing.T) {
	document, err := DecodeBootstrap(strings.NewReader(validBootstrap))
	if err != nil {
		t.Fatal(err)
	}
	bare := func() *http.Response {
		return response(http.StatusConflict, `{"error":{"code":"resource_conflict","message":"conflict","details":{}}}`)
	}
	recorded := func(key string) *http.Response {
		return response(http.StatusConflict, `{"error":{"code":"resource_conflict","message":"conflict"},"report":{"report_key":"`+key+`","application":"conflict_recorded"}}`)
	}
	receipt := func(key string) *http.Response {
		return response(http.StatusOK, `{"command":{},"report":{"report_key":"`+key+`","application":"applied","replayed":false}}`)
	}
	for _, test := range []struct {
		name        string
		kind        string
		answers     []*http.Response
		application string
		wantKinds   []string
		wantErr     string
	}{
		{name: "ordinary refused then reconciled", kind: "ordinary", answers: []*http.Response{bare(), receipt("rpt_rcn_cmd_target")}, application: "applied", wantKinds: []string{"ordinary", "reconciliation"}},
		{name: "ordinary conflict recorded for its key", kind: "ordinary", answers: []*http.Response{recorded("rpt_ord_cmd_target")}, application: "conflict_recorded", wantKinds: []string{"ordinary"}},
		{name: "twin conflict recorded for the twin's key", kind: "ordinary", answers: []*http.Response{bare(), recorded("rpt_rcn_cmd_target")}, application: "conflict_recorded", wantKinds: []string{"ordinary", "reconciliation"}},
		{name: "twin bare conflict stays pending", kind: "ordinary", answers: []*http.Response{bare(), bare()}, wantKinds: []string{"ordinary", "reconciliation"}, wantErr: "resource_conflict"},
		{name: "a recorded conflict for another key stays pending", kind: "ordinary", answers: []*http.Response{recorded("another")}, wantKinds: []string{"ordinary"}, wantErr: "resource_conflict"},
		{name: "reconciliation conflict recorded for its key", kind: "reconciliation", answers: []*http.Response{recorded("rpt_ord_cmd_target")}, application: "conflict_recorded", wantKinds: []string{"reconciliation"}},
		{name: "reconciliation bare conflict stays pending", kind: "reconciliation", answers: []*http.Response{bare()}, wantKinds: []string{"reconciliation"}, wantErr: "resource_conflict"},
		{name: "other conflict stays an error", kind: "ordinary", answers: []*http.Response{response(http.StatusConflict, `{"error":{"code":"revision_conflict","message":"other conflict","details":{}}}`)}, wantKinds: []string{"ordinary"}, wantErr: "revision_conflict"},
		{name: "offline stays an error", kind: "ordinary", answers: []*http.Response{response(http.StatusServiceUnavailable, `{"error":{"code":"service_unavailable","message":"offline","details":{}}}`)}, wantKinds: []string{"ordinary"}, wantErr: "service_unavailable"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var kinds, keys []string
			answers := test.answers
			client := &Client{document: document, http: &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
				data, _ := io.ReadAll(request.Body)
				var fields map[string]any
				_ = json.Unmarshal(data, &fields)
				kind, _ := fields["kind"].(string)
				key, _ := fields["report_key"].(string)
				kinds, keys = append(kinds, kind), append(keys, key)
				result := answers[0]
				answers = answers[1:]
				return result, nil
			})}}
			application, err := client.ReportResult(context.Background(), "cmd_target", Report{Key: "rpt_ord_cmd_target", Kind: test.kind, Outcome: "succeeded", Result: map[string]bool{"ok": true}})
			if test.wantErr != "" {
				var responseError *ResponseError
				if err == nil || !errors.As(err, &responseError) || responseError.Code != test.wantErr || application != "" {
					t.Fatalf("error = %v application=%q", err, application)
				}
			} else if err != nil || application != test.application {
				t.Fatalf("application = %q, %v", application, err)
			}
			if !reflect.DeepEqual(kinds, test.wantKinds) {
				t.Fatalf("report kinds sent = %v, want %v", kinds, test.wantKinds)
			}
			if len(keys) == 2 && keys[1] != "rpt_rcn_cmd_target" {
				t.Fatalf("the reconciliation twin used key %q", keys[1])
			}
		})
	}
}

func TestCancellationReportCarriesTheObligationAndTheTargetAuthority(t *testing.T) {
	document, err := DecodeBootstrap(strings.NewReader(validBootstrap))
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	client := &Client{document: document, http: &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path != "/v1/service-commands/cmd_spawn:report-result" {
			t.Fatalf("path = %s", request.URL.Path)
		}
		data, _ := io.ReadAll(request.Body)
		if err := json.Unmarshal(data, &fields); err != nil {
			t.Fatal(err)
		}
		return response(http.StatusOK, `{"command":{},"report":{"report_key":"rpt_can_ctl_x","application":"applied","replayed":false}}`), nil
	})}}
	report := Report{Key: "rpt_can_ctl_x", Kind: "cancellation", Outcome: "cancelled",
		EffectAuthority: &EffectAuthority{CommandID: "cmd_spawn", Epoch: 1}, Obligation: &ObligationHandover{ID: "ctl_x", Revision: 1, HoldID: "ctl:ctl_x"}}
	if application, err := client.ReportResult(context.Background(), "cmd_spawn", report); err != nil || application != "applied" {
		t.Fatalf("application = %q, %v", application, err)
	}
	for _, name := range []string{"report_key", "kind", "outcome", "effect_authority", "obligation"} {
		if _, ok := fields[name]; !ok {
			t.Fatalf("cancellation report lacks %s: %v", name, fields)
		}
	}
	if len(fields) != 5 {
		t.Fatalf("cancellation report has extra fields: %v", fields)
	}
	for _, bad := range []Report{
		{Key: "k", Kind: "cancellation", Outcome: "cancelled", EffectAuthority: report.EffectAuthority},
		{Key: "k", Kind: "cancellation", Outcome: "succeeded", EffectAuthority: report.EffectAuthority, Obligation: report.Obligation},
		{Key: "k", Kind: "cancellation", Outcome: "cancelled", Obligation: report.Obligation},
		{Key: "k", Kind: "ordinary", Outcome: "succeeded", Obligation: report.Obligation},
	} {
		if _, err := client.ReportResult(context.Background(), "cmd_spawn", bad); err == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
}

func TestRecoveryAuthorityRegistrationAndReport(t *testing.T) {
	document, err := DecodeBootstrap(strings.NewReader(validBootstrap))
	if err != nil {
		t.Fatal(err)
	}
	const recovery = "cmd_manager_recovery_0123456789abcdef0123456789abcdef"
	request := RecoveryAuthorityRequest{CommandID: recovery, BindingID: "bnd_x", BindingRevision: 7, MemberID: "mem_0123456789abcdefghjkmnpqrs", MemberEpoch: 3,
		SourceOwner:    ControlOwner{ControlMode: "byoc", ServiceID: document.ServiceID, EnablementRevision: 2, BindingID: "bnd_x", AcquisitionID: "previous/1", Revision: 5},
		ServiceContext: RecoveryServiceContext{ServiceID: document.ServiceID, EnablementRevision: 2, IntentionalStopCount: 0}, HoldID: "res:" + recovery}
	var registered, reported map[string]json.RawMessage
	status := http.StatusCreated
	client := &Client{document: document, http: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		data, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/v1/managed/recovery-authorities:register":
			_ = json.Unmarshal(data, &registered)
			replayed := status == http.StatusOK
			return response(status, `{"effect_authority":{"command_id":"`+recovery+`","epoch":1},"state":"active","replayed":`+boolJSON(replayed)+`}`), nil
		case "/v1/managed/recovery-authorities/" + recovery + ":report-result":
			_ = json.Unmarshal(data, &reported)
			return response(http.StatusOK, `{"effect_authority":{"command_id":"`+recovery+`","epoch":1},"state":"succeeded","report":{"report_key":"rpt_rec_x","application":"applied","replayed":false}}`), nil
		}
		t.Fatalf("unexpected path %s", r.URL.Path)
		return nil, nil
	})}}
	authority, err := client.RegisterRecoveryAuthority(context.Background(), request)
	if err != nil || authority != (EffectAuthority{CommandID: recovery, Epoch: 1}) {
		t.Fatalf("authority = %+v, %v", authority, err)
	}
	for _, name := range []string{"command_id", "binding_id", "binding_revision", "member_id", "member_epoch", "source_owner", "service_context", "hold_id"} {
		if _, ok := registered[name]; !ok {
			t.Fatalf("registration lacks %s: %v", name, registered)
		}
	}
	status = http.StatusOK
	if replay, err := client.RegisterRecoveryAuthority(context.Background(), request); err != nil || replay != authority {
		t.Fatalf("replay = %+v, %v", replay, err)
	}
	bad := request
	bad.HoldID = "res:another"
	if _, err := client.RegisterRecoveryAuthority(context.Background(), bad); err == nil {
		t.Fatal("accepted a hold that is not the recovery's reservation hold")
	}
	application, err := client.ReportResult(context.Background(), recovery, Report{Key: "rpt_rec_x", Kind: "recovery", Outcome: "succeeded",
		Result: map[string]bool{"ok": true}, EffectAuthority: &EffectAuthority{CommandID: recovery, Epoch: 1}})
	if err != nil || application != "applied" {
		t.Fatalf("recovery report = %q, %v", application, err)
	}
	for _, name := range []string{"report_key", "effect_authority", "state", "result", "failure"} {
		if _, ok := reported[name]; !ok {
			t.Fatalf("recovery report lacks %s: %v", name, reported)
		}
	}
	if string(reported["failure"]) != "null" || string(reported["state"]) != `"succeeded"` {
		t.Fatalf("recovery report = %v", reported)
	}
}

func TestManagedDeliveryFenceWireUsesServiceSession(t *testing.T) {
	document, err := DecodeBootstrap(strings.NewReader(validBootstrap))
	if err != nil {
		t.Fatal(err)
	}
	steps := 0
	client := &Client{document: document, http: &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		steps++
		if request.Header.Get("Authorization") != "TeamupSession opaque-secret" {
			t.Fatal("service session missing")
		}
		var body []byte
		if request.Body != nil {
			body, _ = io.ReadAll(request.Body)
		}
		switch steps {
		case 1:
			if request.Method != http.MethodGet || request.URL.Path != "/v1/members/mem_example/delivery-fence" {
				t.Fatalf("GET %s %s", request.Method, request.URL.Path)
			}
			return response(http.StatusOK, `{"fence":{"member_id":"mem_example","state":"released","revision":0}}`), nil
		case 2:
			if request.Method != http.MethodPost || request.URL.Path != "/v1/members/mem_example:fence-deliveries" ||
				!bytes.Contains(body, []byte(`"expected_revision":0`)) || !bytes.Contains(body, []byte(`"operation_token":"cmd_pause"`)) {
				t.Fatalf("fence request: %s %s %s", request.Method, request.URL.Path, body)
			}
			return response(http.StatusOK, `{"fence":{"member_id":"mem_example","state":"fenced","revision":1,"operation_token":"cmd_pause"},"cancelled_deliveries":2}`), nil
		case 3:
			if request.Method != http.MethodPost || request.URL.Path != "/v1/members/mem_example:release-deliveries" ||
				!bytes.Contains(body, []byte(`"expected_revision":1`)) {
				t.Fatalf("release request: %s %s %s", request.Method, request.URL.Path, body)
			}
			return response(http.StatusOK, `{"fence":{"member_id":"mem_example","state":"released","revision":2,"operation_token":"cmd_pause"}}`), nil
		case 4:
			if request.Method != http.MethodPost || request.URL.Path != "/v1/members/mem_example:recover-deliveries" ||
				!bytes.Contains(body, []byte(`"expected_revision":1`)) || !bytes.Contains(body, []byte(`"operation_token":"cmd_pause"`)) ||
				!bytes.Contains(body, []byte(`"recovery_token":"resume-recover-example"`)) {
				t.Fatalf("recovery request: %s %s %s", request.Method, request.URL.Path, body)
			}
			return response(http.StatusOK, `{"fence":{"member_id":"mem_example","state":"fenced","revision":3,"operation_token":"resume-recover-example"}}`), nil
		default:
			t.Fatal("unexpected managed fence request")
			return nil, nil
		}
	})}}
	ctx := context.Background()
	initial, err := client.DeliveryFence(ctx, "mem_example")
	if err != nil || initial.State != "released" || initial.Revision != 0 {
		t.Fatalf("initial=%+v %v", initial, err)
	}
	fenced, err := client.FenceDeliveries(ctx, "mem_example", 0, "cmd_pause")
	if err != nil || fenced.State != "fenced" || fenced.Revision != 1 {
		t.Fatalf("fenced=%+v %v", fenced, err)
	}
	released, err := client.ReleaseDeliveries(ctx, "mem_example", 1, "cmd_pause")
	if err != nil || released.State != "released" || released.Revision != 2 {
		t.Fatalf("released=%+v %v", released, err)
	}
	recovered, err := client.RecoverDeliveries(ctx, "mem_example", 1, "cmd_pause", "resume-recover-example")
	if err != nil || recovered.State != "fenced" || recovered.Revision != 3 || recovered.OperationToken != "resume-recover-example" {
		t.Fatalf("recovered=%+v %v", recovered, err)
	}
}

func response(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status, Header: make(http.Header),
		Body: io.NopCloser(strings.NewReader(body)),
	}
}

// A claimed command may carry a message of the project's size limit with every
// byte written as six; a response that big is read only when the limit says so.
func TestClientReadsAWorstCaseMessageCommandOnlyWithinTheConfiguredLimit(t *testing.T) {
	claim := func(limit int64, textBytes int) error {
		document, err := DecodeBootstrap(strings.NewReader(validBootstrap))
		if err != nil {
			t.Fatal(err)
		}
		document.MaxMessageBytes = limit
		text := strings.Repeat(`\u0001`, textBytes)
		client := &Client{document: document, http: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return response(http.StatusOK, `{"command":{"command_id":"cmd_0123456789abcdefghjkmnpqrs","service_id":"`+document.ServiceID+`","operation_id":"worker.message","operation_version":1,"arguments":{"binding_id":"bnd_00000000000000000000000000","text":"`+text+`","idempotency_key":"k"},"requester_role":"operator","state":"dispatched","revision":2}}`), nil
		})}}
		_, err = client.Claim(context.Background())
		return err
	}
	if err := claim(1<<20, 1<<20); err != nil {
		t.Fatalf("a message at the ceiling: %v", err)
	}
	if err := claim(16384, 1<<20); err == nil {
		t.Fatal("a response beyond the configured limit was read")
	}
}

// A report whose request body is over the limit the room reads is never sent: nothing larger than the limit leaves the
// manager, and the error says why.
func TestAnOversizedReportIsRefusedBeforeAnythingIsSent(t *testing.T) {
	document, err := DecodeBootstrap(strings.NewReader(validBootstrap))
	if err != nil {
		t.Fatal(err)
	}
	sent := 0
	client := &Client{document: document, http: &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		sent++
		return nil, errors.New("must not be called")
	})}}
	big := map[string]string{"filler": strings.Repeat("x", limits.MaxServiceCommandReportRequestBytes)}
	if _, err := client.ReportResult(context.Background(), "cmd_target", Report{Key: "rpt_ord_cmd_target", Kind: "ordinary", Outcome: "succeeded", Result: big}); !errors.Is(err, ErrReportTooLarge) || sent != 0 {
		t.Fatalf("error = %v, requests = %d", err, sent)
	}
}

// A result one byte over the result limit is refused before sending even though the request around it is far under the
// request limit; a result exactly at the limit is sent.
func TestAResultOverTheResultLimitIsNotSentEvenWhenTheRequestIsUnderItsLimit(t *testing.T) {
	document, err := DecodeBootstrap(strings.NewReader(validBootstrap))
	if err != nil {
		t.Fatal(err)
	}
	sent := 0
	client := &Client{document: document, http: &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		sent++
		return response(http.StatusOK, `{"command":{},"report":{"report_key":"rpt_ord_cmd_target","application":"applied","replayed":false}}`), nil
	})}}
	// {"f":"<x>"} is 8 bytes around the filler.
	resultOf := func(total int) map[string]string { return map[string]string{"f": strings.Repeat("x", total-8)} }
	over := resultOf(limits.MaxServiceCommandJSONBytes + 1)
	if encoded, _ := json.Marshal(over); len(encoded) != limits.MaxServiceCommandJSONBytes+1 {
		t.Fatalf("fixture is %d bytes", len(encoded))
	}
	if _, err := client.ReportResult(context.Background(), "cmd_target", Report{Key: "rpt_ord_cmd_target", Kind: "ordinary", Outcome: "succeeded", Result: over}); !errors.Is(err, ErrReportTooLarge) || sent != 0 {
		t.Fatalf("over the limit: error = %v, requests = %d", err, sent)
	}
	if application, err := client.ReportResult(context.Background(), "cmd_target", Report{Key: "rpt_ord_cmd_target", Kind: "ordinary", Outcome: "succeeded", Result: resultOf(limits.MaxServiceCommandJSONBytes)}); err != nil || application != "applied" || sent != 1 {
		t.Fatalf("at the limit: %q %v requests = %d", application, err, sent)
	}
}
