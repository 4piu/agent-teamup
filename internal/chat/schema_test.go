package chat

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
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
