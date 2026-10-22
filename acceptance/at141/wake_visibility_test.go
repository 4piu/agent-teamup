//go:build acceptance

package at141

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"
)

// AT-141 A3: a failed wake is never silent.

// wakeLogPath is the member's connector wake log (AT-141 A4 item 6).
func (r *room) wakeLogPath(memberID string) string {
	return filepath.Join(r.path, ".teamup", "logs", "connectors", memberID+".wake.jsonl")
}

// wakeLog returns the member's wake-log lines, the current file and its .1.
func (r *room) wakeLog(memberID string) []string {
	var lines []string
	for _, file := range []string{r.wakeLogPath(memberID) + ".1", r.wakeLogPath(memberID)} {
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			if line != "" {
				lines = append(lines, line)
			}
		}
	}
	return lines
}

// wakeHealth is the member's durable wake_health facet from the room's
// member list (AT-141 A4 item 1); nil means no warning.
func (r *room) wakeHealth(memberID string) map[string]any {
	r.t.Helper()
	var page struct {
		Members []map[string]any `json:"members"`
	}
	output := r.mustRun(r.path, "chat", "members", "--json")
	if err := json.Unmarshal([]byte(output), &page); err != nil {
		r.t.Fatal(err)
	}
	for _, member := range page.Members {
		if member["id"] == memberID {
			health, _ := member["wake_health"].(map[string]any)
			return health
		}
	}
	r.t.Fatalf("member %s not listed", memberID)
	return nil
}

// awaitWarning waits for the member's wake_health to open with a state in want.
func (r *room) awaitWarning(memberID string, within time.Duration, want ...string) map[string]any {
	r.t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if health := r.wakeHealth(memberID); health != nil {
			for _, state := range want {
				if health["state"] == state {
					return health
				}
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
	return nil
}

// awaitCleared waits for the member's wake_health to be gone.
func (r *room) awaitCleared(memberID string, within time.Duration) bool {
	r.t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if r.wakeHealth(memberID) == nil {
			return true
		}
		time.Sleep(250 * time.Millisecond)
	}
	return false
}

// checkWakeLogSafety: the log's modes and content rules (A4 item 6). The
// forbidden strings are the message texts sent, the session handles seen, and
// the native token.
func (r *room) checkWakeLogSafety(memberID string, forbidden ...string) {
	r.t.Helper()
	directory := filepath.Dir(r.wakeLogPath(memberID))
	if info, err := os.Lstat(directory); err != nil || info.Mode().Perm() != 0o700 || !info.IsDir() {
		r.t.Errorf("wake log directory %s: mode %v, err %v; want a 0700 directory", directory, modeOf(info), err)
	}
	if info, err := os.Lstat(r.wakeLogPath(memberID)); err != nil || info.Mode().Perm() != 0o600 || !info.Mode().IsRegular() {
		r.t.Errorf("wake log %s: mode %v, err %v; want a 0600 regular file", r.wakeLogPath(memberID), modeOf(info), err)
	}
	for _, line := range r.wakeLog(memberID) {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) != nil {
			r.t.Errorf("wake log line is not one JSON record: %q", line)
		}
		if problem := wakeRecordProblem(record); problem != "" {
			r.t.Errorf("wake log record %s: %q", problem, line)
		}
		for _, secret := range forbidden {
			if secret != "" && strings.Contains(line, secret) {
				r.t.Errorf("wake log holds %q: %q", secret, line)
			}
		}
	}
}

// wakeLogFields is the fixed record shape. session_id is an ID, not a
// credential, and is allowed (AT-141 A8); a bearer session handle never is.
var wakeLogFields = map[string]bool{"time": true, "component": true, "stage": true, "member_id": true, "session_id": true,
	"generation": true, "kind": true, "reason": true, "hint_unread_total": true, "hint_unread_priority": true,
	"outcome": true, "wake_id": true}

// prefixedID is a Teamup ID such as ses_…, mem_… or wke_…; credentialLike is
// a long opaque token, the shape of a bearer handle (base64url, no prefix).
var (
	prefixedID     = regexp.MustCompile(`^[a-z]{2,4}_[0-9a-z]{20,32}$`)
	credentialLike = regexp.MustCompile(`[A-Za-z0-9_-]{32,}`)
)

// wakeRecordProblem names what's wrong with one decoded record, or "".
func wakeRecordProblem(record map[string]any) string {
	for key, value := range record {
		if !wakeLogFields[key] {
			return fmt.Sprintf("has an unexpected field %q", key)
		}
		text, ok := value.(string)
		if !ok || key == "time" {
			continue
		}
		if credentialLike.MatchString(text) && !prefixedID.MatchString(text) {
			return fmt.Sprintf("holds a credential-like value in %q", key)
		}
	}
	return ""
}

