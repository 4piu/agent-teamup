package operations

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

const (
	testBinding = "bnd_0123456789abcdef0123456789abcdef"
	testCommand = "cmd_0123456789abcdefghjkmnpqrs"
)

func TestStrictInputsAndCanonicalDigest(t *testing.T) {
	first, firstDigest, err := DecodeSpawn(json.RawMessage(`{"profile_id":"default"}`))
	if err != nil || first.ProfileID != "default" {
		t.Fatalf("spawn=%+v digest=%q err=%v", first, firstDigest, err)
	}
	_, secondDigest, err := DecodeSpawn(json.RawMessage("{\n  \"profile_id\": \"default\"\n}"))
	if err != nil || secondDigest != firstDigest {
		t.Fatalf("canonical digest %q != %q: %v", secondDigest, firstDigest, err)
	}
	for _, raw := range []string{`{}`, `{"profile_id":"Default"}`, `{"profile_id":"default","extra":true}`, `{"profile_id":"default","profile_id":"other"}`, `{"profile_id":"default"}{}`} {
		if _, _, err := DecodeSpawn(json.RawMessage(raw)); err == nil {
			t.Fatalf("accepted invalid spawn %s", raw)
		}
	}

	listed, _, err := DecodeList(json.RawMessage(`{}`))
	if err != nil || listed.Limit != DefaultListLimit {
		t.Fatalf("list=%+v err=%v", listed, err)
	}
	if _, _, err = DecodeList(json.RawMessage(`{"limit":101}`)); err == nil {
		t.Fatal("accepted oversized list")
	}
}

func TestInspectAndMutationBounds(t *testing.T) {
	if _, _, err := DecodeInspect(json.RawMessage(`{"binding_id":"` + testBinding + `"}`)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := DecodeInspect(json.RawMessage(`{"origin_command_id":"` + testCommand + `"}`)); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{
		`{}`,
		`{"binding_id":"` + testBinding + `","origin_command_id":"` + testCommand + `"}`,
		`{"binding_id":"bad"}`,
	} {
		if _, _, err := DecodeInspect(json.RawMessage(raw)); err == nil {
			t.Fatalf("accepted inspect %s", raw)
		}
	}
	if _, _, err := DecodeMutation(json.RawMessage(`{"binding_id":"` + testBinding + `","expected_revision":1}`)); err != nil {
		t.Fatal(err)
	}
	for _, revision := range []string{"0", "9007199254740992", "1.5"} {
		if _, _, err := DecodeMutation(json.RawMessage(`{"binding_id":"` + testBinding + `","expected_revision":` + revision + `}`)); err == nil {
			t.Fatalf("accepted revision %s", revision)
		}
	}
}

func TestOpaqueCursorRoundTripAndRejection(t *testing.T) {
	encoded, err := EncodeCursor(testBinding)
	if err != nil || encoded == testBinding || strings.Contains(encoded, "=") {
		t.Fatalf("cursor=%q err=%v", encoded, err)
	}
	after, err := DecodeCursor(encoded)
	if err != nil || after != testBinding {
		t.Fatalf("after=%q err=%v", after, err)
	}
	if after, err = DecodeCursor(""); err != nil || after != "" {
		t.Fatalf("empty cursor=%q err=%v", after, err)
	}
	for _, value := range []string{"%%%", base64Cursor(t, map[string]any{"v": 2, "after": testBinding}), base64Cursor(t, map[string]any{"v": 1, "after": "bad"}), strings.Repeat("a", MaximumCursorBytes+1)} {
		if _, err := DecodeCursor(value); err == nil {
			t.Fatalf("accepted cursor %q", value)
		}
	}
}

func base64Cursor(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(data)
}
