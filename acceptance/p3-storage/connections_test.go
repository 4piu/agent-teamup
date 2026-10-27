//go:build acceptance

package p3storage

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

const (
	tookOverText = "Another connection took over this member."
	idleWindow   = 60 * time.Second
)

// C2: two connector processes act as one member. The first is replaced, says
// so in its log and next tool result, and stays down for 60 s (contract A8 C2).
func TestC2ReplacedClientStaysDown(t *testing.T) {
	f := newFixture(t)
	f.up()
	const session = "5a1c0de0-1111-4222-8333-944455566677"
	first := f.startClaude(session)
	first.join("p3-c2-first")
	if text, isErr := first.inbox(); isErr {
		t.Fatalf("fixture precondition: the first connector cannot read its inbox: %s", text)
	}
	second := f.startClaude(session)
	second.join("p3-c2-second")
	if text, isErr := second.inbox(); isErr {
		t.Fatalf("fixture precondition: the second connector cannot read its inbox: %s", text)
	}
	start := time.Now()
	f.waitFor(10*time.Second, func() bool { return strings.Contains(first.log(), tookOverText) }, "the first connector's log line "+tookOverText)
	text, _ := first.inbox()
	if !strings.Contains(text, tookOverText) {
		t.Fatalf("the replaced connector's next tool result lacks %q:\n%s", tookOverText, text)
	}
	// 60 s of quiet: if the first had reconnected it would replace the second.
	for time.Since(start) < idleWindow {
		time.Sleep(5 * time.Second)
		if again, _ := second.inbox(); strings.Contains(again, tookOverText) {
			t.Fatalf("after %s the first connector took the member back; the second was replaced:\n%s", time.Since(start), again)
		}
	}
	if after, _ := first.inbox(); !strings.Contains(after, tookOverText) {
		t.Fatalf("after 60 s the first connector no longer reports being replaced:\n%s", after)
	}
	if strings.Count(second.log(), tookOverText) != 0 {
		t.Fatalf("the second connector logged a takeover:\n%s", second.log())
	}
}

// C5: removing a connected member closes its connection at once, and the same
// identity is then refused with not_a_member (allow_dismissed_rejoin off).
func TestC5RemovedMemberRefused(t *testing.T) {
	f := newFixture(t)
	f.up()
	op := f.sender()
	memberID, conn := f.connectOrFatal("c5", "C5 Agent")
	stream := f.openLedger(conn.Handle, f.through(op))
	m := f.member(op, memberID)
	r := f.do(http.MethodPost, "/v1/members/"+memberID+":dismiss", op, map[string]any{
		"expected_revision": m.Revision, "confirm": true,
		"options": map[string]any{"delete_native_session": false}, "idempotency_key": "p3-c5-dismiss",
	})
	if r.Status >= 300 {
		t.Fatalf("fixture precondition: dismiss: %d %s", r.Status, r.Body)
	}
	f.waitFor(5*time.Second, func() bool { _, ended := stream.ended(); return ended }, "the removed member's stream closing within 5 s")
	again := f.connect("c5", "C5 Agent", nil)
	if again.Result.Status < 400 || again.Result.errorCode() != "not_a_member" {
		t.Fatalf("reconnect after removal: want a refusal with error code not_a_member, got %d %s", again.Result.Status, again.Result.Body)
	}
}
