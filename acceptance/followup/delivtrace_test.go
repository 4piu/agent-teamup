//go:build acceptance && p6one

package followup

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// DELIVTRACE (AT-280, implementation/2026-11-05-delivtrace-delivery-trace-contract-claude.md
// §Acceptance A-1 to A-4; A-5 is the developer's unit test): every delivery hop
// leaves a line in the connector trace and the host trace. Scratch room, the
// real session-manager host with the model-free fake app. A-1 covers the Claude
// app; the other apps' landings are covered at the install smoke (T-4).
//
// Run: go test -tags 'acceptance p6one' -count=1 -timeout 30m -v -run '^TestDelivtrace' ./acceptance/followup

var batchRE = regexp.MustCompile(`bat_[0-9a-z]+`)

func (r *ihRoom) connTracePath(member string) string {
	return filepath.Join(r.f.teamup(), "logs", "connectors", member+".trace")
}

func (r *ihRoom) hostTracePath() string {
	return filepath.Join(r.f.teamup(), "logs", "plugins", "teamup.session-manager.trace")
}

func readLines(path string) []string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
}

// traceLines are the lines of path that mention substr ("" for all).
func traceLines(path, substr string) []string {
	var out []string
	for _, l := range readLines(path) {
		if l != "" && strings.Contains(l, substr) {
			out = append(out, l)
		}
	}
	return out
}

// waitTrace waits until a line of path matches re and returns the first match.
func (r *ihRoom) waitTrace(path string, re *regexp.Regexp, within time.Duration, what string) string {
	r.f.t.Helper()
	var got string
	r.f.waitFor(within, func() bool {
		for _, l := range readLines(path) {
			if re.MatchString(l) {
				got = l
				return true
			}
		}
		return false
	}, what)
	return got
}

// at is the time stamp of a trace line: "<RFC 3339 UTC with ms> <text>".
func traceAt(t *testing.T, line string) time.Time {
	t.Helper()
	stamp, _, _ := strings.Cut(line, " ")
	at, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		t.Fatalf("trace line has no RFC 3339 time stamp: %q", line)
	}
	return at
}

// indexOf is the position of the first line of lines matching re at or after from, or -1.
func indexOf(lines []string, re *regexp.Regexp, from int) int {
	for i := from; i < len(lines); i++ {
		if re.MatchString(lines[i]) {
			return i
		}
	}
	return -1
}

// command is a worker command of the given kind (pause, resume, start, stop, clear).
func (r *ihRoom) command(member, kind string, args map[string]any) apiResult {
	if args == nil {
		args = map[string]any{}
	}
	r.owner = r.f.operator() // the case idles for minutes; its session may have expired
	return r.f.do(http.MethodPost, "/v1/workers/"+member+"/commands", r.owner, map[string]any{"kind": kind, "args": args, "idempotency_key": "dt-" + kind + "-" + randomHex32()[:12]})
}

func (r *ihRoom) sendTo(member, text string) sentMessage {
	return r.f.post(r.f.sender(), r.f.channelID(r.f.operator()), member, text, nil)
}

func (r *ihRoom) waitSeen(member, id string, within time.Duration, what string) {
	r.f.t.Helper()
	r.f.waitFor(within, func() bool { return landSeen(r.f, id, member) }, what)
}

