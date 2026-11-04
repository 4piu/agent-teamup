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

// A-1: a week at 30 agents at the defaults (R-1, R-2, R-4). The room's own
// server.log has no bulk writer a tester can drive; its rotation is A-3b.
func TestA1WeekAt30Agents(t *testing.T) {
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

// A-2: two connector processes for one member write to one log through 20
// rotations (R-3): every line still in the kept files is present once, whole.
func TestA2TwoProcessesOneMember(t *testing.T) {
	f := newFixture(t)
	f.up()
	f.setConfig("log_max_bytes", "65536")
	lines := envInt("SD_A2_LINES", 3000)
	// Both processes start writing at the same instant, so their lines interleave.
	at := fmt.Sprint(time.Now().Add(8 * time.Second).UnixMilli())
	a := f.startDriver("attached", "a", "sd-a2-shared", "-lines", fmt.Sprint(lines), "-line", "1024", "-stay", "1s", "-at", at)
	b := f.startDriver("attached", "b", "sd-a2-shared", "-lines", fmt.Sprint(lines), "-line", "1024", "-stay", "1s", "-at", at)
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

// A-3: a plugin panics while its stderr log is rotating, and the room child is
// killed with SIGQUIT after a rotation (R-3): each trace lands in a file.
func TestA3PanicTraceSurvivesRotation(t *testing.T) {
	f := newFixture(t)
	f.up()
	f.setConfig("log_max_bytes", "65536")
	lp := f.installLogPlugin("sd.logplugin")
	lp.enable()
	lp.send(time.Minute, map[string]any{"op": "lines", "n": 200, "bytes": 1024, "tag": "p"})
	lp.send(10*time.Second, map[string]any{"op": "panic", "tag": "A3"})
	f.waitFor(30*time.Second, func() bool {
		for _, name := range rotated(t, lp.stderrLog()) {
			data, _ := os.ReadFile(name)
			if bytes.Contains(data, []byte("scaledisk-test-panic A3")) && bytes.Contains(data, []byte("goroutine ")) {
				return true
			}
		}
		return false
	}, "the plugin's panic trace in its current or .1 stderr log")
	for _, name := range rotated(t, lp.stderrLog()) {
		if strings.HasSuffix(name, ".stderr.log.2") || strings.HasSuffix(name, ".stderr.log.3") {
			data, _ := os.ReadFile(name)
			if bytes.Contains(data, []byte("scaledisk-test-panic A3")) {
				t.Errorf("the trace is in %s, not in the current or the just-rotated file", name)
			}
		}
	}
}

// A-3b: the room's own log rotates across starts and keeps the goroutine dump
// of a SIGQUIT in the current or the just-rotated file (R-3, R-7, R-1).
func TestA3bRoomLogDumpAfterRotation(t *testing.T) {
	notRoot(t)
	f := newFixture(t)
	f.up()
	f.setConfig("log_max_bytes", "65536")
	serverLog := filepath.Join(f.logs(), "server.log")
	cycles := envInt("SD_A3B_CYCLES", 6)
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
		_, _, _ = f.run("server", "down", "--force")
		f.up()
		if got := len(rotated(t, serverLog)); got > 4 {
			t.Fatalf("cycle %d: server.log has %d files, want at most 4", i, got)
		}
	}
	if _, err := os.Lstat(filepath.Join(f.logs(), "server.previous.log")); err == nil {
		t.Errorf("server.previous.log is still written; R-7 retires it")
	}
}

// A-4: while running, log_max_bytes goes to 1 MiB and log_keep to 1 (R-2, R-5).
func TestA4LoweredLimitsApplyAtNextWrite(t *testing.T) {
	f := newFixture(t)
	f.up()
	f.setConfig("log_max_bytes", fmt.Sprint(2*mib))
	lp := f.installLogPlugin("sd.logplugin")
	lp.enable()
	var drivers []*driver
	for i := 0; i < 2; i++ {
		drivers = append(drivers, f.startDriver("attached", fmt.Sprintf("c%02d", i), fmt.Sprintf("sd-a4-conn-%d", i),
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

// A-5: the room is stopped, log_max_bytes is lowered below an existing plugin
// log, and the room is started (R-5): the plugin starts; the old file is .1.
func TestA5OversizedLogNeverRefusesStart(t *testing.T) {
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

// A-6: a plugin writes 3 x log_max_bytes with no newline, then a normal line (R-4).
func TestA6NoNewlineStreamIsCutIntoLines(t *testing.T) {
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

// A-7: the room starts on an unsupported database with server.log close to its
// limit (R-7): the start reports the database line and the log ends with it.
func TestA7DatabaseRefusalEndsServerLog(t *testing.T) {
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
	out, errOut, code := f.run("server", "up", "-d")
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

// A-8: logs/ becomes unwritable for one connector while it runs, then is
// restored (R-6): one `Couldn't write` line; the connector keeps going.
func TestA8UnwritableLogNeverStopsConnector(t *testing.T) {
	notRoot(t)
	f := newFixture(t)
	f.up()
	// A directory that cannot be written stops only what needs a rename or a
	// create: an open file keeps taking appends. The outage is therefore made
	// while rotations are due (65 KiB limit, 4 KiB lines).
	f.setConfig("log_max_bytes", "65536")
	d := f.startDriver("attached", "w", "sd-a8-writer", "-lines", "600", "-line", "4096", "-pause", "10ms")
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
		t.Errorf("the connector's stderr has %d `Couldn't write <file>: <reason>.` lines, want 1 (contract A-8)", count)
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

// A-20: `teamup destroy --dry-run` after logs have rotated everywhere (destroy scope).
func TestA20DestroyRecognisesRotatedLogs(t *testing.T) {
	f := newFixture(t)
	f.up()
	f.setConfig("log_max_bytes", "65536")
	lp := f.installLogPlugin("sd.logplugin")
	lp.enable()
	lp.send(time.Minute, map[string]any{"op": "lines", "n": 400, "bytes": 1024, "tag": "p"})
	d := f.startDriver("attached", "c", "sd-a20-member", "-lines", "400", "-line", "1024")
	d.wait(t, time.Minute)
	f.startDriver("unattached", "u", "", "-lines", "100", "-line", "1024").wait(t, time.Minute)
	f.down()
	if len(rotated(t, lp.stderrLog())) < 2 || len(rotated(t, filepath.Join(f.logs(), "connectors", d.member+".log"))) < 2 {
		t.Fatalf("fixture precondition: logs did not rotate")
	}
	out, errOut, code := f.run("destroy", "--dry-run")
	text := out + errOut
	if code != 0 || strings.Contains(text, "unrecognized") {
		t.Errorf("destroy --dry-run (exit %d) treats Teamup's own logs as unrecognised:\n%s", code, text)
	}
}

// A-21: 50 connector processes log before they attach (R-8): one shared
// unattached.log with its rotations, no per-process file.
func TestA21UnattachedProcessesShareOneLog(t *testing.T) {
	f := newFixture(t)
	f.up()
	// Before its first attach a connector knows no settings and uses the
	// defaults (10 MiB, keep 3): 50 processes write 5 MiB each, well over 20
	// times the limit.
	procs := envInt("SD_A21_PROCS", 50)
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

// A-22: a member's log and rotations go when it is dismissed (R-9); every
// other log is untouched. The worker half (Remove on a managed worker) needs a
// managed-worker fixture and is listed in the catalog as not covered here.
func TestA22DismissRemovesMemberLogs(t *testing.T) {
	f := newFixture(t)
	f.up()
	op := f.sender()
	f.setConfig("log_max_bytes", "65536")
	one := f.startDriver("attached", "m1", "sd-a22-1", "-lines", "400", "-line", "1024")
	two := f.startDriver("attached", "m2", "sd-a22-2", "-lines", "400", "-line", "1024")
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
		"options": map[string]any{"delete_native_session": false}, "idempotency_key": "sd-a22-dismiss",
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
