package teamup

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

const bindingTestMember = "mem_0123456789abcdefghjkmnpqrs"

func bindingTestClient(t *testing.T, call roundTripFunc) *Client {
	t.Helper()
	document, err := DecodeBootstrap(strings.NewReader(validBootstrap))
	if err != nil {
		t.Fatal(err)
	}
	return &Client{document: document, http: &http.Client{Transport: call}}
}

func TestBindingRegistrationWireAndReplay(t *testing.T) {
	for _, request := range []BindingRegistration{
		{EffectAuthority: EffectAuthority{CommandID: "cmd_authorized", Epoch: 2}, Mode: "new", BindingID: "binding", Origin: "spawn", CommandID: "cmd_spawn"},
		{EffectAuthority: EffectAuthority{CommandID: "cmd_authorized", Epoch: 2}, Mode: "new", BindingID: "binding", Origin: "enroll", CommandID: "cmd_enroll", Subject: &BindingSubject{"codex", "thread"}},
		{EffectAuthority: EffectAuthority{CommandID: "cmd_authorized", Epoch: 2}, Mode: "confirm", BindingID: "binding", ExpectedOrigin: "spawn"},
		{EffectAuthority: EffectAuthority{CommandID: "cmd_authorized", Epoch: 2}, Mode: "confirm", BindingID: "binding", MemberID: stringRef(bindingTestMember), ExpectedOrigin: "enroll", ExpectedMemberEpoch: epochRef(3)},
		{EffectAuthority: EffectAuthority{CommandID: "cmd_authorized", Epoch: 2}, Mode: "confirm", BindingID: "binding", ExpectedOrigin: "legacy", AllowLegacyAdoption: true},
	} {
		t.Run(request.Mode+request.Origin+stringValue(request.MemberID), func(t *testing.T) {
			client := bindingTestClient(t, func(r *http.Request) (*http.Response, error) {
				if r.Method != http.MethodPost || r.URL.Path != "/v1/managed/bindings:register" || r.Header.Get("Authorization") != "TeamupSession opaque-secret" {
					t.Fatalf("unexpected request: %s %s %v", r.Method, r.URL, r.Header)
				}
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Fatal(err)
				}
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(body, &fields); err != nil {
					t.Fatal(err)
				}
				if request.Mode == "confirm" {
					if _, exists := fields["member_id"]; !exists || len(fields) != 4 {
						t.Fatalf("confirmation must contain member_id, including null: %s", body)
					}
				} else if _, exists := fields["member_id"]; exists {
					t.Fatalf("new mode leaked confirm field: %s", body)
				}
				var authority EffectAuthority
				if err := json.Unmarshal(fields["effect_authority"], &authority); err != nil || authority != (EffectAuthority{CommandID: "cmd_authorized", Epoch: 2}) {
					t.Fatalf("registration did not carry its effect authority: %s", body)
				}
				origin := request.Origin
				if origin == "" {
					origin = request.ExpectedOrigin
				}
				linked := request.MemberID != nil
				member, epoch := "null", "null"
				if linked {
					member, epoch = `"`+bindingTestMember+`"`, "3"
				}
				return response(200, `{"binding_id":"binding","origin":"`+origin+`","linked":`+boolJSON(linked)+`,"member_id":`+member+`,"member_epoch":`+epoch+`,"replayed":true}`), nil
			})
			got, err := client.RegisterBinding(context.Background(), request)
			if err != nil || !got.Replayed || got.BindingID != request.BindingID || !sameOptionalString(got.MemberID, request.MemberID) {
				t.Fatalf("result=%+v err=%v", got, err)
			}
		})
	}
}

