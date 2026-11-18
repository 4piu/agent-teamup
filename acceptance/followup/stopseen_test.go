//go:build acceptance

package followup

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// AT-248 STOPSEEN, case A-1 (rules C-1, C-2): a connected agent's connector keeps
// its session while the room stops, and reconnects once, for the event stream
// ending, when the room comes back.
//
// Real room, real `teamup connector claude mcp` driven by the controlled host
// (no model, no native app). `server down`, then `server up -d`.
// Oracle (contract A-1):
//  1. between down and up, the member's connector log has no `Reconnecting`
//     line that names server_stopping;
//  2. after up, exactly one `Reconnecting from session <g>: the event stream
//     ended.` (or `... a heartbeat failed: ...` when the stream ended first as
//     a transport failure), and no other Reconnecting line;
//  3. the member is online again within the connector's backoff.
func TestAT248A1RoomRestartKeepsSessionThenReconnectsOnce(t *testing.T) {
	f := newFixture(t)
	f.up()
	op := f.sender()
	host := f.startClaude("5a1c0de0-0248-4000-8000-000000000001")
	host.join("at248-a1-join")
	var member string
	for _, m := range f.members(op) {
		if m.Kind == "agent" {
			member = m.ID
		}
	}
	if member == "" {
		t.Fatal("fixture precondition: the join enrolled no agent member")
	}
	f.waitFor(10*time.Second, func() bool { return f.agentPresence(op, member) == "online" }, "the agent to be online before the restart")
	logPath := filepath.Join(f.teamup(), "logs", "connectors", member+".log")
	reconnecting := func() []string {
		var lines []string
		for _, src := range []string{readFileOrEmpty(logPath), host.log()} {
			for _, line := range strings.Split(src, "\n") {
				if strings.Contains(line, "Reconnecting") {
					lines = append(lines, line)
				}
			}
		}
		return lines
	}
	if got := reconnecting(); len(got) != 0 {
		t.Fatalf("fixture precondition: reconnect lines before the restart: %v", got)
	}

	f.down()
	// The connector's heartbeat interval is the window in which a refused
	// heartbeat can arrive; the room is down by now, so wait out one backoff.
	time.Sleep(3 * time.Second)
	for _, line := range reconnecting() {
		if strings.Contains(line, "server_stopping") {
			t.Errorf("A-1 oracle 1: a reconnect caused by server_stopping between down and up: %q", line)
		}
	}

	f.up()
	op = f.sender()
	f.waitFor(60*time.Second, func() bool { return f.agentPresence(op, member) == "online" }, "the agent to be online again after the restart")
	time.Sleep(3 * time.Second) // settle: no second reconnect may follow
	// The log file and the connector's stderr carry the same line; judge the file.
	var lines []string
	for _, line := range strings.Split(readFileOrEmpty(logPath), "\n") {
		if strings.Contains(line, "Reconnecting") {
			lines = append(lines, line)
		}
	}
	want := regexp.MustCompile(`Reconnecting from session \S+: (the event stream ended|a heartbeat failed: .+)\.$`)
	if len(lines) != 1 || !want.MatchString(lines[0]) {
		t.Fatalf("A-1 oracle 2: want exactly one `Reconnecting from session <g>: the event stream ended.` (or a heartbeat failed) in the member log, got %d: %q\nlog:\n%s", len(lines), lines, readFileOrEmpty(logPath))
	}
	if strings.Contains(lines[0], "server_stopping") {
		t.Errorf("A-1 oracle 1: the reconnect names server_stopping: %q", lines[0])
	}
}

func (f *fixture) agentPresence(handle, id string) string {
	f.t.Helper()
	for _, m := range f.members(handle) {
		if m.ID == id {
			return m.Presence
		}
	}
	return ""
}

func readFileOrEmpty(path string) string {
	data, _ := os.ReadFile(path)
	return string(data)
}
