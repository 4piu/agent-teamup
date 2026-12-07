//go:build acceptance

package scaledisk

import (
	"bytes"
	"database/sql"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// lineSlack is the most one line may add to a file: a driver line is 1024
// bytes of text plus the connector's timestamp prefix.
const lineSlack = 1024 + 40

// a week at 30 agents at the defaults. The room's own
// Server.log has no bulk writer a tester can drive.
func TestWeekOfLogsWithThirtyAgents(t *testing.T) {
	members, mb := envInt("SD_MEMBERS", 30), envInt("SD_MB", 60)
	t.Logf("SCALE members=%d connector_mib=%d plugin_mib=%d (contract: 30 / 60)", members, mb, mb)
	f := newFixture(t)
	f.up()
	plugins := []*logPlugin{f.installLogPlugin("sd.logplugin"), f.installLogPlugin("sd.logplugin2")}
	for _, p := range plugins {
		p.enable()
	}
	var drivers []*driver
	for i := 0; i < members; i++ {
		drivers = append(drivers, f.startDriver("attached", fmt.Sprintf("c%02d", i), fmt.Sprintf("sd-a1-%02d", i),
			"-bytes", fmt.Sprint(mb*mib), "-line", "1024"))
	}
	var wg sync.WaitGroup
	for _, p := range plugins {
		wg.Add(1)
		go func(p *logPlugin) {
			defer wg.Done()
			p.send(20*time.Minute, map[string]any{"op": "lines", "n": mb * 1024, "bytes": 1024, "tag": "p"})
		}(p)
	}
	wg.Wait()
	for i, d := range drivers {
		last, _ := d.wait(t, 30*time.Minute)
		current := filepath.Join(f.logs(), "connectors", d.member+".log")
		checkRotation(t, current, 3, 10*mib, lineSlack)
		seqs, bad := sequences(t, current)
		if len(bad) > 0 {
			t.Errorf("connector %d: %d split or foreign lines, first: %s", i, len(bad), bad[0])
		}
		if err := contiguousTo(seqs[fmt.Sprintf("c%02d", i)], last); err != nil {
			t.Errorf("connector %d (%s): %v", i, d.member, err)
		}
	}
	for _, p := range plugins {
		checkRotation(t, p.stderrLog(), 3, 10*mib, lineSlack)
		seqs, bad := sequences(t, p.stderrLog())
		if len(bad) > 0 {
			t.Errorf("%s: %d split or foreign lines, first: %s", p.id, len(bad), bad[0])
		}
		if err := contiguousTo(seqs["p"], mb*1024); err != nil {
			t.Errorf("%s: %v", p.id, err)
		}
	}
	if limit := int64(members+3) * 40 * mib; duBytes(t, f.logs()) > limit {
		t.Errorf("logs/ uses %d bytes, over (members+3) x 40 MiB = %d", duBytes(t, f.logs()), limit)
	}
}

// two connector processes for one member write to one log through 20
// Rotations: every line still in the kept files is present once, whole.
func TestTwoProcessesOneMember(t *testing.T) {
	f := newFixture(t)
	f.up()
	f.setConfig("log_max_bytes", "65536")
	lines := envInt("SD_LOG_LINES", 3000)
	// Both processes start writing at the same instant, so their lines interleave.
	at := fmt.Sprint(time.Now().Add(8 * time.Second).UnixMilli())
	a := f.startDriver("attached", "a", "logging-shared-room", "-lines", fmt.Sprint(lines), "-line", "1024", "-stay", "1s", "-at", at)
	b := f.startDriver("attached", "b", "logging-shared-room", "-lines", fmt.Sprint(lines), "-line", "1024", "-stay", "1s", "-at", at)
	lastA, _ := a.wait(t, 5*time.Minute)
	lastB, _ := b.wait(t, 5*time.Minute)
	if a.member != b.member || a.member == "" || a.member == "none" {
		t.Fatalf("fixture precondition: both processes must be one member, got %q and %q", a.member, b.member)
	}
	current := filepath.Join(f.logs(), "connectors", a.member+".log")
	seqs, bad := sequences(t, current)
	if len(bad) > 0 {
		t.Errorf("%d split or foreign lines, first: %s", len(bad), bad[0])
	}
	if got := len(rotated(t, current)); got < 2 {
		t.Fatalf("fixture precondition: the log never rotated (%d files); 20 rotations were required", got)
	}
	if len(seqs["a"]) == 0 || len(seqs["b"]) == 0 {
		t.Fatalf("fixture precondition: both writers must be in the kept files (a %d lines, b %d); they did not overlap", len(seqs["a"]), len(seqs["b"]))
	}
	// What is kept is a suffix of the global order, so each writer's kept lines
	// are consecutive, with none missing and none twice, ending at its last.
	if err := contiguousTo(seqs["a"], lastA); err != nil {
		t.Errorf("writer a: %v", err)
	}
	if err := contiguousTo(seqs["b"], lastB); err != nil {
		t.Errorf("writer b: %v", err)
	}
}

// a plugin panics while its stderr log is rotating, and the room child is
// Killed with SIGQUIT after a rotation: each trace lands in a file.
func TestPanicTraceSurvivesRotation(t *testing.T) {
	f := newFixture(t)
	f.up()
	f.setConfig("log_max_bytes", "65536")
	lp := f.installLogPlugin("sd.logplugin")
	lp.enable()
	lp.send(time.Minute, map[string]any{"op": "lines", "n": 200, "bytes": 1024, "tag": "p"})
	lp.send(10*time.Second, map[string]any{"op": "panic", "tag": "rotation"})
	f.waitFor(30*time.Second, func() bool {
		for _, name := range rotated(t, lp.stderrLog()) {
			data, _ := os.ReadFile(name)
			if bytes.Contains(data, []byte("scaledisk-test-panic rotation")) && bytes.Contains(data, []byte("goroutine ")) {
				return true
			}
		}
		return false
	}, "the plugin's panic trace in its current or .1 stderr log")
	for _, name := range rotated(t, lp.stderrLog()) {
		if strings.HasSuffix(name, ".stderr.log.2") || strings.HasSuffix(name, ".stderr.log.3") {
			data, _ := os.ReadFile(name)
			if bytes.Contains(data, []byte("scaledisk-test-panic rotation")) {
				t.Errorf("the trace is in %s, not in the current or the just-rotated file", name)
			}
		}
	}
}

// the room's own log rotates across starts and keeps the goroutine dump
// Of a SIGQUIT in the current or the just-rotated file.
func TestRoomLogDumpAfterRotation(t *testing.T) {
	notRoot(t)
	f := newFixture(t)
	f.up()
	f.setConfig("log_max_bytes", "65536")
	serverLog := filepath.Join(f.logs(), "server.log")
	cycles := envInt("SD_LOG_ROTATION_CYCLES", 6)
	for i := 0; i < cycles; i++ {
		pid := f.roomPID()
		if err := syscall.Kill(pid, syscall.SIGQUIT); err != nil {
			t.Fatal(err)
		}
		f.waitFor(30*time.Second, func() bool { return syscall.Kill(pid, 0) != nil }, "the room child ending after SIGQUIT")
		found := false
		files := rotated(t, serverLog)
		for n, name := range files {
			if n > 1 {
				break
			}
			data, _ := os.ReadFile(name)
			if bytes.Contains(data, []byte("SIGQUIT")) && bytes.Contains(data, []byte("goroutine ")) {
				found = true
			}
		}
		if !found {
			t.Fatalf("cycle %d: no SIGQUIT goroutine dump in server.log or server.log.1 (files %v)", i, files)
		}
		_, _, _ = f.run("stop", "--force")
		f.up()
		if got := len(rotated(t, serverLog)); got > 4 {
			t.Fatalf("cycle %d: server.log has %d files, want at most 4", i, got)
		}
	}
	if _, err := os.Lstat(filepath.Join(f.logs(), "server.previous.log")); err == nil {
		t.Errorf("server.previous.log is still written after log rotation")
	}
}

// While running, log_max_bytes goes to 1 MiB and log_keep to 1.
func TestLoweredLimitsApplyAtNextWrite(t *testing.T) {
	f := newFixture(t)
	f.up()
	f.setConfig("log_max_bytes", fmt.Sprint(2*mib))
	lp := f.installLogPlugin("sd.logplugin")
	lp.enable()
	var drivers []*driver
	for i := 0; i < 2; i++ {
		drivers = append(drivers, f.startDriver("attached", fmt.Sprintf("c%02d", i), fmt.Sprintf("rotating-connection-%d", i),
			"-lines", "100000", "-line", "1024", "-pause", "2ms"))
	}
	lp.send(2*time.Minute, map[string]any{"op": "lines", "n": 7 * 1024, "bytes": 1024, "tag": "p"})
	f.waitFor(2*time.Minute, func() bool {
		return len(rotated(t, lp.stderrLog())) >= 4
	}, "the plugin log holding current and .1-.3 before the change")
	f.setConfig("log_max_bytes", fmt.Sprint(mib))
	f.setConfig("log_keep", "1")
	deadline := time.Now().Add(60 * time.Second)
	for {
		lp.send(30*time.Second, map[string]any{"op": "lines", "n": 1, "bytes": 1024, "tag": "p"})
		ok := len(rotated(t, lp.stderrLog())) <= 2
		for _, d := range drivers {
			if d.member == "" {
				for _, line := range strings.Split(d.out.String(), "\n") {
					if strings.HasPrefix(line, "MEMBER ") {
						d.member = strings.TrimPrefix(line, "MEMBER ")
					}
				}
			}
			ok = ok && d.member != "" && len(rotated(t, filepath.Join(f.logs(), "connectors", d.member+".log"))) <= 2
		}
		if ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("a log still holds more than 2 files 60 s after the change: plugin %v", rotated(t, lp.stderrLog()))
		}
		time.Sleep(time.Second)
	}
	// The file rotated at the change was written under the old limit and may
	// exceed 1 MiB; the new current file may not.
	for _, current := range append([]string{lp.stderrLog()}, filepath.Join(f.logs(), "connectors", drivers[0].member+".log")) {
		if info, err := os.Stat(current); err != nil || info.Size() > mib+lineSlack {
			t.Errorf("%s: current file %v, %v; want at most 1 MiB", current, info, err)
		}
		for _, n := range []string{".2", ".3"} {
			if _, err := os.Lstat(current + n); err == nil {
				t.Errorf("%s%s is still there", current, n)
			}
		}
	}
}