func TestBindingRegistrationRejectsBadRequestsBeforeHTTP(t *testing.T) {
	client := bindingTestClient(t, func(*http.Request) (*http.Response, error) { t.Fatal("invalid request reached HTTP"); return nil, nil })
	for _, request := range []BindingRegistration{
		{}, {Mode: "confirm", BindingID: " bad"}, {Mode: "confirm", BindingID: "binding", MemberID: stringRef("not-member")},
		{EffectAuthority: EffectAuthority{CommandID: "cmd_authorized", Epoch: 2}, Mode: "confirm", BindingID: "binding", Origin: "spawn"},
		{EffectAuthority: EffectAuthority{CommandID: "cmd_authorized", Epoch: 2}, Mode: "confirm", BindingID: "binding"},
		{EffectAuthority: EffectAuthority{CommandID: "cmd_authorized", Epoch: 2}, Mode: "confirm", BindingID: "binding", ExpectedOrigin: "legacy"},
		{EffectAuthority: EffectAuthority{CommandID: "cmd_authorized", Epoch: 2}, Mode: "confirm", BindingID: "binding", ExpectedOrigin: "enroll", MemberID: stringRef(bindingTestMember)},
		{EffectAuthority: EffectAuthority{CommandID: "cmd_authorized", Epoch: 2}, Mode: "confirm", BindingID: "binding", ExpectedOrigin: "spawn", AllowLegacyAdoption: true},
		{EffectAuthority: EffectAuthority{CommandID: "cmd_authorized", Epoch: 2}, Mode: "new", BindingID: "binding", Origin: "spawn", CommandID: "cmd_ok", Subject: &BindingSubject{"codex", "thread"}},
		{EffectAuthority: EffectAuthority{CommandID: "cmd_authorized", Epoch: 2}, Mode: "new", BindingID: "binding", Origin: "enroll", CommandID: "cmd_ok"},
		{EffectAuthority: EffectAuthority{CommandID: "cmd_authorized", Epoch: 2}, Mode: "new", BindingID: "binding", Origin: "enroll", CommandID: "cmd_ok", Subject: &BindingSubject{"codex", strings.Repeat("x", 1025)}},
		{EffectAuthority: EffectAuthority{CommandID: "cmd_authorized", Epoch: 2}, Mode: "new", BindingID: "binding", Origin: "enroll", CommandID: "cmd_ok", Subject: &BindingSubject{strings.Repeat("x", 129), "thread"}},
		{EffectAuthority: EffectAuthority{CommandID: "cmd_authorized", Epoch: 2}, Mode: "new", BindingID: "binding", Origin: "spawn", CommandID: "bad"},
	} {
		if _, err := client.RegisterBinding(context.Background(), request); err == nil {
			t.Fatalf("accepted %+v", request)
		}
	}
}

func TestBindingRegistrationRejectsMalformedOrDifferentSnapshots(t *testing.T) {
	base := `{"binding_id":"binding","origin":"enroll","linked":true,"member_id":"` + bindingTestMember + `","member_epoch":3,"replayed":false}`
	for name, body := range map[string]string{
		"missing": `{}`, "null": `null`, "wrong_binding": strings.Replace(base, `"binding"`, `"other"`, 1),
		"wrong_origin":           strings.Replace(base, `"enroll"`, `"other"`, 1),
		"missing_linked":         strings.Replace(base, `"linked":true,`, ``, 1),
		"missing_replayed":       strings.Replace(base, `,"replayed":false`, ``, 1),
		"missing_member":         strings.Replace(base, `"`+bindingTestMember+`"`, `null`, 1),
		"zero_epoch":             strings.Replace(base, `"member_epoch":3`, `"member_epoch":0`, 1),
		"unlinked_with_identity": strings.Replace(base, `"linked":true`, `"linked":false`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			client := bindingTestClient(t, func(*http.Request) (*http.Response, error) { return response(200, body), nil })
			if _, err := client.RegisterBinding(context.Background(), BindingRegistration{EffectAuthority: EffectAuthority{CommandID: "cmd_authorized", Epoch: 2}, Mode: "confirm", BindingID: "binding", ExpectedOrigin: "enroll", ExpectedMemberEpoch: epochRef(3), MemberID: stringRef(bindingTestMember)}); err == nil {
				t.Fatalf("accepted malformed/different snapshot: %s", body)
			}
		})
	}
}

func TestBindingConfirmationRequiresNullableFieldsAndExactMember(t *testing.T) {
	for _, body := range []string{
		`{"binding_id":"binding","origin":"legacy","linked":false,"replayed":false}`,
		`{"binding_id":"binding","origin":"legacy","linked":false,"member_id":null,"replayed":false}`,
		`{"binding_id":"binding","origin":"legacy","linked":false,"member_epoch":null,"replayed":false}`,
		`{"binding_id":"binding","origin":"legacy","linked":true,"member_id":"` + bindingTestMember + `","member_epoch":1,"replayed":false}`,
	} {
		client := bindingTestClient(t, func(*http.Request) (*http.Response, error) { return response(200, body), nil })
		if _, err := client.RegisterBinding(context.Background(), BindingRegistration{EffectAuthority: EffectAuthority{CommandID: "cmd_authorized", Epoch: 2}, Mode: "confirm", BindingID: "binding", ExpectedOrigin: "legacy", AllowLegacyAdoption: true}); err == nil {
			t.Fatalf("accepted missing nullable fields or unexpected member: %s", body)
		}
	}
}

