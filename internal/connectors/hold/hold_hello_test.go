package hold

import (
	"context"
	"strings"
	"testing"
)

func TestHoldHostHelloIsBoundedExactAndKeepsFollowingFrame(t *testing.T) {
	valid := `{"kind":"hello","native_subject":"session","child_generation":2,"pinned_member":{"member_id":"mem_00000000000000000000000000"}}`
	reader, hello, err := readHoldHello(context.Background(), strings.NewReader(valid+"\nnext\n"), "session")
	if err != nil || hello.PinnedMember == nil || hello.PinnedMember.MemberID != "mem_00000000000000000000000000" {
		t.Fatalf("hello=%+v err=%v", hello, err)
	}
	if line, err := reader.ReadString('\n'); err != nil || line != "next\n" {
		t.Fatalf("following frame=%q err=%v", line, err)
	}
	for _, body := range []string{
		strings.Replace(valid, `"session"`, `"other"`, 1),
		strings.Replace(valid, `"child_generation":2`, `"child_generation":0`, 1),
		strings.Replace(valid, `"member_id":"mem_00000000000000000000000000"`, `"member_id":"invalid"`, 1),
		strings.Replace(valid, `"kind":"hello"`, `"kind":"tool_request"`, 1),
		valid + ` {}`, strings.Repeat("x", 5000),
		strings.Replace(valid, `"kind":"hello"`, `"kind":"hello","input_id":"smuggled"`, 1),
	} {
		if _, _, err := readHoldHello(context.Background(), strings.NewReader(body+"\n"), "session"); err == nil {
			t.Fatalf("accepted invalid hello %q", body)
		}
	}
}