func modeOf(info os.FileInfo) any {
	if info == nil {
		return "none"
	}
	return info.Mode()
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

// T-10 (AT-141 A3/A4): a refused native submit, on the real Claude connector
// path, makes the member's wake_health warning and an owner notice appear
// within 10 s, and the wake log has the lines. A later wake that Claude Code
// accepts clears the warning. The log stays private and content-free.
func TestT10FailedWakeIsVisible(t *testing.T) {
	r := newRoom(t)
	c := r.joinClaude("41000000-0000-4000-8000-000000000010")
	displayName := "Claude " + c.sessionID[:8]
	baseline(t, r, c)
	c.refuseNative()
	const failedText = "AT-141 T-10 sent while Claude Code refuses wakes"
	failed := r.send(c.memberID, failedText, "urgent")
	health := r.awaitWarning(c.memberID, 10*time.Second, "failed", "uncertain")
	notice := r.noticeAbout(c.memberID, displayName)
	logged := r.wakeLog(c.memberID)
	if health == nil {
		t.Errorf("T-10: no failed or uncertain wake_health on %s within 10 s of a refused wake", c.memberID)
	}
	if notice == nil {
		t.Errorf("T-10: no owner notice about %s within 10 s of a refused wake", displayName)
	}
	if !hasFailureLine(logged) {
		t.Errorf("T-10: no failed or uncertain line in %s; lines: %q", r.wakeLogPath(c.memberID), logged)
	}
	if t.Failed() {
		return
	}
	t.Logf("T-10: wake_health %v; notice %v", health, notice)
	// The next wake Claude Code accepts clears the warning.
	c.restoreNative()
	const clearedText = "AT-141 T-10 after Claude Code accepts wakes again"
	cleared := r.send(c.memberID, clearedText, "urgent")
	c.expectWake(30*time.Second, "T-10 a wake after the native socket is back")
	if !r.awaitCleared(c.memberID, 10*time.Second) {
		t.Errorf("T-10: wake_health is still set after an accepted wake: %v", r.wakeHealth(c.memberID))
	}
	r.checkWakeLogSafety(c.memberID, failedText, clearedText, "acceptance-token")
	c.readAndAcknowledge(failed)
	c.readAndAcknowledge(cleared)
}

// T-13 (AT-141 A4 item 4): a connector that stops reading. The connector is
// paused, so the wake frame is written but no `received` report comes back;
// a pump_stalled warning appears within about 10 s. Once it runs again and
// Claude Code accepts the wake, the warning clears.
func TestT13StalledPumpIsVisible(t *testing.T) {
	r := newRoom(t)
	c := r.joinClaude("41000000-0000-4000-8000-000000000013")
	baseline(t, r, c)
	if err := c.process.Process.Signal(syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	resumed := false
	resume := func() {
		if !resumed {
			resumed = true
			_ = c.process.Process.Signal(syscall.SIGCONT)
		}
	}
	t.Cleanup(resume)
	// A5: under a continuous stream of hints the deadline still runs from the
	// earliest unreceived one; later hints never postpone it.
	stalled := r.send(c.memberID, "AT-141 T-13 sent while the connector stopped reading", "urgent")
	start := time.Now()
	sent := []string{stalled}
	var health map[string]any
	for time.Since(start) < 15*time.Second {
		if health = r.wakeHealth(c.memberID); health != nil && health["state"] == "stalled" {
			break
		}
		health = nil
		time.Sleep(2 * time.Second)
		sent = append(sent, r.send(c.memberID, fmt.Sprintf("AT-141 T-13 continuous hint %d", len(sent)), "normal"))
	}
	if health == nil {
		t.Fatalf("T-13: no stalled wake_health within 15 s of the first unreceived wake, under a hint every 2 s (now %v)", r.wakeHealth(c.memberID))
	}
	t.Logf("T-13: stalled after %s with %d hints sent", time.Since(start).Round(100*time.Millisecond), len(sent))
	if reason, _ := health["reason"].(string); !strings.Contains(reason, "pump_stalled") {
		t.Errorf("T-13: wake_health reason = %q, want pump_stalled", reason)
	}
	resume()
	c.expectWake(30*time.Second, "T-13 the held wake once the connector runs again")
	if !r.awaitCleared(c.memberID, 15*time.Second) {
		t.Errorf("T-13: wake_health is still set after the connector recovered: %v", r.wakeHealth(c.memberID))
	}
	for _, id := range sent {
		c.readAndAcknowledge(id)
	}
}

// hasFailureLine reports a wake-log record of a failed or uncertain handoff.
// The contract fixes the categories, not the stage names: the Claude path logs
// stage wake_failed or wake_uncertain; the Codex path logs a queue_result
// whose outcome is failed or outcome_unknown. A success or a bare "received"
// never counts.
func hasFailureLine(lines []string) bool {
	for _, line := range lines {
		var record struct{ Stage, Outcome string }
		if json.Unmarshal([]byte(line), &record) != nil {
			continue
		}
		switch {
		case record.Stage == "wake_failed" || record.Stage == "wake_uncertain":
			return true
		case record.Outcome == "failed" || record.Outcome == "uncertain" || record.Outcome == "outcome_unknown":
			return true
		}
	}
	return false
}
