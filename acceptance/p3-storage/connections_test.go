//go:build acceptance

package p3storage

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	tookOverText = "Another connection took over this member."
	idleWindow   = 60 * time.Second
)

// presenceEvents counts operator-stream frames after cutoff that mention the
// member and a presence or connection change.
func presenceEvents(l *ledger, member string, cutoff time.Time) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, fr := range l.frames {
		if fr.At.Before(cutoff) || !strings.Contains(fr.Data, member) {
			continue
		}
		low := strings.ToLower(fr.Event + " " + fr.Data)
		if strings.Contains(low, "presence") || strings.Contains(low, "connection") {
			out = append(out, fr.Event+" "+fr.Data)
		}
	}
	return out
}

// C2: two connector processes act as one member. The first is replaced, says
// so in its stderr and next tool result, and stays down for 60 s: no presence
// or connection event for the member reaches an operator stream after the
// replacement, and the first connector's stderr shows no reconnect attempt
// (contract A10 C2).
func TestC2ReplacedClientStaysDown(t *testing.T) {
	f := newFixture(t)
	f.up()
	op := f.sender()
	const session = "5a1c0de0-1111-4222-8333-944455566677"
	first := f.startClaude(session)
	first.join("p3-c2-first")
	if text, isErr := first.inbox(); isErr {
		t.Fatalf("fixture precondition: the first connector cannot read its inbox: %s", text)
	}
	watch := f.openLedger(op, f.through(op))
	second := f.startClaude(session)
	second.join("p3-c2-second")
	if text, isErr := second.inbox(); isErr {
		t.Fatalf("fixture precondition: the second connector cannot read its inbox: %s", text)
	}
	f.waitFor(10*time.Second, func() bool { return strings.Contains(first.log(), tookOverText) }, "the first connector's stderr line "+tookOverText)
	text, _ := first.inbox()
	if !strings.Contains(text, tookOverText) {
		t.Fatalf("the replaced connector's next tool result lacks %q:\n%s", tookOverText, text)
	}
	logAtTakeover := first.log()
	var memberID string
	for _, m := range f.members(op) {
		if m.Kind == "agent" {
			memberID = m.ID
		}
	}
	settled := time.Now().Add(3 * time.Second) // the replacer's own events come first
	time.Sleep(3 * time.Second)
	start := time.Now()
	for time.Since(start) < idleWindow {
		time.Sleep(5 * time.Second)
		if again, _ := second.inbox(); strings.Contains(again, tookOverText) {
			t.Fatalf("after %s the first connector took the member back; the second was replaced:\n%s", time.Since(start), again)
		}
	}
	if events := presenceEvents(watch, memberID, settled); len(events) > 0 {
		t.Fatalf("%d presence/connection event(s) for the member in the 60 s after the replacement, want none:\n%s", len(events), strings.Join(events, "\n"))
	}
	tail := strings.TrimPrefix(first.log(), logAtTakeover)
	if low := strings.ToLower(tail); strings.Contains(low, "reconnect") || strings.Contains(low, "connecting") {
		t.Fatalf("the replaced connector's stderr shows a reconnect attempt:\n%s", tail)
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

// C7 (connector sentence): the candidate Claude connector built with the
// test-only linker override of its protocol (contract A11 item 2) is refused
// by the room and shows the update sentence in its next tool result and its
// stderr. The override build is made by the run owner:
//
//	go build -ldflags '-X github.com/4piu/agent-teamup/internal/connectorprotocol.BuildProtocol=2' -o <path> ./cmd/teamup-core
//
// P3_V2_CONNECTOR names it and P3_V2_SHA256 pins its bytes. The connector only
// runs as the project's selected core, so after the room is up the selected
// core file is replaced by that build; if the connector then cannot start, the
// precondition is not met and that is not a product verdict.
func TestC7CandidateConnectorShowsUpdateSentence(t *testing.T) {
	v2, want := os.Getenv("P3_V2_CONNECTOR"), os.Getenv("P3_V2_SHA256")
	if !filepath.IsAbs(v2) || want == "" {
		t.Fatal("PRECONDITION NOT MET: P3_V2_CONNECTOR and P3_V2_SHA256 name the override build")
	}
	if got := sha256File(t, v2); got != want {
		t.Fatalf("PRECONDITION NOT MET: P3_V2_CONNECTOR sha256 %s, expected %s", got, want)
	}
	f := newFixture(t)
	f.up()
	core := f.selectedCore()
	data, err := os.ReadFile(v2)
	if err != nil {
		t.Fatal(err)
	}
	tmp := core + ".v2"
	if err := os.WriteFile(tmp, data, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, core); err != nil {
		t.Fatal(err)
	}
	host := f.startClaudeWith(core, "0d0d0d0d-1111-4222-8333-944455566677")
	joined, _ := host.try("join", map[string]any{"session_id": host.id, "idempotency_key": "p3-c7-v2"})
	next, _ := host.inbox()
	const text = "Teamup was updated. Restart this app to reconnect."
	if !strings.Contains(joined+"\n"+next, text) {
		t.Fatalf("the override connector's tool results lack %q:\njoin: %s\ninbox: %s", text, joined, next)
	}
	f.waitFor(5*time.Second, func() bool { return strings.Contains(host.log(), text) }, "the connector's stderr line "+text)
}
