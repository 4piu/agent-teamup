//go:build acceptance

package p2config

import "testing"

// Pure table check of the room-policy decoder (developer facts, no room).
func TestRoomPolicyDecode(t *testing.T) {
	good := `{"room_instructions":{"room_id":"prj_x","text":"a\nb","revision":7,"author_role":null},"guidance":"g"}` + "\n\nmore decoration"
	if p, err := decodeRoomPolicy(good); err != nil || p.Revision != 7 || p.Text != "a\nb" {
		t.Fatalf("good block: %+v %v", p, err)
	}
	if p, err := decodeRoomPolicy("[oversized result: exceeds max_tool_result_bytes; returned whole]\n" + good); err != nil || p.Revision != 7 {
		t.Fatalf("oversized prefix: %+v %v", p, err)
	}
	for name, bad := range map[string]string{
		"hint":        "A room policy update is pending; call read_instructions with {\"room\":true} to read its whole body.",
		"no text":     `{"room_instructions":{"revision":1}}`,
		"no revision": `{"room_instructions":{"text":"x"}}`,
		"wrong key":   `{"instructions":{"text":"x","revision":1}}`,
		"empty":       "",
	} {
		if _, err := decodeRoomPolicy(bad); err == nil {
			t.Errorf("%s: decoded without error", name)
		}
	}
}
