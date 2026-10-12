package teamup

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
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

func TestReportKeepsEveryConflictVisible(t *testing.T) {
	document, err := DecodeBootstrap(strings.NewReader(validBootstrap))
	if err != nil {
		t.Fatal(err)
	}
	responses := []*http.Response{
		response(http.StatusConflict, `{"error":{"code":"resource_conflict","message":"already terminal","details":{}}}`),
		response(http.StatusConflict, `{"error":{"code":"revision_conflict","message":"other conflict","details":{}}}`),
		response(http.StatusServiceUnavailable, `{"error":{"code":"service_unavailable","message":"offline","details":{}}}`),
	}
	client := &Client{document: document, http: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		result := responses[0]
		responses = responses[1:]
		return result, nil
	})}}
	if _, err = client.ReportResult(context.Background(), "cmd_terminal", Report{Key: "rpt_ord_cmd_terminal", Kind: "ordinary", Outcome: "succeeded", Result: map[string]bool{"ok": true}}); err == nil {
		t.Fatal("resource conflict was hidden")
	}
	var responseError *ResponseError
	if !errors.As(err, &responseError) || responseError.Code != "resource_conflict" || responseError.Status != http.StatusConflict {
		t.Fatalf("typed resource conflict=%#v %v", responseError, err)
	}
	if _, err = client.ReportResult(context.Background(), "cmd_revision", Report{Key: "rpt_ord_cmd_revision", Kind: "ordinary", Outcome: "succeeded", Result: map[string]bool{"ok": true}}); err == nil {
		t.Fatalf("other conflict=%v", err)
	}
	if !errors.As(err, &responseError) || responseError.Code != "revision_conflict" || responseError.Status != http.StatusConflict {
		t.Fatalf("typed conflict=%#v %v", responseError, err)
	}
	if _, err = client.ReportResult(context.Background(), "cmd_offline", Report{Key: "rpt_ord_cmd_offline", Kind: "ordinary", Outcome: "succeeded", Result: map[string]bool{"ok": true}}); err == nil {
		t.Fatalf("service error=%v", err)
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
