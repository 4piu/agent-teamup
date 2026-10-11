package teamup

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

func controlTestClient(t *testing.T, handle func(step int, request *http.Request, body string) *http.Response) *Client {
	t.Helper()
	document, err := DecodeBootstrap(strings.NewReader(validBootstrap))
	if err != nil {
		t.Fatal(err)
	}
	steps := 0
	return &Client{document: document, http: &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		steps++
		if request.Header.Get("Authorization") != "TeamupSession opaque-secret" {
			t.Fatal("service session missing")
		}
		var body []byte
		if request.Body != nil {
			body, _ = io.ReadAll(request.Body)
		}
		return handle(steps, request, string(body)), nil
	})}}
}

// The four control calls use the frozen wire: keyset pages, consume,
// retire with the current owner snapshot, and a typed final report.
func TestServiceControlWire(t *testing.T) {
	ctx := context.Background()
	client := controlTestClient(t, func(step int, request *http.Request, body string) *http.Response {
		switch step {
		case 1:
			if request.Method != http.MethodGet || request.URL.Path != "/v1/service-controls" || request.URL.Query().Get("after") != "" {
				t.Fatalf("list: %s %s", request.Method, request.URL)
			}
			return response(http.StatusOK, `{"controls":[{"control_id":"ctl_a","target_kind":"binding","binding_id":"bnd_a","member_id":"mem_a","member_epoch_captured":1,"kind":"remove","options":{"delete_native_session":false},"dismissal_id":"dsm_a","created_at":"2026-10-11T15:00:00Z"}],"next_after":"ctl_a"}`)
		case 2:
			if request.URL.Query().Get("after") != "ctl_a" {
				t.Fatalf("second page: %s", request.URL)
			}
			return response(http.StatusOK, `{"controls":[],"next_after":null}`)
		case 3:
			if request.Method != http.MethodPost || request.URL.Path != "/v1/service-controls/ctl_a:consume" || body != "" {
				t.Fatalf("consume: %s %s %q", request.Method, request.URL.Path, body)
			}
			return response(http.StatusOK, `{"control_id":"ctl_a","consumed_at":"2026-10-11T15:00:01Z","replayed":false}`)
		case 4:
			if request.Method != http.MethodPost || request.URL.Path != "/v1/service-bindings/bnd_a:retire" {
				t.Fatalf("retire: %s %s", request.Method, request.URL.Path)
			}
			return response(http.StatusOK, `{"binding":{"binding_id":"bnd_a","member_id":"mem_a","member_epoch":1,"retired_at":"2026-10-11T15:00:02Z","retirement_reason":"remove"},"control_owner":{"control_mode":"managed","service_id":"svc_example","enablement_revision":1,"binding_id":"bnd_a","acquisition_id":"cmd_a/2","revision":3},"replayed":false}`)
		case 5:
			if request.URL.Path != "/v1/service-controls/ctl_a:report-result" ||
				!strings.Contains(body, `"controller_process":"proved"`) || !strings.Contains(body, `"deletion":"not_requested"`) ||
				!strings.Contains(body, `"state":"retained"`) || !strings.Contains(body, `"count":1`) {
				t.Fatalf("report: %s %s", request.URL.Path, body)
			}
			return response(http.StatusOK, `{"control_id":"ctl_a","result":{},"replayed":false}`)
		case 6:
			return response(http.StatusConflict, `{"error":{"code":"control_result_conflict","message":"a different result is recorded"}}`)
		}
		t.Fatalf("unexpected step %d", step)
		return nil
	})
	controls, next, err := client.ListServiceControls(ctx, "")
	if err != nil || len(controls) != 1 || controls[0].ControlID != "ctl_a" || next != "ctl_a" {
		t.Fatalf("first page = %+v %q %v", controls, next, err)
	}
	if controls, next, err = client.ListServiceControls(ctx, next); err != nil || len(controls) != 0 || next != "" {
		t.Fatalf("last page = %+v %q %v", controls, next, err)
	}
	if err := client.ConsumeServiceControl(ctx, "ctl_a"); err != nil {
		t.Fatal(err)
	}
	retirement, err := client.RetireServiceBinding(ctx, "bnd_a")
	if err != nil || retirement.ControlOwner == nil || retirement.ControlOwner.AcquisitionID != "cmd_a/2" {
		t.Fatalf("retirement = %+v %v", retirement, err)
	}
	namespace, locator := "codex", "thread-a"
	result := RemovalResult{ControllerProcess: "proved", Deletion: "not_requested",
		NativeSession: RemovalNativeSession{State: "retained", SubjectNamespace: &namespace, SubjectValue: &locator},
		Creators:      RemovalCreators{State: "resolved", Count: 1}}
	if err := client.ReportServiceControlResult(ctx, "ctl_a", result); err != nil {
		t.Fatal(err)
	}
	var failure *ResponseError
	if err := client.ReportServiceControlResult(ctx, "ctl_a", result); !errors.As(err, &failure) || failure.Code != "control_result_conflict" {
		t.Fatalf("conflict = %v", err)
	}
}

// Malformed pages and replies are refused rather than trusted.
func TestServiceControlWireRejectsInvalidReplies(t *testing.T) {
	ctx := context.Background()
	for name, body := range map[string]string{
		"unordered":         `{"controls":[{"control_id":"ctl_b","target_kind":"binding","binding_id":"bnd","kind":"remove","options":{}},{"control_id":"ctl_a","target_kind":"binding","binding_id":"bnd","kind":"remove","options":{}}],"next_after":null}`,
		"wrong kind":        `{"controls":[{"control_id":"ctl_a","target_kind":"binding","binding_id":"bnd","kind":"cancel","options":{}}],"next_after":null}`,
		"inconsistent next": `{"controls":[{"control_id":"ctl_a","target_kind":"binding","binding_id":"bnd","kind":"remove","options":{}}],"next_after":"ctl_z"}`,
		"null list":         `{"controls":null,"next_after":null}`,
	} {
		client := controlTestClient(t, func(int, *http.Request, string) *http.Response { return response(http.StatusOK, body) })
		if _, _, err := client.ListServiceControls(ctx, ""); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	client := controlTestClient(t, func(int, *http.Request, string) *http.Response {
		return response(http.StatusOK, `{"binding":{"binding_id":"bnd_other","retired_at":"2026-10-11T15:00:02Z","retirement_reason":"remove"},"control_owner":null}`)
	})
	if _, err := client.RetireServiceBinding(ctx, "bnd_a"); err == nil {
		t.Error("a retirement of a different binding was accepted")
	}
}
