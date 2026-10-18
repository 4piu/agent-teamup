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
	first, firstDigest, err := DecodeSpawn(json.RawMessage(`{"harness_id":"codex","profile_id":"default"}`))
	if err != nil || first.HarnessID != "codex" || first.ProfileID != "default" {
		t.Fatalf("spawn=%+v digest=%q err=%v", first, firstDigest, err)
	}
	_, secondDigest, err := DecodeSpawn(json.RawMessage("{\n  \"profile_id\": \"default\", \"harness_id\": \"codex\"\n}"))
	if err != nil || secondDigest != firstDigest {
		t.Fatalf("canonical digest %q != %q: %v", secondDigest, firstDigest, err)
	}
	for _, raw := range []string{`{}`, `{"harness_id":"codex","profile_id":"Default"}`, `{"harness_id":"codex","extra":true}`, `{"harness_id":"codex","harness_id":"claude"}`, `{"harness_id":"codex"}{}`, `{"harness_id":"cursor"}`, `{"harness_id":"codex","model":null}`} {
		if _, _, err := DecodeSpawn(json.RawMessage(raw)); err == nil {
			t.Fatalf("accepted invalid spawn %s", raw)
		}
	}
	model, effort := "luna", "low"
	selected, _, err := DecodeSpawn(json.RawMessage(`{"harness_id":"codex","model":"luna","reasoning_effort":"low"}`))
	if err != nil || selected.Model == nil || *selected.Model != model || selected.ReasoningEffort == nil || *selected.ReasoningEffort != effort || selected.ProfileID != "" {
		t.Fatalf("direct spawn=%+v err=%v", selected, err)
	}
	for _, raw := range []string{`{"harness_id":"codex","reasoning_effort":null}`, `{"harness_id":"codex","profile_id":null}`, `{"harness_id":"codex","model":""}`, `{"harness_id":"codex","model":" luna"}`, `{"harness_id":"codex","reasoning_effort":"` + strings.Repeat("x", 65) + `"}`} {
		if _, _, err := DecodeSpawn(json.RawMessage(raw)); err == nil {
			t.Fatalf("accepted invalid direct spawn %s", raw)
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

func TestDecodeEnrollStrict(t *testing.T) {
	reference := "00000000-0000-7000-8000-000000000002"
	input, digest, err := DecodeEnroll(json.RawMessage(`{"harness_id":"codex","profile_id":"default","native_conversation_id":"` + reference + `"}`))
	if err != nil || input.HarnessID != "codex" || input.ProfileID != "default" || input.NativeConversationID != reference || len(digest) != 64 {
		t.Fatalf("input=%+v digest=%q err=%v", input, digest, err)
	}
	for _, raw := range []string{
		`{}`,
		`{"harness_id":"codex","profile_id":"Default","native_conversation_id":"` + reference + `"}`,
		`{"harness_id":"codex","native_conversation_id":""}`,
		`{"harness_id":"codex","native_conversation_id":" bad"}`,
		`{"harness_id":"codex","native_conversation_id":"` + strings.Repeat("a", 257) + `"}`,
		`{"harness_id":"codex","native_conversation_id":"` + reference + `","native_conversation_id":"secret"}`,
	} {
		if _, _, err := DecodeEnroll(json.RawMessage(raw)); err == nil {
			t.Fatalf("invalid enrollment accepted: %s", raw)
		}
	}
}

func TestDecodeSpawnOptionsStrict(t *testing.T) {
	all, _, err := DecodeSpawnOptions(json.RawMessage(`{}`))
	if err != nil || all.HarnessID != "" {
		t.Fatalf("all spawn options=%+v err=%v", all, err)
	}
	filtered, _, err := DecodeSpawnOptions(json.RawMessage(`{"harness_id":"copilot"}`))
	if err != nil || filtered.HarnessID != "copilot" {
		t.Fatalf("filtered spawn options=%+v err=%v", filtered, err)
	}
	for _, raw := range []string{`{"harness_id":null}`, `{"harness_id":"cursor"}`, `{"harness_id":"codex","extra":true}`, `{"harness_id":"codex","harness_id":"claude"}`} {
		if _, _, err := DecodeSpawnOptions(json.RawMessage(raw)); err == nil {
			t.Fatalf("accepted invalid spawn-options input %s", raw)
		}
	}
}

func TestDecodeEnrollCandidatesStrict(t *testing.T) {
	first, _, err := DecodeEnrollCandidates(json.RawMessage(`{"harness_id":"codex"}`))
	if err != nil || first.HarnessID != "codex" || first.Cursor != nil {
		t.Fatalf("first page=%+v err=%v", first, err)
	}
	next, _, err := DecodeEnrollCandidates(json.RawMessage(`{"harness_id":"opencode","cursor":"opaque native cursor"}`))
	if err != nil || next.Cursor == nil || *next.Cursor != "opaque native cursor" {
		t.Fatalf("next page=%+v err=%v", next, err)
	}
	if _, _, err := DecodeEnrollCandidates(json.RawMessage(`{"harness_id":"claude"}`)); err == nil {
		t.Fatal("claude has no listing and must not be accepted")
	}
	for _, raw := range []string{
		`{}`, `{"harness_id":"claude"}`, `{"harness_id":"codex","cursor":null}`, `{"harness_id":"codex","cursor":""}`,
		`{"harness_id":"codex","extra":true}`, `{"harness_id":"codex","cursor":"` + strings.Repeat("c", MaximumArgumentsBytes) + `"}`,
	} {
		if _, _, err := DecodeEnrollCandidates(json.RawMessage(raw)); err == nil {
			t.Fatalf("accepted invalid enroll-candidates input %.80s", raw)
		}
	}
	if !EnrollCandidatesInputFits("codex", strings.Repeat("c", MaximumArgumentsBytes-64)) || EnrollCandidatesInputFits("codex", strings.Repeat("c", MaximumArgumentsBytes)) {
		t.Fatal("cursor fit does not follow the arguments limit")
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

func TestConfigureInputsAreStrictAndBounded(t *testing.T) {
	options, _, err := DecodeConfigureOptions(json.RawMessage(`{"binding_id":"` + testBinding + `"}`))
	if err != nil || options.BindingID != testBinding {
		t.Fatalf("options=%+v err=%v", options, err)
	}
	for _, raw := range []string{`{}`, `{"binding_id":"bad"}`, `{"binding_id":"` + testBinding + `","extra":true}`} {
		if _, _, err := DecodeConfigureOptions(json.RawMessage(raw)); err == nil {
			t.Fatalf("accepted invalid options %s", raw)
		}
	}

	configured, _, err := DecodeConfigure(json.RawMessage(`{"binding_id":"` + testBinding + `","expected_revision":2,"model":"gpt-5.6-luna","reasoning_effort":"low"}`))
	if err != nil || configured.Model == nil || *configured.Model != "gpt-5.6-luna" || configured.ReasoningEffort == nil || *configured.ReasoningEffort != "low" {
		t.Fatalf("configure=%+v err=%v", configured, err)
	}
	if value, _, err := DecodeConfigure(json.RawMessage(`{"binding_id":"` + testBinding + `","expected_revision":2,"model":"gpt-5.6-luna"}`)); err != nil || value.ReasoningEffort != nil {
		t.Fatalf("partial configure=%+v err=%v", value, err)
	}
	for _, raw := range []string{
		`{"binding_id":"` + testBinding + `","expected_revision":2}`,
		`{"binding_id":"` + testBinding + `","expected_revision":2,"model":null}`,
		`{"binding_id":"` + testBinding + `","expected_revision":2,"model":""}`,
		`{"binding_id":"` + testBinding + `","expected_revision":2,"model":" luna"}`,
		`{"binding_id":"` + testBinding + `","expected_revision":2,"reasoning_effort":"` + strings.Repeat("x", 65) + `"}`,
		`{"binding_id":"` + testBinding + `","expected_revision":2,"model":"luna","extra":true}`,
	} {
		if _, _, err := DecodeConfigure(json.RawMessage(raw)); err == nil {
			t.Fatalf("accepted invalid configure %s", raw)
		}
	}
	maximumBinding := "bnd_" + strings.Repeat("a", 124)
	if _, _, err := DecodeConfigureOptions(json.RawMessage(`{"binding_id":"` + maximumBinding + `"}`)); err != nil {
		t.Fatalf("rejected 128-byte binding ID: %v", err)
	}
	oversizedBinding := "bnd_" + strings.Repeat("a", 125)
	if _, _, err := DecodeConfigureOptions(json.RawMessage(`{"binding_id":"` + oversizedBinding + `"}`)); err == nil {
		t.Fatal("accepted 129-byte binding ID")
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

func TestMemberDetailsAreCheckedBeforeLaunch(t *testing.T) {
	long := strings.Repeat("é", 65) // 130 bytes, 65 characters
	for _, raw := range []string{
		`{"harness_id":"codex","display_name":""}`,
		`{"harness_id":"codex","display_name":"   "}`,
		`{"harness_id":"codex","display_name":"` + long + `"}`,
		`{"harness_id":"codex","display_name":null}`,
		`{"harness_id":"codex","description":"` + strings.Repeat("x", 4097) + `"}`,
	} {
		if _, _, err := DecodeSpawn(json.RawMessage(raw)); err == nil {
			t.Fatalf("spawn accepted %.80s", raw)
		}
		enroll := strings.Replace(raw, `{"harness_id":"codex"`, `{"harness_id":"codex","native_conversation_id":"019a3f12-0000-7000-8000-000000000001"`, 1)
		if _, _, err := DecodeEnroll(json.RawMessage(enroll)); err == nil {
			t.Fatalf("enroll accepted %.80s", enroll)
		}
	}
	input, _, err := DecodeSpawn(json.RawMessage(`{"harness_id":"codex","display_name":"` + strings.Repeat("é", 64) + `","description":"` + strings.Repeat("x", 4096) + `"}`))
	if err != nil || input.DisplayName == nil || len(*input.DisplayName) != 128 || input.Description == nil {
		t.Fatalf("limits are inclusive: %+v err=%v", input, err)
	}
}

// A message's text may be as long as the project's limit, and the arguments
// bound follows from it: at the limit and even with every byte escaped it is
// read, and one byte over is refused.
func TestDecodeMessageTakesTheConfiguredLimitAndNotOneByteMore(t *testing.T) {
	const bindingID = "bnd_00000000000000000000000000"
	for _, limit := range []int64{1024, 16384, 1 << 20} {
		for name, unit := range map[string]string{"plain": "x", "escaped": `\u0001`} {
			build := func(count int64) json.RawMessage {
				return json.RawMessage(`{"binding_id":"` + bindingID + `","text":"` + strings.Repeat(unit, int(count)) + `","idempotency_key":"k"}`)
			}
			input, _, err := DecodeMessage(build(limit), limit)
			if err != nil || int64(len(input.Text)) != limit {
				t.Fatalf("%d %s at the limit: %v", limit, name, err)
			}
			if _, _, err := DecodeMessage(build(limit+1), limit); err == nil {
				t.Fatalf("%d %s one byte over was accepted", limit, name)
			}
		}
	}
}
