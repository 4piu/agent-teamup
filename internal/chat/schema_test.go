package chat

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestCanonicalJSONObjectPreservesExactNumbersAndEquivalentReplay(t *testing.T) {
	first := json.RawMessage(`{"z":[1.00,{"amount":9007199254740993,"tiny":0.00000000000000000001}],"a":-0}`)
	second := json.RawMessage(`{"a":0.0,"z":[1e0,{"tiny":1e-20,"amount":9007199254740993.0}]}`)
	a, err := canonicalJSONObject(first, 1024, false)
	if err != nil {
		t.Fatal(err)
	}
	b, err := canonicalJSONObject(second, 1024, false)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Fatalf("equivalent provenance differs: %s != %s", a, b)
	}
	different, err := canonicalJSONObject(json.RawMessage(`{"a":0,"z":[1,{"amount":9007199254740992,"tiny":1e-20}]}`), 1024, false)
	if err != nil || bytes.Equal(a, different) {
		t.Fatalf("distinct large integer lost precision: %s, %v", different, err)
	}
}

func TestCanonicalJSONObjectRejectsMalformedNonObjectAndOversizedEvidence(t *testing.T) {
	for _, source := range []string{"null", "[]", "true", "1", `"text"`, "{", `{"a":NaN}`, `{} {}`, `{} trailing`} {
		t.Run(source, func(t *testing.T) {
			if _, err := canonicalJSONObject(json.RawMessage(source), 1024, false); err == nil {
				t.Fatalf("invalid object accepted: %q", source)
			}
		})
	}
	if _, err := canonicalJSONObject(json.RawMessage(`{"value":"`+strings.Repeat("x", 64)+`"}`), 64, false); err == nil {
		t.Fatal("oversized evidence accepted")
	}
	for _, defaultEmpty := range []bool{false, true} {
		got, err := canonicalJSONObject(nil, 64, defaultEmpty)
		if err != nil || (defaultEmpty && string(got) != "{}") || (!defaultEmpty && got != nil) {
			t.Fatalf("omitted object with default=%t: %s, %v", defaultEmpty, got, err)
		}
	}
	if got, err := canonicalJSONObject(json.RawMessage(" {} \n"), 64, false); err != nil || string(got) != "{}" {
		t.Fatalf("empty object canonicalization = %s, %v", got, err)
	}
}