func TestBindingRegistrationPreservesCoreRefusal(t *testing.T) {
	client := bindingTestClient(t, func(*http.Request) (*http.Response, error) {
		return response(409, `{"error":{"code":"member_dismissed","message":"dismissed"}}`), nil
	})
	_, err := client.RegisterBinding(context.Background(), BindingRegistration{EffectAuthority: EffectAuthority{CommandID: "cmd_authorized", Epoch: 2}, Mode: "confirm", BindingID: "binding", ExpectedOrigin: "enroll", ExpectedMemberEpoch: epochRef(3), MemberID: stringRef(bindingTestMember)})
	var refusal *ResponseError
	if !errors.As(err, &refusal) || refusal.Code != "member_dismissed" {
		t.Fatalf("refusal=%v", err)
	}
}

func stringRef(value string) *string { return &value }
func epochRef(value int64) *int64    { return &value }

func TestBindingConfirmationRejectsChangedEpochAndLegacyAdoption(t *testing.T) {
	for _, tc := range []struct {
		name    string
		request BindingRegistration
		body    string
	}{
		{"changed_epoch", BindingRegistration{EffectAuthority: EffectAuthority{CommandID: "cmd_authorized", Epoch: 2}, Mode: "confirm", BindingID: "binding", ExpectedOrigin: "enroll", MemberID: stringRef(bindingTestMember), ExpectedMemberEpoch: epochRef(3)}, `{"binding_id":"binding","origin":"enroll","linked":true,"member_id":"` + bindingTestMember + `","member_epoch":4,"replayed":false}`},
		{"modern_unlinked_adopted", BindingRegistration{EffectAuthority: EffectAuthority{CommandID: "cmd_authorized", Epoch: 2}, Mode: "confirm", BindingID: "binding", ExpectedOrigin: "spawn"}, `{"binding_id":"binding","origin":"legacy","linked":false,"member_id":null,"member_epoch":null,"replayed":false}`},
		{"linked_spawn", BindingRegistration{EffectAuthority: EffectAuthority{CommandID: "cmd_authorized", Epoch: 2}, Mode: "new", BindingID: "binding", Origin: "spawn", CommandID: "cmd_spawn"}, `{"binding_id":"binding","origin":"spawn","linked":true,"member_id":"` + bindingTestMember + `","member_epoch":3,"replayed":false}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := bindingTestClient(t, func(*http.Request) (*http.Response, error) { return response(200, tc.body), nil })
			if _, err := client.RegisterBinding(context.Background(), tc.request); err == nil {
				t.Fatal("accepted different incarnation")
			}
		})
	}
}
func stringValue(value *string) string {
	if value == nil {
		return "null"
	}
	return *value
}
func boolJSON(value bool) string {
	if value {
		return "true"
	}
	return "false"
}

// The core refuses a registration or confirmation without an effect
// authority, so the client never sends one.
func TestBindingRegistrationRequiresAnEffectAuthority(t *testing.T) {
	client := bindingTestClient(t, func(*http.Request) (*http.Response, error) {
		t.Fatal("a request without authority reached the core")
		return nil, nil
	})
	for _, authority := range []EffectAuthority{{}, {CommandID: "cmd_a"}, {CommandID: "cmd_a", Epoch: 0}, {Epoch: 1}, {CommandID: "not a command", Epoch: 1}} {
		for _, request := range []BindingRegistration{
			{Mode: "new", BindingID: "binding", Origin: "spawn", CommandID: "cmd_spawn", EffectAuthority: authority},
			{Mode: "confirm", BindingID: "binding", ExpectedOrigin: "spawn", EffectAuthority: authority},
		} {
			if _, err := client.RegisterBinding(context.Background(), request); err == nil {
				t.Fatalf("accepted %+v", request)
			}
		}
	}
}
