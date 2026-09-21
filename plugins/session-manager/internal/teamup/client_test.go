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
			if !bytes.Contains(body, []byte(`"outcome":"outcome_unknown"`)) || !bytes.Contains(body, []byte(`"failure_code":"native_result_unknown"`)) {
				t.Fatalf("unknown report body=%s", body)
			}
			return response(http.StatusOK, `{}`), nil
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
	if err := client.ReportUnknown(context.Background(), command.ID, "native_result_unknown", "native result was not observed"); err != nil {
		t.Fatal(err)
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
	if err = client.ReportSuccess(context.Background(), "cmd_terminal", map[string]bool{"ok": true}); err == nil {
		t.Fatal("resource conflict was hidden")
	}
	var responseError *ResponseError
	if !errors.As(err, &responseError) || responseError.Code != "resource_conflict" || responseError.Status != http.StatusConflict {
		t.Fatalf("typed resource conflict=%#v %v", responseError, err)
	}
	if err = client.ReportSuccess(context.Background(), "cmd_revision", map[string]bool{"ok": true}); err == nil {
		t.Fatalf("other conflict=%v", err)
	}
	if !errors.As(err, &responseError) || responseError.Code != "revision_conflict" || responseError.Status != http.StatusConflict {
		t.Fatalf("typed conflict=%#v %v", responseError, err)
	}
	if err = client.ReportSuccess(context.Background(), "cmd_offline", map[string]bool{"ok": true}); err == nil {
		t.Fatalf("service error=%v", err)
	}
}

func response(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status, Header: make(http.Header),
		Body: io.NopCloser(strings.NewReader(body)),
	}
}