// A-1 (T-2, T-3, T-4): a message lands normally. The connector trace reads,
// lands, gets the receipt and sees the turn start; the host trace receives the
// frame, hands it to the app and sees the turn start; one batch ID throughout,
// in time order; no message text; both files mode 0600.
func TestDelivtraceA1NormalLanding(t *testing.T) {
	t.Parallel()
	r := newIhRoom(t)
	c := r.worker("dt-a1")
	m := r.sendTo(c.MemberID, "dt-a1 SECRETTEXT hello")
	r.waitSeen(c.MemberID, m.ID, 60*time.Second, "the message Seen")
	conn, host := r.connTracePath(c.MemberID), r.hostTracePath()
	readRE := regexp.MustCompile(`^\S+ read \d+ messages through \d+, batch (bat_[0-9a-z]+)$`)
	line := r.waitTrace(conn, readRE, 20*time.Second, "the connector's read line")
	batch := readRE.FindStringSubmatch(line)[1]
	want := []*regexp.Regexp{
		regexp.MustCompile(`^\S+ land ` + batch + ` attempt \d+, \d+ bytes, (normal|urgent)$`),
		regexp.MustCompile(`^\S+ land_result ` + batch + ` queued$`),
		regexp.MustCompile(`^\S+ land_started ` + batch + `, delivered through \d+$`),
	}
	lines := readLines(conn)
	prev := indexOf(lines, regexp.MustCompile(` read \d+ messages through \d+, batch `+batch+`$`), 0)
	for _, re := range want {
		next := indexOf(lines, re, prev+1)
		if next < 0 {
			t.Fatalf("connector trace has no line %s after line %d:\n%s", re, prev, strings.Join(lines, "\n"))
		}
		prev = next
	}
	member := c.MemberID
	hostWant := []*regexp.Regexp{
		regexp.MustCompile(`^\S+ ` + member + ` land ` + batch + ` received$`),
		regexp.MustCompile(`^\S+ ` + member + ` prompt ` + batch + ` sent to \S+`),
		regexp.MustCompile(`^\S+ ` + member + ` turn started for ` + batch + `$`),
	}
	hlines := readLines(host)
	prev = -1
	for _, re := range hostWant {
		next := indexOf(hlines, re, prev+1)
		if next < 0 {
			t.Fatalf("host trace has no line %s after line %d:\n%s", re, prev, strings.Join(hlines, "\n"))
		}
		prev = next
	}
	// The connector's land line precedes the host's received line (one clock).
	landAt := traceAt(t, lines[indexOf(lines, want[0], 0)])
	recvAt := traceAt(t, hlines[indexOf(hlines, hostWant[0], 0)])
	if recvAt.Before(landAt.Add(-time.Second)) {
		t.Errorf("host received %s before the connector landed it %s", recvAt, landAt)
	}
	// T-3: no message text, prompt text or names.
	for _, path := range []string{conn, host} {
		raw, _ := os.ReadFile(path)
		for _, secret := range []string{"SECRETTEXT", "dt-a1", "hello"} {
			if strings.Contains(string(raw), secret) {
				t.Errorf("%s carries content %q", filepath.Base(path), secret)
			}
		}
		if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0o600 {
			t.Errorf("%s: want mode 0600, got %v (%v)", filepath.Base(path), st, err)
		}
	}
}

