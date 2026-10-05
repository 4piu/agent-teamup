package connectorchat

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

const verifiedSubject = "123e4567-e89b-12d3-a456-426614174000"

func TestVerifySuppliedSubject(t *testing.T) {
	ptr := func(value string) *string { return &value }
	for _, test := range []struct {
		name     string
		verified string
		supplied *string
		want     error
	}{
		{"omitted", verifiedSubject, nil, nil},
		{"match", verifiedSubject, ptr(verifiedSubject), nil},
		{"mismatch", verifiedSubject, ptr("123e4567-e89b-12d3-a456-426614174999"), ErrSubjectMismatch},
		{"case differs (no canonicalization)", verifiedSubject, ptr(strings.ToUpper(verifiedSubject)), ErrSubjectMismatch},
		{"verified missing, omitted", "", nil, ErrSubjectNotVerified},
		{"verified missing, supplied", "", ptr(verifiedSubject), ErrSubjectNotVerified},
		{"explicit empty", verifiedSubject, ptr(""), ErrInvalidSuppliedSubject},
		{"surrounding whitespace (no trimming)", verifiedSubject, ptr(" " + verifiedSubject), ErrInvalidSuppliedSubject},
		{"oversized", verifiedSubject, ptr(strings.Repeat("a", 129)), ErrInvalidSuppliedSubject},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := VerifySuppliedSubject(test.verified, test.supplied)
			if test.want == nil {
				if err != nil || got != test.verified {
					t.Fatalf("= %q, %v", got, err)
				}
				return
			}
			if !errors.Is(err, test.want) || got != "" {
				t.Fatalf("= %q, %v; want %v", got, err, test.want)
			}
		})
	}
}

// End to end from the JSON the model sends: omission and explicit null both
// mean "no claim"; empty and mismatched values are refused.
func TestJoinRequestJSONThroughVerification(t *testing.T) {
	for raw, want := range map[string]error{
		`{"idempotency_key":"j1"}`:                                        nil,
		`{"idempotency_key":"j1","session_id":null}`:                      nil,
		`{"idempotency_key":"j1","session_id":"` + verifiedSubject + `"}`: nil,
		`{"idempotency_key":"j1","session_id":""}`:                        ErrInvalidSuppliedSubject,
		`{"idempotency_key":"j1","session_id":"other"}`:                   ErrSubjectMismatch,
	} {
		var request JoinRequest
		if err := json.Unmarshal([]byte(raw), &request); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		if err := ValidateJoinKey(request.IdempotencyKey); err != nil {
			t.Fatalf("%s: key %v", raw, err)
		}
		_, err := VerifySuppliedSubject(verifiedSubject, request.SessionID)
		if (want == nil && err != nil) || (want != nil && !errors.Is(err, want)) {
			t.Fatalf("%s: %v, want %v", raw, err, want)
		}
	}
}

func TestValidateJoinKey(t *testing.T) {
	for _, key := range []string{"j1", "A.b_c~d-9", strings.Repeat("k", 128)} {
		if err := ValidateJoinKey(key); err != nil {
			t.Errorf("%q rejected: %v", key, err)
		}
	}
	for _, key := range []string{"", "bad key", "slash/no", strings.Repeat("k", 129), "ünicode"} {
		if err := ValidateJoinKey(key); !errors.Is(err, ErrInvalidJoinKey) {
			t.Errorf("%q accepted: %v", key, err)
		}
	}
}
