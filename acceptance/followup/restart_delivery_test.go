//go:build acceptance && addressedmail

package followup

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// Exercise worker delivery across a real room restart.
//
// quit Claude Code, resume the conversation, send no prompt, address one
//	     normal message: handed over within the normal delay + 5 s; the trace has
//	     `activity idle from ... session_start_resume` before `land`, and no
// `held: app busy`.
// Claude Code keeps running (no SessionStart); only the connector restarts
//	     (its process is ended, `/mcp reconnect teamup` starts a new one); the new
// connector's trace has `activity idle from record stop`.
// a member whose record's instructions watermark is below the event floor
//	     after pruning; one channel instruction changed since, seven unchanged;
// one landing carries exactly one `Instructions changed` line.
// the `record loaded` / `record saved` trace lines of, with revisions
// and both watermarks, and no message content.
//
// The real `claude` binary runs in a private tmux (the shared own-Claude
// harness of integration_claude_own_test.go) against a loopback provider that
// answers with a fixed text: no real model call is made, which is inside the
// spec's allowance of at most two cheap real turns. The native settings, hooks,
// messaging socket and session start are the real app's. drives the real
// room process and the real connector actor with the stand-in app.
//
// A failure of a set-up step is reported as RESTART_DELIVERY_SETUP_FAILURE and is not a
// product verdict; an oracle failure is reported as RESTART_DELIVERY_PRODUCT_FAILURE.
//
// Run (the build is the exact head under test):
//
//	FU_BINARY=<teamup-core> FU_EXPECTED_SHA256=<sha> FU_SCRATCH=<dir> \
// go test -tags 'acceptance addressedmail' -count=1 -timeout 20m -v -run '^Test(ResumeWithoutPromptDelivers|ConnectorRestartedUnderRunningClaudeDelivers|BelowFloorAnnouncesOnlyTheChangedInstruction)$' ./acceptance/followup

const restartDeliveryDelay = 3000 // normal_delay_ms of the Claude cases

var (
	restartDeliveryIdleRE = regexp.MustCompile(`^\S+ activity idle from (live|record) session_start_resume at \S+`)
	// An own-session connector writes `land_started` (managed links write `land ... attempt`); either marks the hand-over.
	restartDeliveryIdleStopRE = regexp.MustCompile(`^\S+ activity idle from record stop at \S+`)
	restartDeliveryLandRE     = regexp.MustCompile(`^\S+ (land bat_[0-9a-z]+ |land_started bat_)`)
	restartDeliveryLoadedRE   = regexp.MustCompile(`^\S+ record loaded rev (\d+): delivered through (\d+), instructions through (\d+)$`)
	restartDeliverySavedRE    = regexp.MustCompile(`^\S+ record saved rev (\d+): delivered through (\d+), instructions through (\d+)$`)
)

func restartDeliveryTrace(c *ownClaude) string {
	return filepath.Join(c.f.teamup(), "logs", "connectors", c.member+".trace")
}

