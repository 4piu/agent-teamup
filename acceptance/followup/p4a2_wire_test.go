//go:build acceptance

package followup

import (
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"
)

// R-4, R-25 (dev-notes 3319ff1, Q-HINT): on a member stream every event with
// resource_type "message" carries addressed:bool, true exactly when the viewer
// is a recipient of that message. Wire slice case (room only; no connector).
func TestP4a2AddressedFieldOnMemberStream(t *testing.T) {
	f := newFixture(t)
	f.up()
	op := f.operator()
	a := f.enroll("p4a2-wire-a", "Wire A")
	b := f.enroll("p4a2-wire-b", "Wire B")
	ca := f.connect("p4a2-wire-a", "Wire A", nil)
	cb := f.connect("p4a2-wire-b", "Wire B", nil)
	if ca.Handle == "" || cb.Handle == "" {
		t.Fatalf("fixture precondition: agents cannot connect: %d %d", ca.Result.Status, cb.Result.Status)
	}
	person := f.sender()
	channel := f.channelID(op)
	la := f.openLedger(ca.Handle, f.through(ca.Handle))
	lb := f.openLedger(cb.Handle, f.through(cb.Handle))
	m := f.post(person, channel, b, "p4a2-wire: to B only", nil) // visible to A in the global channel, not addressed to A
	f.waitFor(10*time.Second, func() bool {
		return strings.Contains(la.text(), m.ID) && strings.Contains(lb.text(), m.ID)
	}, "the message event on both agents' streams")
	_ = a
	addressed := regexp.MustCompile(`"addressed"\s*:\s*(true|false)`)
	frameFor := func(l *ledger) string {
		for _, line := range strings.Split(l.text(), "\n") {
			if strings.Contains(line, m.ID) && strings.Contains(line, "message.accepted") {
				return line
			}
		}
		return ""
	}
	fa, fb := frameFor(la), frameFor(lb)
	if fa == "" || fb == "" {
		t.Fatalf("no message.accepted frame for the message on both streams:\nA: %s\nB: %s", la.text(), lb.text())
	}
	if got := addressed.FindStringSubmatch(fa); got == nil || got[1] != "false" {
		t.Errorf("A is not a recipient: want addressed:false on its stream, got frame:\n%s", fa)
	}
	if got := addressed.FindStringSubmatch(fb); got == nil || got[1] != "true" {
		t.Errorf("B is the recipient: want addressed:true on its stream, got frame:\n%s", fb)
	}
	// Non-message events carry no such field on a member stream.
	for _, line := range strings.Split(la.text(), "\n") {
		if strings.Contains(line, "durable.event") && !strings.Contains(line, `"resource_type":"message"`) && strings.Contains(line, `"addressed"`) {
			t.Errorf("a non-message event carries addressed: %s", line)
		}
	}
	_ = http.StatusOK
}
