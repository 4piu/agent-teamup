//go:build acceptance && p6one

package followup

import (
	"fmt"
	"testing"
	"time"
)

// LIVEFIRST A-1 (AT-279): twelve managed workers (the real host and managed
// connectors, the fake app). After a baseline and after each of five whole-room
// restarts, every worker is sent one message at once; each must be Seen within
// 60 s. After the first restart the message goes out right after the room
// answers (workers still starting); after the later ones, once every worker
// reads running and idle.
func TestLiveFirstA1ManyWorkersRestart(t *testing.T) {
	r := newIhRoom(t)
	const n, cycles = 12, 5
	var ms []string
	for i := 0; i < n; i++ {
		ms = append(ms, r.worker(fmt.Sprintf("lf-a1-%02d", i)).MemberID)
	}
	send := func(label string) map[string]string {
		ids := map[string]string{}
		person, ch := r.f.sender(), r.f.channelID(r.f.operator())
		for _, m := range ms {
			ids[m] = r.f.post(person, ch, m, label+" "+m[len(m)-6:], nil).ID
		}
		return ids
	}
	check := func(label string, ids map[string]string) {
		deadline := time.Now().Add(60 * time.Second)
		pending := map[string]bool{}
		for m := range ids {
			pending[m] = true
		}
		for len(pending) > 0 && time.Now().Before(deadline) {
			for m := range pending {
				if landSeen(r.f, ids[m], m) {
					delete(pending, m)
				}
			}
			time.Sleep(500 * time.Millisecond)
		}
		if len(pending) > 0 {
			var left []string
			for m := range pending {
				left = append(left, m)
			}
			t.Errorf("%s: %d of %d messages not Seen in 60 s: %v", label, len(pending), n, left)
		} else {
			t.Logf("%s: all %d messages Seen within 60 s", label, n)
		}
	}
	check("baseline", send("baseline"))
	for cycle := 1; cycle <= cycles; cycle++ {
		r.f.restart()
		r.owner = r.f.operator()
		if cycle > 1 {
			for _, m := range ms {
				m := m
				r.f.waitFor(90*time.Second, func() bool { return r.llWorker(m).idle() }, "worker running and idle after the restart")
			}
		}
		label := fmt.Sprintf("restart %d", cycle)
		check(label, send(label))
	}
}
