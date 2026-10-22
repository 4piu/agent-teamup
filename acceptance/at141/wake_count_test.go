//go:build acceptance

package at141

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"testing"
	"time"
)

// wakeCount is how many wakes T-7 sends; AT141_WAKES overrides it.
func wakeCount() int {
	if n, err := strconv.Atoi(os.Getenv("AT141_WAKES")); err == nil && n > 0 {
		return n
	}
	return 160
}

// T-7 (AT-141 A1): one connector process receives many idle wakes in a row.
// Each is answered as the agent would (read, acknowledge), so the next one
// starts from an empty mailbox. Delivery must not stop at any count: a cut-off
// nobody configured would itself be a bug. The live connector's last delivered
// wake was number 107.
func TestT7ManyWakesOneProcess(t *testing.T) {
	manyWakes(t, newRoom(t), "41000000-0000-4000-8000-000000000007")
}

// T-7 on the build PID 5300 ran (room and connector both on the old build).
func TestT7ManyWakesOneProcessOldBuild(t *testing.T) {
	old := buildAt(t, oldCommit())
	manyWakes(t, newRoomWith(t, old, old), "41000000-0000-4000-8000-000000000017")
}

func manyWakes(t *testing.T, r *room, sessionID string) {
	c := r.joinClaude(sessionID)
	numbered := regexp.MustCompile(`\(wake ([0-9]+)\)$`)
	last := 0
	for i := 1; i <= wakeCount(); i++ {
		id := r.send(c.memberID, fmt.Sprintf("AT-141 T-7 wake %d", i), "urgent")
		wake := c.expectWake(wakeWithin, fmt.Sprintf("T-7 wake %d of %d", i, wakeCount()))
		if m := numbered.FindStringSubmatch(wake); m != nil {
			last, _ = strconv.Atoi(m[1])
		}
		c.readAndAcknowledge(id)
		// Stay under the operator's message-create rate (burst 20, 60 a minute).
		time.Sleep(1100 * time.Millisecond)
	}
	t.Logf("T-7: %d wakes delivered by one connector process (its counter reached %d)", wakeCount(), last)
}
