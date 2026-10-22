//go:build acceptance

package at141

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// AT-141 A3: a failed wake is never silent.

// wakeLog returns the connector wake-log lines that name the member, from
// every file under the project's .teamup/logs/connectors/.
func (r *room) wakeLog(memberID string) []string {
	var lines []string
	files, _ := filepath.Glob(filepath.Join(r.path, ".teamup", "logs", "connectors", "*"))
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			if strings.Contains(line, memberID) {
				lines = append(lines, line)
			}
		}
	}
	return lines
}

// ownerNotices returns the owner's unread private notices as raw JSON objects.
func (r *room) ownerNotices() []map[string]any {
	r.t.Helper()
	var page map[string]any
	output := r.mustRun(r.path, "chat", "inbox", "--json")
	if err := json.Unmarshal([]byte(output), &page); err != nil {
		r.t.Fatalf("inbox: %v %s", err, output)
	}
	var notices []map[string]any
	var walk func(any)
	walk = func(value any) {
		switch v := value.(type) {
		case map[string]any:
			for _, key := range []string{"id", "notice_id"} {
				if id, ok := v[key].(string); ok && strings.HasPrefix(id, "ntc_") {
					notices = append(notices, v)
					return
				}
			}
			for _, child := range v {
				walk(child)
			}
		case []any:
			for _, child := range v {
				walk(child)
			}
		}
	}
	walk(page)
	return notices
}

// noticeAbout returns the first unread owner notice that names the member.
func (r *room) noticeAbout(memberID, displayName string) map[string]any {
	for _, notice := range r.ownerNotices() {
		encoded, _ := json.Marshal(notice)
		if strings.Contains(string(encoded), memberID) || strings.Contains(string(encoded), displayName) {
			return notice
		}
	}
	return nil
}

// T-10: a refused native submit makes the owner notice appear within 10 s and
// the wake log has the lines. A later successful wake clears it.
//
// The row and card warning ("Wake-ups aren't reaching this conversation.
// Reconnect it in its app.") is checked once the readiness pass has chosen its
// mechanism; until then this test pins the log and the owner notice.
func TestT10FailedWakeIsVisible(t *testing.T) {
	r := newRoom(t)
	c := r.joinClaude("41000000-0000-4000-8000-000000000010")
	displayName := "Claude " + c.sessionID[:8]
	baseline(t, r, c)
	c.refuseNative()
	failed := r.send(c.memberID, "AT-141 T-10 sent while Claude Code refuses wakes", "urgent")
	deadline := time.Now().Add(10 * time.Second)
	var notice map[string]any
	var logged []string
	for time.Now().Before(deadline) && (notice == nil || !hasFailureLine(logged)) {
		time.Sleep(500 * time.Millisecond)
		notice = r.noticeAbout(c.memberID, displayName)
		logged = r.wakeLog(c.memberID)
	}
	if !hasFailureLine(logged) {
		t.Errorf("T-10: no failed or uncertain wake line for %s under .teamup/logs/connectors/ within 10 s; lines: %q", c.memberID, logged)
	}
	if notice == nil {
		t.Errorf("T-10: no owner notice about %s within 10 s of a refused wake", displayName)
	}
	if t.Failed() {
		return
	}
	t.Logf("T-10: notice %v; log %q", notice, logged)
	// The next good wake clears it.
	c.restoreNative()
	cleared := r.send(c.memberID, "AT-141 T-10 after Claude Code accepts wakes again", "urgent")
	c.expectWake(30*time.Second, "T-10 a wake after the native socket is back")
	deadline = time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && r.noticeAbout(c.memberID, displayName) != nil {
		time.Sleep(500 * time.Millisecond)
	}
	if still := r.noticeAbout(c.memberID, displayName); still != nil {
		t.Errorf("T-10: the owner notice is still open after a delivered wake: %v", still)
	}
	c.readAndAcknowledge(failed)
	c.readAndAcknowledge(cleared)
}

func hasFailureLine(lines []string) bool {
	for _, line := range lines {
		if strings.Contains(line, `"wake_failed"`) || strings.Contains(line, `"wake_uncertain"`) {
			return true
		}
	}
	return false
}