// the room is stopped, log_max_bytes is lowered below an existing plugin
// Log, and the room is started: the plugin starts; the old file is .1.
func TestOversizedLogNeverRefusesStart(t *testing.T) {
	f := newFixture(t)
	f.up()
	lp := f.installLogPlugin("sd.logplugin")
	lp.enable()
	f.down()
	// Precondition: a plugin log above the coming limit, as an earlier run
	// left it (the previous build kept at most 64 KiB, so it cannot be made by
	// running the plugin).
	var stale bytes.Buffer
	for i := 1; stale.Len() < 200*1024; i++ {
		fmt.Fprintf(&stale, "old %08d %s\n", i, strings.Repeat("x", 100))
	}
	if err := os.WriteFile(lp.stderrLog(), stale.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(lp.stderrLog())
	if err != nil || before.Size() < 65536 {
		t.Fatalf("fixture precondition: plugin log %v, %v; want above 64 KiB", before, err)
	}
	f.setConfig("log_max_bytes", "65536")
	_ = os.Remove(filepath.Join(lp.state, "ledger.jsonl"))
	f.up()
	f.waitFor(30*time.Second, func() bool { _, err := os.Stat(filepath.Join(lp.state, "ledger.jsonl")); return err == nil }, "the plugin starting on an oversized log")
	lp.send(time.Minute, map[string]any{"op": "lines", "n": 1, "bytes": 200, "tag": "after"})
	old, err := os.Stat(lp.stderrLog() + ".1")
	if err != nil || old.Size() < 65536 {
		t.Errorf("the old oversized file should now be .1 (%v, %v)", old, err)
	}
	if info, err := os.Stat(lp.stderrLog()); err != nil || info.Size() > 65536 {
		t.Errorf("current plugin log %v, %v; want within the new limit", info, err)
	}
}

// A plugin writes 3 x log_max_bytes with no newline, then a normal line.
func TestNoNewlineStreamIsCutIntoLines(t *testing.T) {
	f := newFixture(t)
	f.up()
	f.setConfig("log_max_bytes", "65536")
	lp := f.installLogPlugin("sd.logplugin")
	lp.enable()
	lp.send(time.Minute, map[string]any{"op": "raw", "bytes": 3 * 65536})
	lp.send(time.Minute, map[string]any{"op": "lines", "n": 1, "bytes": 100, "tag": "tail"})
	f.waitFor(10*time.Second, func() bool {
		data, _ := os.ReadFile(lp.stderrLog())
		return bytes.Contains(data, []byte("tail 00000001 "))
	}, "the normal line after the unbroken bytes")
	files := rotated(t, lp.stderrLog())
	var joined []byte
	for i := len(files) - 1; i >= 0; i-- {
		data, _ := os.ReadFile(files[i])
		joined = append(joined, data...)
	}
	rs := bytes.Count(joined, []byte("r"))
	if rs != 3*65536 {
		t.Fatalf("the files hold %d of the 196608 unbroken bytes (files %v)", rs, files)
	}
	idx := bytes.Index(joined, []byte("tail 00000001 "))
	if idx < 0 || bytes.Contains(joined[:idx], []byte("tail")) || bytes.LastIndexByte(joined[:idx], 'r') != idx-1 && !bytes.HasSuffix(bytes.TrimRight(joined[:idx], "\n"), []byte("r")) {
		t.Errorf("the normal line is not after every unbroken byte")
	}
	for _, name := range files[1:] {
		data, _ := os.ReadFile(name)
		if len(bytes.Trim(data, "r\n")) > 0 && !bytes.Contains(data, []byte("tail")) {
			t.Errorf("%s mixes unbroken bytes with other content", name)
		}
	}
}

// the room starts on an unsupported database with server.log close to its
// Limit: the start reports the database line and the log ends with it.
func TestDatabaseRefusalEndsServerLog(t *testing.T) {
	f := newFixture(t)
	f.up()
	f.down()
	f.setConfig("log_max_bytes", "65536")
	serverLog := filepath.Join(f.logs(), "server.log")
	// Precondition: a log just below its limit, written as whole lines.
	var fill bytes.Buffer
	for fill.Len() < 65536-200 {
		fill.WriteString("Teamup filler line " + strings.Repeat("x", 40) + "\n")
	}
	// The last filler line leaves 10 bytes: the start line cannot fit.
	fill.WriteString(strings.Repeat("y", 65536-10-fill.Len()-1) + "\n")
	if err := os.WriteFile(serverLog, fill.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	var db string
	_ = filepath.WalkDir(f.teamup(), func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == "room.sqlite3" {
			db = path
		}
		return nil
	})
	conn, err := sql.Open("sqlite", db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`INSERT INTO schema_migrations(migration_number, migration_name, checksum_sha256, applied_at_us) VALUES(9999, 'sd_other_version', zeroblob(32), 1)`); err != nil {
		t.Fatalf("fixture precondition: %v", err)
	}
	_, _ = conn.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	conn.Close()
	for _, side := range []string{"-wal", "-shm"} {
		_ = os.Remove(db + side)
	}
	out, errOut, code := f.run("start")
	if code == 0 || !strings.Contains(strings.ToLower(out+errOut), "schema") {
		t.Fatalf("the start did not report the database refusal (exit %d):\n%s", code, out+errOut)
	}
	data, err := os.ReadFile(serverLog)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	last := lines[len(lines)-1]
	if !strings.Contains(strings.ToLower(last), "schema") {
		t.Errorf("server.log ends with %q, not the database line", last)
	}
	if !strings.Contains(strings.ToLower(out+errOut), strings.ToLower(strings.TrimPrefix(last, "teamup: "))) {
		t.Errorf("the start's report %q does not carry the log's last line %q", strings.TrimSpace(out+errOut), last)
	}
	if _, err := os.Lstat(serverLog + ".1"); err != nil {
		t.Errorf("the nearly full log should have rotated to .1 before the start line: %v", err)
	}
}

// logs/ becomes unwritable for one connector while it runs, then is
// Restored: one `Couldn't write` line; the connector keeps going.
func TestUnwritableLogNeverStopsConnector(t *testing.T) {
	notRoot(t)
	f := newFixture(t)
	f.up()
	// A directory that cannot be written stops only what needs a rename or a
	// create: an open file keeps taking appends. The outage is therefore made
	// while rotations are due (65 KiB limit, 4 KiB lines).
	f.setConfig("log_max_bytes", "65536")
	d := f.startDriver("attached", "w", "log-write-failure", "-lines", "600", "-line", "4096", "-pause", "10ms")
	f.waitFor(30*time.Second, func() bool { return strings.Contains(d.out.String(), "MEMBER mem_") }, "the connector attaching")
	dir := filepath.Join(f.logs(), "connectors")
	time.Sleep(500 * time.Millisecond)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1500 * time.Millisecond)
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	last, _ := d.wait(t, 2*time.Minute)
	stderr, _ := os.ReadFile(d.errLog)
	count := strings.Count(string(stderr), "\nCouldn't write ") + btoi(strings.HasPrefix(string(stderr), "Couldn't write "))
	if count != 1 {
		t.Errorf("the connector's stderr has %d `Couldn't write <file>: <reason>.` lines, want 1", count)
	}
	seqs, bad := sequences(t, filepath.Join(dir, d.member+".log"))
	if len(bad) > 0 {
		t.Errorf("split lines after restore: %s", bad[0])
	}
	if n := len(seqs["w"]); n == 0 || seqs["w"][n-1] != last {
		t.Errorf("lines did not resume in the file after restore (last written %d, file ends %v)", last, seqs["w"])
	}
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// `teamup delete --dry-run` after logs have rotated everywhere (destroy scope).
func TestDestroyRecognisesRotatedLogs(t *testing.T) {
	f := newFixture(t)
	f.up()
	f.setConfig("log_max_bytes", "65536")
	lp := f.installLogPlugin("sd.logplugin")
	lp.enable()
	lp.send(time.Minute, map[string]any{"op": "lines", "n": 400, "bytes": 1024, "tag": "p"})
	d := f.startDriver("attached", "c", "removed-log-member", "-lines", "400", "-line", "1024")
	d.wait(t, time.Minute)
	f.startDriver("unattached", "u", "", "-lines", "100", "-line", "1024").wait(t, time.Minute)
	f.down()
	if len(rotated(t, lp.stderrLog())) < 2 || len(rotated(t, filepath.Join(f.logs(), "connectors", d.member+".log"))) < 2 {
		t.Fatalf("fixture precondition: logs did not rotate")
	}
	out, errOut, code := f.run("delete", "--dry-run")
	text := out + errOut
	if code != 0 || strings.Contains(text, "unrecognized") {
		t.Errorf("destroy --dry-run (exit %d) treats Teamup's own logs as unrecognised:\n%s", code, text)
	}
}

// 50 connector processes log before they attach: one shared
// Unattached.log with its rotations, no per-process file.
func TestUnattachedProcessesShareOneLog(t *testing.T) {
	f := newFixture(t)
	f.up()
	// Before its first attach a connector knows no settings and uses the
	// defaults (10 MiB, keep 3): 50 processes write 5 MiB each, well over 20
	// times the limit.
	procs := envInt("SD_ROTATION_PROCS", 50)
	var all []*driver
	for i := 0; i < procs; i++ {
		all = append(all, f.startDriver("unattached", fmt.Sprintf("u%02d", i), "", "-bytes", fmt.Sprint(5*mib), "-line", "1024"))
	}
	for _, d := range all {
		d.wait(t, 5*time.Minute)
	}
	entries, _ := os.ReadDir(filepath.Join(f.logs(), "connectors"))
	for _, e := range entries {
		if e.Name() != "unattached.log" && !strings.HasPrefix(e.Name(), "unattached.log.") {
			t.Errorf("logs/connectors/ holds %s; want only unattached.log and its rotations", e.Name())
		}
	}
	current := filepath.Join(f.logs(), "connectors", "unattached.log")
	if len(rotated(t, current)) < 2 {
		t.Fatalf("fixture precondition: unattached.log never rotated: %v", rotated(t, current))
	}
	checkRotation(t, current, 3, 10*mib, lineSlack)
	if _, bad := sequences(t, current); len(bad) > 0 {
		t.Errorf("%d split or foreign lines, first: %s", len(bad), bad[0])
	}
}

// a member's log and rotations go when it is dismissed; every
// other log is untouched. The worker half (Remove on a managed worker) needs a
// Managed-worker fixture and is listed in the catalog as not covered here.
func TestDismissRemovesMemberLogs(t *testing.T) {
	f := newFixture(t)
	f.up()
	op := f.sender()
	f.setConfig("log_max_bytes", "65536")
	one := f.startDriver("attached", "m1", "scaled-disk-1", "-lines", "400", "-line", "1024")
	two := f.startDriver("attached", "m2", "scaled-disk-2", "-lines", "400", "-line", "1024")
	one.wait(t, time.Minute)
	two.wait(t, time.Minute)
	f.startDriver("unattached", "u", "", "-lines", "50", "-line", "512").wait(t, time.Minute)
	dir := filepath.Join(f.logs(), "connectors")
	first := filepath.Join(dir, one.member+".log")
	if len(rotated(t, first)) < 2 {
		t.Fatalf("fixture precondition: the member log did not rotate")
	}
	othersBefore := map[string]string{}
	for _, name := range append(rotated(t, filepath.Join(dir, two.member+".log")), rotated(t, filepath.Join(dir, "unattached.log"))...) {
		othersBefore[name] = sha256File(t, name)
	}
	m := f.member(op, one.member)
	r := f.do(http.MethodPost, "/v1/members/"+one.member+":dismiss", op, map[string]any{
		"expected_revision": m.Revision, "confirm": true,
		"options": map[string]any{"delete_native_session": false}, "idempotency_key": "dismiss-worker-logs",
	})
	if r.Status >= 300 {
		t.Fatalf("fixture precondition: dismiss: %d %s", r.Status, r.Body)
	}
	f.waitFor(10*time.Second, func() bool { return len(rotated(t, first)) == 0 }, "the dismissed member's log files gone")
	for name, sum := range othersBefore {
		if sha256File(t, name) != sum {
			t.Errorf("%s changed by a dismissal of another member", name)
		}
	}
}