func restartDeliveryTmux(t *testing.T, c *ownClaude, args ...string) string {
	t.Helper()
	cmd := exec.Command("tmux", append([]string{"-S", c.mux}, args...)...)
	cmd.Env = c.env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("RESTART_DELIVERY_SETUP_FAILURE: owned tmux %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// restartDeliveryScenario checks delivery after a room restart, with or without
// killing the connector. It checks every result even when an earlier one fails.
func restartDeliveryScenario(t *testing.T, killConnector bool) {
	c := newOwnClaude(t, "socket", strconv.Itoa(restartDeliveryDelay))
	f := c.f
	trace := restartDeliveryTrace(c)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("delivery trace %s:\n%s", trace, strings.Join(restartDeliveryLines(trace), "\n"))
		}
	})

	// The turn has ended (newOwnClaude waits for the native Stop). Keep the
	// pane after the app exits so the same terminal can resume it.
	restartDeliveryTmux(t, c, "set-window-option", "-t", "owned:0", "remain-on-exit", "on")

	oldBridge, _ := os.ReadFile(filepath.Join(f.root, "bridge-pid"))
	if killConnector {
		// Claude Code keeps running; only the connector restarts, with no
		// SessionStart. End the MCP server process (exact PID, identity checked),
		// then ask Claude Code to start it again as a person does.
		killOwnClaudeMCP(t, c)
		pid, _ := strconv.Atoi(strings.TrimSpace(string(oldBridge)))
		f.waitFor(10*time.Second, func() bool { return syscall.Kill(pid, 0) != nil }, "the killed connector process is gone")
		time.Sleep(time.Second)
		restartDeliveryTmux(t, c, "send-keys", "-t", "owned:0.0", "-l", "/mcp reconnect teamup")
		time.Sleep(300 * time.Millisecond)
		restartDeliveryTmux(t, c, "send-keys", "-t", "owned:0.0", "Enter")
		f.waitFor(40*time.Second, func() bool {
			raw, _ := os.ReadFile(filepath.Join(f.root, "bridge-pid"))
			return len(raw) > 0 && string(raw) != string(oldBridge) && f.member(c.operator, c.member).Presence != "offline"
		}, "Claude Code starts a new connector and the member is online")
	} else {
		// quit Claude Code the way a person does, then resume the same
		// conversation as `claude --resume`; no prompt is typed.
		restartDeliveryTmux(t, c, "send-keys", "-t", "owned:0.0", "-l", "/exit")
		time.Sleep(300 * time.Millisecond)
		restartDeliveryTmux(t, c, "send-keys", "-t", "owned:0.0", "Enter")
		f.waitFor(40*time.Second, func() bool {
			return restartDeliveryTmux(t, c, "display-message", "-p", "-t", "owned:0.0", "#{pane_dead}") == "1"
		}, "Claude Code quits on /exit")
		sessionStarts := c.hookCount("SessionStart")
		args := append([]string{}, c.args...)
		for i, v := range args {
			if v == "--session-id" {
				args[i] = "--resume"
			}
		}
		restartDeliveryTmux(t, c, append([]string{"respawn-pane", "-k", "-t", "owned:0.0", "-c", f.project}, args...)...)
		f.waitFor(30*time.Second, func() bool {
			raw, _ := os.ReadFile(filepath.Join(f.root, "bridge-pid"))
			return len(raw) > 0 && string(raw) != string(oldBridge) && f.member(c.operator, c.member).Presence != "offline"
		}, "the resumed conversation starts a new connector and the member is online")
		f.waitFor(30*time.Second, func() bool { return c.hookCount("SessionStart") > sessionStarts }, "the resumed conversation's SessionStart hook ran")
	}
	time.Sleep(time.Second) // the connector reads its event record at its poll interval
	if os.Getenv("RESTART_DELIVERY_CONTROL_PROMPT") != "" {
		// Positive control for the fixture only (never part of a verdict run):
		// one typed turn after the resume makes the app idle by a Stop hook, so
		// the handover path itself is shown to work on this build.
		stops := c.hookCount("Stop")
		restartDeliveryTmux(t, c, "send-keys", "-t", "owned:0.0", "-l", "Control turn. Reply with the fixed response and use no tools.")
		time.Sleep(300 * time.Millisecond)
		restartDeliveryTmux(t, c, "send-keys", "-t", "owned:0.0", "Enter")
		f.waitFor(30*time.Second, func() bool { return c.hookCount("Stop") > stops }, "the control turn's Stop")
	}

	// One normal message; nothing else happens in the conversation.
	const text = "restart-delivery-after-resume-CONTENT"
	sent := time.Now()
	m := f.post(f.sender(), f.channelID(c.operator), c.member, text, nil)
	delivered := false
	deadline := sent.Add(restartDeliveryDelay*time.Millisecond + 5*time.Second)
	for time.Now().Before(deadline) {
		if len(c.prompts()) == 1 {
			delivered = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !delivered {
		t.Errorf("RESTART_DELIVERY_PRODUCT_FAILURE: A-%d: the message was not handed over within the normal delay (%d ms) + 5 s of being sent", map[bool]int{false: 1, true: 2}[killConnector], restartDeliveryDelay)
	} else if strings.Count(c.prompts()[0].Prompt, m.ID) != 1 {
		t.Errorf("RESTART_DELIVERY_PRODUCT_FAILURE: the handed-over batch does not carry the message once: %q", c.prompts()[0].Prompt)
	}
	if delivered {
		f.waitFor(10*time.Second, func() bool { return c.seen(m.ID) }, "the native hook then Seen")
		time.Sleep(2 * time.Second) // the record is saved after the receipt
	}

	lines := restartDeliveryLines(trace)
	idleRE := restartDeliveryIdleRE
	if killConnector {
		idleRE = restartDeliveryIdleStopRE
	}
	idle := restartDeliveryIndexOf(lines, idleRE, 0)
	land := restartDeliveryIndexOf(lines, restartDeliveryLandRE, 0)
	switch {
	case idle < 0:
		t.Errorf("RESTART_DELIVERY_PRODUCT_FAILURE: CR-1/CR-2/CR-4: no matching `activity idle from ...` line (A-1: session_start_resume; A-2: record stop) in the trace")
	case land >= 0 && idle > land:
		t.Errorf("RESTART_DELIVERY_PRODUCT_FAILURE: CR-4: the idle line (line %d) comes after the `land` line (line %d)", idle, land)
	}
	if land < 0 {
		t.Errorf("RESTART_DELIVERY_PRODUCT_FAILURE: no `land` line in the trace")
	}
	if held := restartDeliveryGrep(trace, "held: app busy"); len(held) > 0 {
		t.Errorf("RESTART_DELIVERY_PRODUCT_FAILURE: CR-2: the connector held the batch as busy %d time(s): %q", len(held), held)
	}

	// the record's trace lines, with revisions and both watermarks,
	// and no message content.
	loaded, saved := restartDeliveryIndexOf(lines, restartDeliveryLoadedRE, 0), restartDeliveryIndexOf(lines, restartDeliverySavedRE, 0)
	if loaded < 0 {
		t.Errorf("RESTART_DELIVERY_PRODUCT_FAILURE: A-4/CR-5: no `record loaded rev <n>: delivered through <seq>, instructions through <seq>` line")
	}
	if saved < 0 {
		t.Errorf("RESTART_DELIVERY_PRODUCT_FAILURE: A-4/CR-5: no `record saved rev <n>: delivered through <seq>, instructions through <seq>` line")
	}
	if raw, _ := os.ReadFile(trace); strings.Contains(string(raw), "CONTENT") || strings.Contains(string(raw), "restart-delivery-after-resume") {
		t.Errorf("RESTART_DELIVERY_PRODUCT_FAILURE: A-4: the trace carries message content")
	}
	t.Logf("A-%d: handed over=%v idle line=%d land line=%d loaded line=%d saved line=%d; real model calls 0 (loopback provider answered %d)",
		map[bool]int{false: 1, true: 2}[killConnector], delivered, idle, land, loaded, saved, c.calls.Load())
}

func TestResumeWithoutPromptDelivers(t *testing.T)                  { restartDeliveryScenario(t, false) }
func TestConnectorRestartedUnderRunningClaudeDelivers(t *testing.T) { restartDeliveryScenario(t, true) }

// eight channel instructions exist; the member reads all of
// them through a first landing, so its record's instructions watermark is at
// their newest change. The room stops; its events age past retention; it
// starts and prunes, so the floor is above that watermark. One channel's
// instruction then changes, and one message is landed to the member: exactly
// that one change is announced, by its own line, not the below-floor "every
// Readable instruction" listing.
func TestBelowFloorAnnouncesOnlyTheChangedInstruction(t *testing.T) {
	f := newFixture(t)
	f.up()
	c := newConnectorRoom(t, f)
	const retention = "3600000"
	c.setLanding(t, "normal_delay_ms", "1000", "event_retention_ms", retention)

	op := f.operator()
	var channels []string
	for i := 0; i < 8; i++ {
		ch := f.p4Channel(op, fmt.Sprintf("restart-delivery-c%d", i))
		f.p4Cohort(op, ch, c.member)
		channels = append(channels, ch)
		c.setInstructions(t, "/v1/channels/"+ch+"/instructions", fmt.Sprintf("restart-delivery instruction %d", i))
	}
	c.send("a3-first")
	c.waitLanding(t, 1, 20*time.Second)
	first := c.app.text(0)
	if !strings.Contains(first, "Instructions changed") {
		t.Fatalf("RESTART_DELIVERY_SETUP_FAILURE: the first landing announced no instruction, so the member's watermark did not advance:\n%.600s", first)
	}
	f.waitFor(10*time.Second, func() bool { return f.through(c.person) > 0 && c.app.count() == 1 }, "the first landing accepted")
	time.Sleep(2 * time.Second) // the record is saved after the landing is accepted
	db := func(mode string) *sql.DB {
		d, err := sql.Open("sqlite", "file:"+filepath.Join(f.teamup(), "data", "room.sqlite3")+"?mode="+mode)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}

	// Stop the room, age every event past the retention, start: the start's
	// pruning pass removes them and raises the floor.
	_ = c.room.Close(context.Background())
	f.down()
	rw := db("rw")
	var lastInstruction int64
	if err := rw.QueryRow(`SELECT max(sequence) FROM durable_events WHERE event_type='channel.instructions.updated'`).Scan(&lastInstruction); err != nil || lastInstruction == 0 {
		t.Fatalf("RESTART_DELIVERY_SETUP_FAILURE: no instruction events to age: %v", err)
	}
	if _, err := rw.Exec(`UPDATE durable_events SET committed_at_us = committed_at_us - ?`, int64(8*24*time.Hour/time.Microsecond)); err != nil {
		t.Fatalf("RESTART_DELIVERY_SETUP_FAILURE: age events: %v", err)
	}
	rw.Close()
	f.sockOnce = sync.Once{} // the socket is looked up again after the restart
	f.up()
	f.waitFor(60*time.Second, func() bool {
		d := db("ro")
		defer d.Close()
		var floor int64
		return d.QueryRow(`SELECT floor FROM project_sequence WHERE singleton=1`).Scan(&floor) == nil && floor >= lastInstruction
	}, "the start's pruning raised the floor above the member's instructions watermark")

	// The member comes back: a new connector for the same member and record.
	c2 := newConnectorRoom(t, f)
	if c2.member != c.member {
		t.Fatalf("RESTART_DELIVERY_SETUP_FAILURE: the reattached connector is another member")
	}
	c2.setInstructions(t, "/v1/channels/"+channels[3]+"/instructions", "restart-delivery instruction 3, changed")
	c2.send("a3-second")
	c2.waitLanding(t, 1, 20*time.Second)
	got := c2.app.text(0)
	all := regexp.MustCompile(`Instructions changed`).FindAllStringIndex(got, -1)
	one := regexp.MustCompile(`Instructions changed \(#restart-delivery-c3 revision 2\)\. Read them with read_instructions\.`).FindAllString(got, -1)
	if len(all) != 1 || len(one) != 1 {
		t.Errorf("RESTART_DELIVERY_PRODUCT_FAILURE: A-3/IN-2/IN-3: want exactly one `Instructions changed (#restart-delivery-c3 revision 2)` line, got %d `Instructions changed` mention(s) and %d matching line(s):\n%.900s", len(all), len(one), got)
	}
}

func restartDeliveryLines(path string) []string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
}

func restartDeliveryGrep(path, substr string) []string {
	var out []string
	for _, l := range restartDeliveryLines(path) {
		if l != "" && strings.Contains(l, substr) {
			out = append(out, l)
		}
	}
	return out
}

func restartDeliveryIndexOf(lines []string, re *regexp.Regexp, from int) int {
	for i := from; i < len(lines); i++ {
		if re.MatchString(lines[i]) {
			return i
		}
	}
	return -1
}
