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
			if request.Method != http.MethodPost || request.URL.Path != "/v1/service-controls/ctl_a:consume" ||
				body != `{"hold_id":"ctl:ctl_a","obligation_id":"ctl_a","obligation_revision":1}` {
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
	if err := client.ConsumeServiceControl(ctx, "ctl_a", ObligationHandover{ID: "ctl_a", Revision: 1, HoldID: "ctl:ctl_a"}); err != nil {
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

// An abandon control names one exact command and its effect epochs; its
// binding may be null. Malformed operation targets are refused.
func TestServiceControlListsOperationAbandons(t *testing.T) {
	ctx := context.Background()
	client := controlTestClient(t, func(int, *http.Request, string) *http.Response {
		return response(http.StatusOK, `{"controls":[{"control_id":"ctl_a","target_kind":"operation","kind":"abandon","options":{},"service_id":"svc_example",
 "target_command_id":"cmd_a","effect_epoch_captured":1,"effect_epoch_after":2,"binding_id":null,"member_id":null,"member_epoch_captured":null}],"next_after":null}`)
	})
	controls, _, err := client.ListServiceControls(ctx, "")
	if err != nil || len(controls) != 1 || controls[0].TargetCommandID != "cmd_a" || controls[0].BindingID != "" ||
		controls[0].EffectEpochCaptured != 1 || controls[0].EffectEpochAfter != 2 {
		t.Fatalf("abandon = %+v %v", controls, err)
	}
	for name, control := range map[string]string{
		"no target":       `{"control_id":"ctl_a","target_kind":"operation","kind":"abandon","options":{},"effect_epoch_captured":1,"effect_epoch_after":2}`,
		"epoch not moved": `{"control_id":"ctl_a","target_kind":"operation","kind":"abandon","options":{},"target_command_id":"cmd_a","effect_epoch_captured":2,"effect_epoch_after":2}`,
		"mixed target":    `{"control_id":"ctl_a","target_kind":"operation","kind":"remove","options":{},"target_command_id":"cmd_a","effect_epoch_captured":1,"effect_epoch_after":2}`,
	} {
		client := controlTestClient(t, func(int, *http.Request, string) *http.Response {
			return response(http.StatusOK, `{"controls":[`+control+`],"next_after":null}`)
		})
		if _, _, err := client.ListServiceControls(ctx, ""); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// record-cancel carries the target's effect epoch and, only for an admitted
// decision, the cleanup obligation; not_applicable sends an explicit null.
func TestRecordCancelWire(t *testing.T) {
	ctx := context.Background()
	client := controlTestClient(t, func(step int, request *http.Request, body string) *http.Response {
		want := map[int]string{
			1: `{"cancel_command_id":"cmd_c","decision":"admitted","target_effect_epoch":3,"obligation":{"id":"ctl_c","revision":1,"hold_id":"ctl:ctl_c"}}`,
			2: `{"cancel_command_id":"cmd_c","decision":"not_applicable","target_effect_epoch":3,"obligation":null}`,
		}[step]
		if request.Method != http.MethodPost || request.URL.Path != "/v1/service-commands/cmd_spawn:record-cancel" || body != want {
			t.Fatalf("step %d: %s %s %s", step, request.Method, request.URL.Path, body)
		}
		return response(http.StatusOK, `{}`)
	})
	admitted := CancelRecord{TargetCommandID: "cmd_spawn", CancelCommandID: "cmd_c", Decision: "admitted", TargetEffectEpoch: 3,
		Obligation: &ObligationHandover{ID: "ctl_c", Revision: 1, HoldID: "ctl:ctl_c"}}
	if err := client.RecordCancel(ctx, admitted); err != nil {
		t.Fatal(err)
	}
	notApplicable := CancelRecord{TargetCommandID: "cmd_spawn", CancelCommandID: "cmd_c", Decision: "not_applicable", TargetEffectEpoch: 3}
	if err := client.RecordCancel(ctx, notApplicable); err != nil {
		t.Fatal(err)
	}
	for name, record := range map[string]CancelRecord{
		"admitted without obligation": {TargetCommandID: "cmd_spawn", CancelCommandID: "cmd_c", Decision: "admitted", TargetEffectEpoch: 3},
		"no epoch":                    {TargetCommandID: "cmd_spawn", CancelCommandID: "cmd_c", Decision: "not_applicable"},
	} {
		if err := client.RecordCancel(ctx, record); err == nil {
			t.Errorf("%s: sent", name)
		}
	}
}
