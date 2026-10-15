package copilotbridge

import (
	"encoding/json"
	"strings"
	"testing"
)

// The bridge's send mirror carries agent mentions unchanged, and refuses
// null, unknown fields (the raw span form) and an occurrence below 1.
func TestMentionMirrorDecodesStrictly(t *testing.T) {
	send := func(mention string) string {
		return `{"idempotency_key":"k","channel_id":"chn_global","recipient_member_ids":["mem_other"],"text":"hi @Sam","mentions":[` + mention + `]}`
	}
	for _, mention := range []string{
		`{"start":3,"length":4,"kind":"member","id":"mem_other"}`,
		`{"text":"@Sam","member_id":null}`,
		`{"text":"@Sam","occurrence":0,"member_id":"mem_other"}`,
		`null`,
	} {
		var input sendInput
		if err := json.Unmarshal([]byte(send(mention)), &input); err == nil {
			t.Errorf("accepted %s", mention)
		}
	}
	base := `{"idempotency_key":"k","channel_id":"chn_global","recipient_member_ids":["mem_other"],"text":"hi"`
	var refused sendInput
	if err := json.Unmarshal([]byte(base+`,"mentions":null}`), &refused); err == nil {
		t.Error("accepted a null mentions list")
	}
	for _, plain := range []string{base + `}`, base + `,"mentions":[]}`} {
		var decoded sendInput
		if err := json.Unmarshal([]byte(plain), &decoded); err != nil {
			t.Fatalf("%s: %v", plain, err)
		}
		if encoded, _ := json.Marshal(decoded); string(encoded) != base+`}` {
			t.Fatalf("%s forwarded as %s", plain, encoded)
		}
	}
	var input sendInput
	if err := json.Unmarshal([]byte(send(`{"text":"@Sam","occurrence":1,"member_id":"mem_other"}`)), &input); err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(input)
	if !strings.Contains(string(encoded), `"mentions":[{"text":"@Sam","occurrence":1,"member_id":"mem_other"}]`) {
		t.Fatalf("forwarded as %s", encoded)
	}
}