func TestInputFinishAssertionValidatesOutcomeBoundaryAndPriorityProof(t *testing.T) {
	reason := &Reason{Code: "native_busy", Summary: "Native input was not applied"}
	valid := []FinishDeliveryInputRequest{
		{ExpectedRevision: 1, Outcome: "succeeded", Boundary: "accepted"},
		{ExpectedRevision: 1, Outcome: "succeeded", Boundary: "native_queue"},
		{ExpectedRevision: 1, Outcome: "failed", Boundary: "no_input_effect", Reason: reason},
		{ExpectedRevision: 1, Outcome: "deferred", Boundary: "no_input_effect", Reason: reason},
		{ExpectedRevision: 1, Outcome: "outcome_unknown", Boundary: "unknown", Reason: reason},
		{ExpectedRevision: 1, Outcome: "succeeded", Boundary: "steered", PriorityResult: &PriorityResult{Action: "steer", Outcome: "applied"}},
		{ExpectedRevision: 1, Outcome: "succeeded", Boundary: "interrupted_and_accepted", PriorityResult: &PriorityResult{Action: "interrupt", Outcome: "applied"}},
		{ExpectedRevision: 1, Outcome: "succeeded", Boundary: "native_queue", PriorityResult: &PriorityResult{Action: "interrupt", Outcome: "applied"}},
		{ExpectedRevision: 1, Outcome: "deferred", Boundary: "no_input_effect", Reason: reason, PriorityResult: &PriorityResult{Action: "interrupt", Outcome: "applied"}},
		{ExpectedRevision: 1, Outcome: "outcome_unknown", Boundary: "unknown", Reason: reason, PriorityResult: &PriorityResult{Action: "steer", Outcome: "unknown"}},
		{ExpectedRevision: 1, Outcome: "succeeded", Boundary: "accepted", PriorityResult: &PriorityResult{Action: "none", Outcome: "not_attempted"}},
	}
	for _, request := range valid {
		if _, err := prepareInputFinish(request); err != nil {
			t.Errorf("valid receipt %#v: %v", request, err)
		}
	}
	invalid := []FinishDeliveryInputRequest{
		{Outcome: "succeeded", Boundary: "accepted"},
		{ExpectedRevision: 1, Outcome: "succeeded", Boundary: "no_input_effect"},
		{ExpectedRevision: 1, Outcome: "failed", Boundary: "accepted", Reason: reason},
		{ExpectedRevision: 1, Outcome: "deferred", Boundary: "no_input_effect"},
		{ExpectedRevision: 1, Outcome: "outcome_unknown", Boundary: "no_input_effect", Reason: reason},
		{ExpectedRevision: 1, Outcome: "succeeded", Boundary: "steered"},
		{ExpectedRevision: 1, Outcome: "succeeded", Boundary: "interrupted_and_accepted", PriorityResult: &PriorityResult{Action: "steer", Outcome: "applied"}},
		{ExpectedRevision: 1, Outcome: "succeeded", Boundary: "accepted", PriorityResult: &PriorityResult{Action: "steer", Outcome: "applied"}},
		{ExpectedRevision: 1, Outcome: "succeeded", Boundary: "accepted", PriorityResult: &PriorityResult{Action: "interrupt", Outcome: "applied"}},
		{ExpectedRevision: 1, Outcome: "succeeded", Boundary: "accepted", PriorityResult: &PriorityResult{Action: "interrupt", Outcome: "unknown"}},
		{ExpectedRevision: 1, Outcome: "succeeded", Boundary: "accepted", PriorityResult: &PriorityResult{Action: "none", Outcome: "applied"}},
		{ExpectedRevision: 1, Outcome: "failed", Boundary: "no_input_effect", Reason: &Reason{Code: "invalid code", Summary: "Bad code"}},
		{ExpectedRevision: 1, Outcome: "failed", Boundary: "no_input_effect", Reason: &Reason{Code: "native_failed", Summary: strings.Repeat("x", 513)}},
	}
	empty, oversized := "", strings.Repeat("x", 513)
	invalid = append(invalid,
		FinishDeliveryInputRequest{ExpectedRevision: 1, Outcome: "succeeded", Boundary: "accepted", NativeCorrelation: &empty},
		FinishDeliveryInputRequest{ExpectedRevision: 1, Outcome: "succeeded", Boundary: "accepted", NativeCorrelation: &oversized})
	for _, request := range invalid {
		if _, err := prepareInputFinish(request); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("invalid receipt %#v: %v", request, err)
		}
	}
}

func TestInputFinishAssertionCanonicalizesRetryTimeWithoutMutatingCaller(t *testing.T) {
	local := time.Date(2026, 1, 2, 3, 4, 5, 0, time.FixedZone("offset", 3600))
	utc := local.UTC()
	reason := &Reason{Code: "native_busy", Summary: "Try again", RetryAt: &local}
	first := FinishDeliveryInputRequest{ExpectedRevision: 1, Outcome: "deferred", Boundary: "no_input_effect", Reason: reason}
	second := first
	second.Reason = &Reason{Code: reason.Code, Summary: reason.Summary, RetryAt: &utc}
	a, err := prepareInputFinish(first)
	if err != nil {
		t.Fatal(err)
	}
	b, err := prepareInputFinish(second)
	if err != nil || !bytes.Equal(a, b) {
		t.Fatalf("equivalent retry assertion differs: %s, %s, %v", a, b, err)
	}
	if first.Reason != reason || reason.RetryAt != &local || reason.RetryAt.Location() != local.Location() {
		t.Fatal("canonicalization mutated caller receipt")
	}
}
