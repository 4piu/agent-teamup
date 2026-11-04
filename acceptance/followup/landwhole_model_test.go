//go:build acceptance && p4a2seam

package followup

import (
	"fmt"
	"math/rand"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

type modelMsg struct {
	id   string
	body string
}

var modelCount = regexp.MustCompile(`(\d+) (?:earlier|new) messages? (?:is|are) waiting`)

func modelSeen(c *connectorRoom, id string) bool {
	var shown struct {
		ReadState []struct {
			Member string  `json:"member_id"`
			Seen   *string `json:"seen_at"`
		} `json:"read_state"`
	}
	res := c.f.do(http.MethodGet, "/v1/messages/"+id, c.f.operator(), nil)
	if res.Status != http.StatusOK {
		return false
	}
	res.decode(c.f.t, &shown)
	for _, rs := range shown.ReadState {
		if rs.Member == c.member && rs.Seen != nil {
			return true
		}
	}
	return false
}

// LANDWHOLE A-2 (L-1 to L-4, L-6): a seeded random run of bursts of messages
// up to max_message_bytes with land_message_count changing between bursts,
// against a 131 071-byte route (the Codex capacity). After every landing:
//   - the request is within the capacity;
//   - every shown message is whole, they are the newest unseen ones in order,
//     at most land_message_count of them;
//   - the next older unseen message in the window would not have fitted;
//   - the count line equals the waiting messages not shown (a landing covers all mail up to its summary);
//   - every shown message is Seen once the landing is accepted, and no counted
//     message is.
func TestLandwholeA2ModelBasedLandings(t *testing.T) {
	f := newFixture(t)
	f.up()
	c := newConnectorRoom(t, f)
	const capacity = 131071
	c.app.capacity = capacity
	seed := int64(20261104)
	t.Logf("seed %d", seed)
	rng := rand.New(rand.NewSource(seed))
	counts := []int{1, 3, 10, 20, 0, 10, 2}
	var unseen []modelMsg  // oldest first: the mail waiting for this landing (a landing covers everything up to its summary, connector.md 3.4 step 2)
	var counted []modelMsg // counted at earlier landings: never shown, so never Seen
	serial := 0
	for step := 0; step < 14; step++ {
		limit := counts[rng.Intn(len(counts))]
		c.setLanding(t, "normal_delay_ms", "3000", "land_message_count", strconv.Itoa(limit), "max_message_bytes", "16384")
		burst := 1 + rng.Intn(10)
		var sent []modelMsg
		for i := 0; i < burst; i++ {
			size := 1 + rng.Intn(16384)
			switch rng.Intn(6) {
			case 0:
				size = 16384
			case 1:
				size = 40 + rng.Intn(60)
			}
			tag := fmt.Sprintf("lwm-%03d-", serial)
			serial++
			if size < len(tag) {
				size = len(tag)
			}
			body := tag + strings.Repeat(string(rune('a'+rng.Intn(26))), size-len(tag))
			m := c.f.post(c.person, c.chanID, c.member, body, nil)
			sent = append(sent, modelMsg{m.ID, body})
		}
		before := c.app.count()
		unseen = sent
		c.waitLanding(t, before+1, 30*time.Second)
		time.Sleep(4 * time.Second)
		if c.app.count() != before+1 {
			t.Fatalf("fixture precondition: step %d burst of %d made %d landings", step, burst, c.app.count()-before)
		}
		prompt := c.app.text(before)
		why := fmt.Sprintf("step %d (seed %d, land_message_count %d, burst %d, unseen before %d)", step, seed, limit, burst, len(unseen))
		if len(prompt) > capacity {
			t.Errorf("LANDWHOLE_PRODUCT_FAILURE: %s: request %d bytes over the %d capacity", why, len(prompt), capacity)
		}
		// shown messages: the newest unseen, in order
		shown := 0
		for i := len(unseen) - 1; i >= 0; i-- {
			if strings.Contains(prompt, unseen[i].body) {
				if shown != len(unseen)-1-i {
					t.Errorf("LANDWHOLE_PRODUCT_FAILURE: %s: the shown messages are the newest, without a gap (unseen #%d)", why, i)
				}
				shown++
			} else if strings.Contains(prompt, unseen[i].body[:8]) {
				t.Errorf("LANDWHOLE_PRODUCT_FAILURE: %s: message %s is cut, not whole", why, unseen[i].body[:8])
			}
		}
		if shown > limit {
			t.Errorf("LANDWHOLE_PRODUCT_FAILURE: %s: %d shown, more than land_message_count", why, shown)
		}
		if shown > 0 {
			first := len(unseen) - shown
			for i := first; i < len(unseen)-1; i++ {
				if strings.Index(prompt, unseen[i].body) > strings.Index(prompt, unseen[i+1].body) {
					t.Errorf("LANDWHOLE_PRODUCT_FAILURE: %s: shown messages are not oldest first", why)
				}
			}
		}
		// the next older unseen message inside the window would not have fitted
		if windowNext := len(unseen) - shown - 1; shown < limit && windowNext >= 0 && shown < len(unseen) {
			if len(prompt)+len(unseen[windowNext].body) <= capacity {
				t.Errorf("LANDWHOLE_PRODUCT_FAILURE: %s: the next older message (%d bytes) would have fitted a %d-byte request of %d bytes, yet it is counted", why, len(unseen[windowNext].body), capacity, len(prompt))
			}
		}
		// the count line
		wantWaiting := len(unseen) - shown
		m := modelCount.FindStringSubmatch(prompt)
		switch {
		case wantWaiting == 0 && m != nil:
			t.Errorf("LANDWHOLE_PRODUCT_FAILURE: %s: nothing is waiting but the landing counts %s", why, m[0])
		case wantWaiting > 0 && (m == nil || m[1] != strconv.Itoa(wantWaiting)):
			if !(wantWaiting == 1 && strings.Contains(prompt, "1 earlier message is waiting")) && !(wantWaiting == 1 && strings.Contains(prompt, "1 new message is waiting")) {
				t.Errorf("LANDWHOLE_PRODUCT_FAILURE: %s: want %d waiting in the count line, got %v", why, wantWaiting, m)
			}
		}
		// Seen
		for i, msg := range unseen {
			isShown := i >= len(unseen)-shown
			msg := msg
			if isShown {
				f.waitFor(15*time.Second, func() bool { return modelSeen(c, msg.id) }, "LANDWHOLE_PRODUCT_FAILURE: "+why+": a shown message is Seen once the landing is accepted")
			} else if modelSeen(c, msg.id) {
				t.Errorf("LANDWHOLE_PRODUCT_FAILURE: %s: a counted message is Seen", why)
			}
		}
		counted = append(counted, unseen[:len(unseen)-shown]...)
		if t.Failed() {
			return
		}
	}
	for _, msg := range counted {
		if modelSeen(c, msg.id) {
			t.Errorf("LANDWHOLE_PRODUCT_FAILURE: a message counted by an earlier landing (%s) was marked Seen", msg.body[:8])
		}
	}
}
