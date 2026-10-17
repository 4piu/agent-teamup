package teamup

import (
	"context"
	"encoding/json"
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
			if request.URL.Path != "/v1/service-controls/ctl_a:report-result" {
				t.Fatalf("report path: %s", request.URL.Path)
			}
			var sent map[string]json.RawMessage
			if err := json.Unmarshal([]byte(body), &sent); err != nil || len(sent) != 5 {
				t.Fatalf("report body has the wrong fields: %s", body)
			}
			for _, name := range []string{"report_key", "revision", "kind", "outcome", "links"} {
				if _, ok := sent[name]; !ok {
					t.Fatalf("report lacks %s: %s", name, body)
				}
			}
			if !strings.Contains(body, `"item_state":"retained"`) || !strings.Contains(body, `"subject":{"namespace":"codex","value":"thread-a"}`) ||
				strings.Contains(body, `"reason"`) || strings.Contains(body, "controller_process") {
				t.Fatalf("report: %s", body)
			}
			return response(http.StatusOK, `{"control_id":"ctl_a","revision":1,"result":{},"report":{"report_key":"rpt_ctl_ctl_a_r1","application":"applied","replayed":false}}`)
		case 6:
			return response(http.StatusConflict, `{"error":{"code":"resource_conflict","message":"a different result is recorded"},"report":{"report_key":"rpt_ctl_ctl_a_r2","application":"conflict_recorded"}}`)
		case 7:
			return response(http.StatusConflict, `{"error":{"code":"resource_conflict","message":"wrong state"}}`)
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
	report := CleanupReport{Key: "rpt_ctl_ctl_a_r1", Revision: 1, Kind: "dismissal", Outcome: "cleaned", Links: []CleanupLink{
		{Resource: "native_session", ResourceID: "res_a", Action: "retain", Disposition: "satisfied", ItemState: "retained", Subject: &CleanupSubject{Namespace: "codex", Value: "thread-a"}},
		{Resource: "creator", ResourceID: "res_b", Action: "settle", Disposition: "satisfied"},
	}}
	if application, err := client.ReportControlCleanup(ctx, "ctl_a", report); err != nil || application != "applied" {
		t.Fatalf("report = %q %v", application, err)
	}
	// A 409 carrying this report's key with conflict_recorded acknowledges it;
	// a bare 409 does not.
	second := report
	second.Key, second.Revision = "rpt_ctl_ctl_a_r2", 2
	if application, err := client.ReportControlCleanup(ctx, "ctl_a", second); err != nil || application != "conflict_recorded" {
		t.Fatalf("recorded conflict = %q %v", application, err)
	}
	if application, err := client.ReportControlCleanup(ctx, "ctl_a", second); err == nil || application != "" {
		t.Fatalf("a bare conflict acknowledged the report: %q %v", application, err)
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

// record-cancel carries the target's effect epoch and the cleanup obligation
// for both decisions: a not-applicable cancel's obligation is final at once.
func TestRecordCancelWire(t *testing.T) {
	ctx := context.Background()
	client := controlTestClient(t, func(step int, request *http.Request, body string) *http.Response {
		want := map[int]string{
			1: `{"cancel_command_id":"cmd_c","decision":"admitted","target_effect_epoch":3,"obligation":{"id":"ctl_c","revision":1,"hold_id":"ctl:ctl_c"}}`,
			2: `{"cancel_command_id":"cmd_c","decision":"not_applicable","target_effect_epoch":3,"obligation":{"id":"ctl_c","revision":1,"hold_id":"ctl:ctl_c"}}`,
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
	notApplicable := CancelRecord{TargetCommandID: "cmd_spawn", CancelCommandID: "cmd_c", Decision: "not_applicable", TargetEffectEpoch: 3,
		Obligation: &ObligationHandover{ID: "ctl_c", Revision: 1, HoldID: "ctl:ctl_c"}}
	if err := client.RecordCancel(ctx, notApplicable); err != nil {
		t.Fatal(err)
	}
	for name, record := range map[string]CancelRecord{
		"admitted without obligation": {TargetCommandID: "cmd_spawn", CancelCommandID: "cmd_c", Decision: "admitted", TargetEffectEpoch: 3},
		"not_applicable without one":  {TargetCommandID: "cmd_spawn", CancelCommandID: "cmd_c", Decision: "not_applicable", TargetEffectEpoch: 3},
		"no epoch":                    {TargetCommandID: "cmd_spawn", CancelCommandID: "cmd_c", Decision: "not_applicable", Obligation: admitted.Obligation},
	} {
		if err := client.RecordCancel(ctx, record); err == nil {
			t.Errorf("%s: sent", name)
		}
	}
}

// The client never sends a body the wire is bound to refuse: every field rule
// is checked first, and inapplicable fields are absent.
func TestCleanupReportRefusesInvalidBodiesBeforeSending(t *testing.T) {
	client := controlTestClient(t, func(int, *http.Request, string) *http.Response {
		t.Fatal("an invalid report reached the core")
		return nil
	})
	native := CleanupLink{Resource: "native_session", ResourceID: "res_n", Action: "retain", Disposition: "satisfied", ItemState: "retained", Subject: &CleanupSubject{Namespace: "codex", Value: "t"}}
	creator := CleanupLink{Resource: "creator", ResourceID: "res_c", Action: "settle", Disposition: "satisfied"}
	valid := func(links ...CleanupLink) CleanupReport {
		return CleanupReport{Key: "k", Revision: 1, Kind: "abandon", Outcome: "cleaned", Links: links}
	}
	withItem := func(link CleanupLink, change func(*CleanupLink)) CleanupLink { change(&link); return link }
	for name, report := range map[string]CleanupReport{
		"no key":                      {Revision: 1, Kind: "abandon", Outcome: "cleaned"},
		"revision zero":               {Key: "k", Kind: "abandon", Outcome: "cleaned"},
		"unknown kind":                {Key: "k", Revision: 1, Kind: "operator", Outcome: "cleaned"},
		"unknown outcome":             {Key: "k", Revision: 1, Kind: "abandon", Outcome: "done"},
		"not_applicable abandon":      {Key: "k", Revision: 1, Kind: "abandon", Outcome: "not_applicable"},
		"not_applicable with links":   {Key: "k", Revision: 1, Kind: "cancel", Outcome: "not_applicable", Links: []CleanupLink{creator}},
		"unknown resource":            valid(withItem(creator, func(l *CleanupLink) { l.Resource = "invented" })),
		"pending disposition":         valid(withItem(creator, func(l *CleanupLink) { l.Disposition = "pending" })),
		"duplicate link":              valid(creator, creator),
		"item state on a creator":     valid(withItem(creator, func(l *CleanupLink) { l.ItemState = "retained" })),
		"reason on a creator":         valid(withItem(creator, func(l *CleanupLink) { l.Reason = "why" })),
		"subject on a creator":        valid(withItem(creator, func(l *CleanupLink) { l.Subject = &CleanupSubject{Namespace: "a", Value: "b"} })),
		"native link without a state": valid(withItem(native, func(l *CleanupLink) { l.ItemState = ""; l.Subject = nil })),
		"retained without a subject":  valid(withItem(native, func(l *CleanupLink) { l.Subject = nil })),
		"deleted with a subject":      valid(withItem(native, func(l *CleanupLink) { l.ItemState = "deleted" })),
		"refused without a reason":    valid(withItem(native, func(l *CleanupLink) { l.ItemState = "refused"; l.Subject = nil })),
		"retained with a reason":      valid(withItem(native, func(l *CleanupLink) { l.Reason = "why" })),
		"unknown item state":          valid(withItem(native, func(l *CleanupLink) { l.ItemState = "kept"; l.Subject = nil })),
	} {
		if _, err := client.ReportControlCleanup(context.Background(), "ctl_a", report); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestCleanupReportRejectsAnAnswerForAnotherControlRevisionOrKey(t *testing.T) {
	for name, body := range map[string]string{
		"other control":   `{"control_id":"ctl_b","revision":1,"result":{},"report":{"report_key":"k","application":"applied","replayed":false}}`,
		"other revision":  `{"control_id":"ctl_a","revision":2,"result":{},"report":{"report_key":"k","application":"applied","replayed":false}}`,
		"other key":       `{"control_id":"ctl_a","revision":1,"result":{},"report":{"report_key":"other","application":"applied","replayed":false}}`,
		"unknown receipt": `{"control_id":"ctl_a","revision":1,"result":{},"report":{"report_key":"k","application":"late_evidence","replayed":false}}`,
		"missing receipt": `{"control_id":"ctl_a","revision":1,"result":{}}`,
	} {
		client := controlTestClient(t, func(int, *http.Request, string) *http.Response { return response(http.StatusOK, body) })
		report := CleanupReport{Key: "k", Revision: 1, Kind: "abandon", Outcome: "cleaned"}
		if _, err := client.ReportControlCleanup(context.Background(), "ctl_a", report); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	client := controlTestClient(t, func(int, *http.Request, string) *http.Response {
		return response(http.StatusOK, `{"control_id":"ctl_a","revision":1,"result":{},"report":{"report_key":"k","application":"duplicate","replayed":true}}`)
	})
	if application, err := client.ReportControlCleanup(context.Background(), "ctl_a", CleanupReport{Key: "k", Revision: 1, Kind: "abandon", Outcome: "cleaned"}); err != nil || application != "duplicate" {
		t.Fatalf("duplicate = %q %v", application, err)
	}
}

// An inspection is a durable cleanup attempt of its own and is reported as an
// inspection, never as a launch attempt.
func TestCleanupReportCarriesInspectionAsItsOwnResource(t *testing.T) {
	var sent string
	client := controlTestClient(t, func(_ int, _ *http.Request, body string) *http.Response {
		sent = body
		return response(http.StatusOK, `{"control_id":"ctl_a","revision":1,"result":{},"report":{"report_key":"k","application":"applied","replayed":false}}`)
	})
	report := CleanupReport{Key: "k", Revision: 1, Kind: "abandon", Outcome: "cleaned", Links: []CleanupLink{
		{Resource: "inspection", ResourceID: "res_i", Action: "stop", Disposition: "satisfied"},
		{Resource: "launch_attempt", ResourceID: "res_l", Action: "stop", Disposition: "satisfied"},
	}}
	if _, err := client.ReportControlCleanup(context.Background(), "ctl_a", report); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sent, `"resource":"inspection"`) || !strings.Contains(sent, `"resource":"launch_attempt"`) {
		t.Fatalf("body = %s", sent)
	}
}
