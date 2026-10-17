package teamup

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestControlOwnerWireRetainsExactClaimAndReleaseAuthority(t *testing.T) {
	document, err := DecodeBootstrap(strings.NewReader(validBootstrap))
	if err != nil {
		t.Fatal(err)
	}
	owner := ControlOwner{ControlMode: "managed", ServiceID: document.ServiceID, EnablementRevision: 4, BindingID: "bnd_exact", AcquisitionID: "cmd_acquire/9", Revision: 3}
	steps := 0
	client := &Client{document: document, http: &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		steps++
		if request.Method != http.MethodPost || request.Header.Get("Authorization") != "TeamupSession opaque-secret" {
			t.Fatalf("wrong service authority: %s %s", request.Method, request.Header.Get("Authorization"))
		}
		var body map[string]any
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		switch steps {
		case 1:
			if request.URL.Path != "/v1/managed/control-owners:inspect" || len(body) != 2 || body["subject_namespace"] != "codex" || body["subject_value"] != "exact-thread" {
				t.Fatalf("inspect: %s %+v", request.URL.Path, body)
			}
			return response(http.StatusOK, `{"member_id":"","member_epoch":null,"owner":null}`), nil
		case 2, 3:
			if request.URL.Path != "/v1/managed/control-owners:claim" || len(body) != 8 || body["effect_authority"] == nil || body["binding_id"] != owner.BindingID || body["acquisition_id"] != owner.AcquisitionID || body["expected_revision"] != float64(2) || body["description"] != nil {
				t.Fatalf("claim changed immutable acquisition: %s %+v", request.URL.Path, body)
			}
		case 4:
			if request.URL.Path != "/v1/managed/control-owners:release" || len(body) != 6 || body["member_id"] != "mem_exact" || body["service_id"] != owner.ServiceID || body["enablement_revision"] != float64(owner.EnablementRevision) || body["binding_id"] != owner.BindingID || body["acquisition_id"] != owner.AcquisitionID || body["revision"] != float64(owner.Revision) {
				t.Fatalf("release was not captured tuple: %s %+v", request.URL.Path, body)
			}
			owner.ControlMode = "byoc"
		default:
			t.Fatal("unexpected owner request")
		}
		epoch := int64(4)
		encoded, err := json.Marshal(ControlOwnerResult{MemberID: "mem_exact", MemberEpoch: &epoch, Owner: &owner})
		if err != nil {
			t.Fatal(err)
		}
		return response(http.StatusOK, string(encoded)), nil
	})}}
	if result, err := client.InspectControlOwner(context.Background(), "codex", "exact-thread"); err != nil || result.MemberID != "" || result.Owner != nil {
		t.Fatalf("absent owner: %+v err=%v", result, err)
	}
	claim := ClaimControlOwnerRequest{SubjectNamespace: "codex", SubjectValue: "exact-thread", DisplayName: "Codex", BindingID: owner.BindingID, AcquisitionID: owner.AcquisitionID, ExpectedRevision: 2,
		EffectAuthority: EffectAuthority{CommandID: "cmd_exact_claim", Epoch: 3}}
	first, err := client.ClaimControlOwner(context.Background(), claim)
	if err != nil {
		t.Fatal(err)
	}
	if replay, err := client.ClaimControlOwner(context.Background(), claim); err != nil || *replay.Owner != *first.Owner {
		t.Fatalf("claim replay changed owner: %+v err=%v", replay, err)
	}
	if released, err := client.ReleaseControlOwner(context.Background(), first.MemberID, *first.Owner); err != nil || released.Owner.ControlMode != "byoc" || released.Owner.Revision != first.Owner.Revision {
		t.Fatalf("release changed revision: %+v err=%v", released, err)
	}
}

func TestControlClaimRejectsDifferentReturnedAcquisition(t *testing.T) {
	document, err := DecodeBootstrap(strings.NewReader(validBootstrap))
	if err != nil {
		t.Fatal(err)
	}
	client := &Client{document: document, http: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		epoch := int64(1)
		encoded, _ := json.Marshal(ControlOwnerResult{MemberID: "mem_exact", MemberEpoch: &epoch, Owner: &ControlOwner{ControlMode: "managed", ServiceID: document.ServiceID, EnablementRevision: 1, BindingID: "bnd_exact", AcquisitionID: "cmd_newer/3", Revision: 2}})
		return response(http.StatusOK, string(encoded)), nil
	})}}
	if _, err := client.ClaimControlOwner(context.Background(), ClaimControlOwnerRequest{SubjectNamespace: "codex", SubjectValue: "exact-thread", DisplayName: "Codex", BindingID: "bnd_exact", AcquisitionID: "cmd_original/2", ExpectedRevision: 1,
		EffectAuthority: EffectAuthority{CommandID: "cmd_original", Epoch: 1}}); err == nil {
		t.Fatal("accepted another acquisition's ownership receipt")
	}
}

func TestControlOwnerResponseRequiresTheExactNullableEpoch(t *testing.T) {
	document, err := DecodeBootstrap(strings.NewReader(validBootstrap))
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{
		`{"member_id":"mem_exact","owner":null}`,
		`{"member_id":"mem_exact","member_epoch":null,"owner":null}`,
		`{"member_id":"mem_exact","member_epoch":0,"owner":null}`,
		`{"member_id":"mem_exact","member_epoch":-1,"owner":null}`,
		`{"member_id":"","member_epoch":1,"owner":null}`,
		`{"member_id":"mem_exact","member_epoch":"1","owner":null}`,
	} {
		client := &Client{document: document, http: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return response(http.StatusOK, body), nil })}}
		if _, err := client.InspectControlOwner(context.Background(), "codex", "exact-thread"); err == nil {
			t.Fatalf("accepted invalid incarnation: %s", body)
		}
	}
}

func TestControlClaimRequiresAnEffectAuthority(t *testing.T) {
	document, err := DecodeBootstrap(strings.NewReader(validBootstrap))
	if err != nil {
		t.Fatal(err)
	}
	client := &Client{document: document, http: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("a claim without authority reached the core")
		return nil, nil
	})}}
	if _, err := client.ClaimControlOwner(context.Background(), ClaimControlOwnerRequest{SubjectNamespace: "codex", SubjectValue: "exact-thread", DisplayName: "Codex", BindingID: "bnd_exact", AcquisitionID: "cmd_original/2", ExpectedRevision: 1}); err == nil {
		t.Fatal("accepted a claim with no effect authority")
	}
}