// A-2 (T-1, T-2): the worker is busy for two minutes, then mail is paused, then
// the link closes with a batch in flight. Each hold is named once, the dropped
// batch and the closed link are logged, and the re-landing has its rows.
func TestDelivtraceA2HoldsAndDrops(t *testing.T) {
	t.Parallel()
	r := newIhRoom(t)
	c := r.worker("dt-a2")
	conn, host := r.connTracePath(c.MemberID), r.hostTracePath()
	// Busy for 120 s; a second message is held for it.
	r.sendTo(c.MemberID, "dt-a2 (BUSY120)")
	r.f.waitFor(30*time.Second, func() bool { return len(traceLines(conn, " land_started ")) == 1 }, "the busy turn started")
	second := r.sendTo(c.MemberID, "dt-a2 second")
	r.waitTrace(conn, regexp.MustCompile(` held: app busy$`), 30*time.Second, "the connector names the busy hold")
	time.Sleep(20 * time.Second)
	if got := len(traceLines(conn, "held: app busy")); got != 1 {
		t.Errorf("held: app busy written %d times in 20 s, want once (T-1)", got)
	}
	// Mail paused: the reason changes, so a new line names it.
	if res := r.command(c.MemberID, "pause", nil); res.Status != http.StatusCreated {
		t.Fatalf("fixture precondition: pause refused: %d %s", res.Status, res.Body)
	}
	r.waitTrace(conn, regexp.MustCompile(` held: mail paused$`), 30*time.Second, "the connector names the pause")
	if res := r.command(c.MemberID, "resume", nil); res.Status != http.StatusCreated {
		t.Fatalf("fixture precondition: resume refused: %d %s", res.Status, res.Body)
	}
	// The busy turn ends; the held message lands with its rows.
	r.waitSeen(c.MemberID, second.ID, 150*time.Second, "the held message Seen once the turn ends")
	// A batch in flight: the app has the frame but has not started the turn.
	records := filepath.Join(r.f.root, "fakeclaude", "records")
	if err := os.WriteFile(filepath.Join(records, "hold"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	landsBefore := len(traceLines(conn, " land bat_"))
	third := r.sendTo(c.MemberID, "dt-a2 third")
	r.f.waitFor(30*time.Second, func() bool { return len(traceLines(conn, " land bat_")) > landsBefore }, "the in-flight landing")
	before := len(traceLines(conn, " land_started "))
	lands := traceLines(conn, " land bat_")
	batch := batchRE.FindString(lands[len(lands)-1])
	r.waitTrace(host, regexp.MustCompile(` prompt `+batch+` sent to `), 20*time.Second, "the host hands the frame to the app")
	if got := traceLines(host, " turn started for "+batch); len(got) != 0 {
		t.Fatalf("fixture precondition: the turn started while the app was held: %v", got)
	}
	// Close the link: stop the worker with the batch in flight.
	if res := r.command(c.MemberID, "stop", nil); res.Status != http.StatusCreated {
		t.Fatalf("fixture precondition: stop refused: %d %s", res.Status, res.Body)
	}
	r.waitTrace(conn, regexp.MustCompile(` land_dropped `+batch+`: \S`), 40*time.Second, "the connector logs the dropped batch")
	r.waitTrace(conn, regexp.MustCompile(` link down \S+: \S`), 40*time.Second, "the connector logs the closed link")
	r.waitTrace(host, regexp.MustCompile(` `+c.MemberID+` land_dropped `+batch+`: \S`), 40*time.Second, "the host logs the dropped batch")
	_ = os.Remove(filepath.Join(records, "hold")) // after the drop: a released hold would start the turn
	// Start again: the unseen message re-lands with a new batch and its rows.
	if res := r.command(c.MemberID, "start", nil); res.Status != http.StatusCreated {
		t.Fatalf("fixture precondition: start refused: %d %s", res.Status, res.Body)
	}
	r.waitSeen(c.MemberID, third.ID, 90*time.Second, "the dropped message Seen after the restart")
	if after := len(traceLines(conn, " land_started ")); after <= before {
		t.Errorf("no land_started after the re-landing (%d lines, %d before)", after, before)
	}
	if len(traceLines(conn, " link up ")) < 2 {
		t.Errorf("want a link up line for each opening of the link:\n%s", strings.Join(readLines(conn), "\n"))
	}
}

// A-3 (T-1, T-2; AT-279's shape): clear the worker with a batch in flight, then
// send. The trace names where the next batch stops, or shows it landing: after
// the clear the connector trace always says what it did with the new mail.
func TestDelivtraceA3ClearWithBatchInFlight(t *testing.T) {
	t.Parallel()
	r := newIhRoom(t)
	c := r.worker("dt-a3")
	conn := r.connTracePath(c.MemberID)
	records := filepath.Join(r.f.root, "fakeclaude", "records")
	if err := os.WriteFile(filepath.Join(records, "hold"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r.sendTo(c.MemberID, "dt-a3 first")
	r.waitTrace(conn, regexp.MustCompile(` land bat_[0-9a-z]+ attempt `), 30*time.Second, "a batch in flight")
	clearedAt := time.Now()
	if res := r.command(c.MemberID, "clear", nil); res.Status != http.StatusCreated {
		t.Fatalf("fixture precondition: clear refused: %d %s", res.Status, res.Body)
	}
	_ = os.Remove(filepath.Join(records, "hold"))
	second := r.sendTo(c.MemberID, "dt-a3 second")
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		if landSeen(r.f, second.ID, c.MemberID) {
			break
		}
		time.Sleep(time.Second)
	}
	var after []string
	for _, l := range readLines(conn) {
		if l != "" && !traceAt(t, l).Before(clearedAt) {
			after = append(after, l)
		}
	}
	named := false
	for _, l := range after {
		if strings.Contains(l, " held: ") || strings.Contains(l, " land bat_") || strings.Contains(l, " land_started ") {
			named = true
		}
	}
	if !named {
		t.Errorf("after the clear the trace says nothing about the new mail (seen=%v):\n%s", landSeen(r.f, second.ID, c.MemberID), strings.Join(after, "\n"))
	}
	if landSeen(r.f, second.ID, c.MemberID) && len(traceLines(conn, " land_started ")) == 0 {
		t.Errorf("the message was Seen but the trace has no land_started")
	}
}

// A-4 (interfaces, T-5): a trace past 1 MiB rotates to .trace.1 and the file
// restarts; with the trace path unwritable, mail still lands and the connector
// reports it in its diagnostics once.
func TestDelivtraceA4RotationAndWriteFailure(t *testing.T) {
	t.Parallel()
	r := newIhRoom(t)
	c := r.worker("dt-a4")
	conn := r.connTracePath(c.MemberID)
	first := r.sendTo(c.MemberID, "dt-a4 first")
	r.waitSeen(c.MemberID, first.ID, 60*time.Second, "the first message Seen")
	r.waitTrace(conn, regexp.MustCompile(` land_started `), 20*time.Second, "the first landing traced")
	// Fill the trace past 1 MiB with valid lines.
	f, err := os.OpenFile(conn, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("the connector's trace file is missing: %v", err)
	}
	filler := fmt.Sprintf("%s held: no link\n", time.Now().UTC().Format("2006-01-02T15:04:05.000Z"))
	for written := 0; written < 1<<20+4096; written += len(filler) {
		if _, err := f.WriteString(filler); err != nil {
			t.Fatal(err)
		}
	}
	f.Close()
	second := r.sendTo(c.MemberID, "dt-a4 second")
	r.waitSeen(c.MemberID, second.ID, 60*time.Second, "the second message Seen")
	r.f.waitFor(20*time.Second, func() bool { _, err := os.Stat(conn + ".1"); return err == nil }, "the old trace rotated to .trace.1")
	if st, err := os.Stat(conn); err != nil || st.Size() >= 1<<20 {
		t.Errorf("the trace did not restart after rotation: %v %v", st, err)
	}
	// An unwritable trace path: the file is replaced by a directory.
	_ = os.Remove(conn)
	_ = os.Remove(conn + ".1")
	if err := os.Mkdir(conn, 0o700); err != nil {
		t.Fatal(err)
	}
	third := r.sendTo(c.MemberID, "dt-a4 third")
	r.waitSeen(c.MemberID, third.ID, 60*time.Second, "mail still lands with the trace unwritable")
	problems := filepath.Join(r.f.teamup(), "logs", "connectors", c.MemberID+".log")
	r.f.waitFor(30*time.Second, func() bool { return len(traceLines(problems, "Couldn't write the delivery trace")) > 0 }, "a diagnostic line for the failed trace write")
	fourth := r.sendTo(c.MemberID, "dt-a4 fourth")
	r.waitSeen(c.MemberID, fourth.ID, 60*time.Second, "the next message Seen too")
	if got := len(traceLines(problems, "Couldn't write the delivery trace")); got != 1 {
		t.Errorf("want one diagnostic line per hour, got %d", got)
	}
}
