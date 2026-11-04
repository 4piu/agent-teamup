//go:build acceptance && p6one

package followup

// CLAUDELIST A-1 to A-4 at the real host (spec implementation/2026-11-04-
// claudelist-bounded-conversation-list-contract-claude.md; B-1 to B-3). The
// real session-manager host, with the fake Claude as its program, lists the
// conversations under a scratch Claude config dir ($HOME/.claude) on every
// heartbeat. The observables are the host's report in the room, the host
// process's own read counter (/proc/<pid>/io rchar) and CPU time, and the
// host's log. The unit-level wrapping-reader counts (A-1, A-2, A-3 in the
// spec) are the developer's tests. No model is called, the live room is never
// touched, and the owner's ~/.claude is only read, and only in A-4.
//
// Knobs: CL_N (transcripts, default 200), CL_MB (size of each, default 20),
// CL_MIN (A-4 minutes, default 10). A verdict run sets none.
//
// Run: go test -tags 'acceptance p6one' -count=1 -timeout 60m -v -run TestCL ./acceptance/followup

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

func clKnob(name string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(name)); err == nil && v > 0 {
		return v
	}
	return def
}

func clUUID(i int) string { return fmt.Sprintf("123e4567-e89b-42d3-a456-%012d", i) }

// clTranscript writes one realistic transcript of about size bytes: a summary
// line, the first user line (carrying cwd) within the first 4 KB, then
// assistant and tool-result lines of 2 to 16 KB until the size is reached.
func clTranscript(t *testing.T, path, folder, title string, size int, userAt int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var buf bytes.Buffer
	line := func(m map[string]any) {
		if folder != "" && m["type"] != "summary" {
			m["cwd"] = folder
		}
		raw, _ := json.Marshal(m)
		buf.Write(raw)
		buf.WriteByte('\n')
	}
	if folder != "" {
		line(map[string]any{"type": "summary", "summary": "earlier work", "cwd": folder, "leafUuid": clUUID(0)})
	} else {
		line(map[string]any{"type": "summary", "summary": "earlier work", "leafUuid": clUUID(0)})
	}
	filler := strings.Repeat("tool output line: build step finished in 1.2s, 3 files changed\\n", 120)
	n := 0
	emit := func(role string, extra int) {
		n++
		body := filler[:min(len(filler), 2048+extra)]
		line(map[string]any{"type": role, "uuid": fmt.Sprintf("%s-%d", clUUID(n), n), "timestamp": "2026-11-01T10:00:00.000Z",
			"message": map[string]any{"role": role, "content": []map[string]any{{"type": "text", "text": body}}}})
	}
	for buf.Len() < userAt {
		emit("assistant", buf.Len()%7000)
	}
	line(map[string]any{"type": "user", "uuid": clUUID(999), "timestamp": "2026-11-01T10:00:01.000Z",
		"message": map[string]any{"role": "user", "content": title}})
	for buf.Len() < size {
		if n%3 == 0 {
			emit("user", 0)
		} else {
			emit("assistant", buf.Len()%12000)
		}
		if buf.Len() > 1<<20 {
			if _, err := f.Write(buf.Bytes()); err != nil {
				t.Fatal(err)
			}
			size -= buf.Len()
			buf.Reset()
		}
	}
	if _, err := f.Write(buf.Bytes()); err != nil {
		t.Fatal(err)
	}
}

type clHost struct {
	h   *p6RealHost
	cfg string
}

// hostProc finds the session-manager process of this fixture.
func (c *clHost) hostProc() int {
	c.h.f.t.Helper()
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		cmd, _ := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if bytes.Contains(cmd, []byte("teamup-session-manager")) && bytes.Contains(cmd, []byte(c.h.f.root)) {
			return pid
		}
	}
	c.h.f.t.Fatalf("fixture precondition: no session-manager process for %s", c.h.f.root)
	return 0
}

// counters is the process's bytes read (rchar) and CPU time.
func clCounters(t *testing.T, pid int) (rchar int64, cpu time.Duration) {
	t.Helper()
	io, err := os.ReadFile(fmt.Sprintf("/proc/%d/io", pid))
	if err != nil {
		t.Fatalf("read /proc/%d/io: %v", pid, err)
	}
	for _, l := range strings.Split(string(io), "\n") {
		if strings.HasPrefix(l, "rchar: ") {
			rchar, _ = strconv.ParseInt(strings.TrimPrefix(l, "rchar: "), 10, 64)
		}
	}
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		t.Fatalf("read /proc/%d/stat: %v", pid, err)
	}
	rest := string(stat[bytes.LastIndexByte(stat, ')')+2:])
	fields := strings.Fields(rest)
	ut, _ := strconv.ParseInt(fields[11], 10, 64)
	st, _ := strconv.ParseInt(fields[12], 10, 64)
	return rchar, time.Duration(ut+st) * 10 * time.Millisecond // 100 clock ticks per second
}

type clRow struct {
	Conversation string `json:"conversation"`
	Title        string `json:"title"`
	Folder       string `json:"folder"`
}

// rows is the Claude candidate list in the host's report, in the room.
func (c *clHost) rows() []clRow {
	c.h.f.t.Helper()
	var doc struct {
		Hosts []struct {
			Report struct {
				Adapters []struct {
					Adapter    string  `json:"adapter"`
					Candidates []clRow `json:"candidates"`
				} `json:"adapters"`
			} `json:"report"`
		} `json:"hosts"`
	}
	res := c.h.f.do(http.MethodGet, "/v1/hosts", c.h.owner, nil)
	if res.Status == http.StatusUnauthorized { // the session expired over a long wait
		c.h.owner = c.h.f.operator()
		res = c.h.f.do(http.MethodGet, "/v1/hosts", c.h.owner, nil)
	}
	if res.Status != http.StatusOK || json.Unmarshal(res.Body, &doc) != nil || len(doc.Hosts) != 1 {
		c.h.f.t.Fatalf("GET /v1/hosts = %d %s", res.Status, res.Body)
	}
	for _, a := range doc.Hosts[0].Report.Adapters {
		if a.Adapter == "claude-stream-json" {
			return a.Candidates
		}
	}
	return nil
}

func (c *clHost) hostLog() string {
	data, _ := os.ReadFile(filepath.Join(c.h.f.teamup(), "logs", "plugins", sessionManagerID+".stderr.log"))
	return string(data)
}

// newCLHost starts the real host. Its Claude config dir is HOME/.claude in
// the fixture's disposable home; the test fills it afterwards (a symlink to the
// owner's own history for A-4).
func newCLHost(t *testing.T) *clHost {
	t.Helper()
	h := newP6RealHost(t)
	cfg := filepath.Join(h.f.root, "home", ".claude")
	t.Cleanup(func() { _ = os.RemoveAll(cfg) })
	return &clHost{h: h, cfg: cfg}
}

// waitRows waits for the list to satisfy ok, up to limit.
func (c *clHost) waitRows(limit time.Duration, ok func([]clRow) bool, what string) []clRow {
	c.h.f.t.Helper()
	var last []clRow
	c.h.f.waitFor(limit, func() bool { last = c.rows(); return ok(last) }, what)
	return last
}

// A-1, A-2 and the bounded-read half of A-3 (B-1, B-2, B-3): 200 transcripts,
// the first user line within the first 4 KB. One heartbeat lists all of them
// with the right title and folder, reading no more than 256 KiB of each; a
// heartbeat with no change reads none; one appended file is read alone.
func TestCLA1A2ListBoundedAndCached(t *testing.T) {
	clListCached(t, clKnob("CL_N", 200), clKnob("CL_MB", 20), 1500)
}

// A-2 with the first user line 200 KiB into each transcript (inside the 256 KiB
// cap): a listing that is not cached reads about 200 KiB of every transcript on
// every heartbeat, which the byte count shows even in a short idle window. With
// the user line in the first 4 KB a repeated read is only a few KB and hides.
func TestCLA2DeepTitleCached(t *testing.T) {
	clListCached(t, clKnob("CL_N", 200), 2, 200<<10)
}

func clListCached(t *testing.T, n, mb, userAt int) {
	c := newCLHost(t)
	cfg := c.cfg
	folder := t.TempDir()
	// the host reads some bytes of its own on every heartbeat (its other apps,
	// its state); measure that floor with nothing to list, then allow it
	pid := c.hostProc()
	time.Sleep(5 * time.Second)
	f0, _ := clCounters(t, pid)
	time.Sleep(65 * time.Second)
	f1, _ := clCounters(t, pid)
	floorRate := float64(f1-f0) / 65.0 // bytes per second
	allow := func(window time.Duration) int64 { return int64(floorRate*window.Seconds()*1.5) + 2<<20 }
	t.Logf("the host's own reads with nothing to list: %d bytes in 65 s", f1-f0)
	start := time.Now()
	for i := 1; i <= n; i++ {
		p := filepath.Join(cfg, "projects", "proj-"+strconv.Itoa(i%7), clUUID(i)+".jsonl")
		clTranscript(t, p, folder, fmt.Sprintf("question number %d", i), mb<<20, userAt)
		_ = os.Chtimes(p, time.Now(), time.Now().Add(-time.Duration(n-i)*time.Minute))
	}
	t.Logf("SCALE %d transcripts of %d MiB (%.1f GiB), written in %s", n, mb, float64(n*mb)/1024, time.Since(start).Round(time.Second))
	r0, cpu0 := clCounters(t, pid)
	t0 := time.Now()
	// two heartbeats (30 s each) and 15 s
	rows := c.waitRows(75*time.Second, func(r []clRow) bool { return len(r) == n }, fmt.Sprintf("%d conversations listed (host log: see below)", n))
	r1, cpu1 := clCounters(t, pid)
	t.Logf("first listing after %s: %d bytes read, %s CPU", time.Since(t0).Round(time.Second), r1-r0, (cpu1 - cpu0).Round(10*time.Millisecond))
	// B-1: newest first, right title and folder
	for i, r := range rows {
		want := clUUID(n - i)
		if r.Conversation != want || r.Title != fmt.Sprintf("question number %d", n-i) || r.Folder != folder {
			t.Fatalf("row %d: %+v, want %s %q %s", i, r, want, fmt.Sprintf("question number %d", n-i), folder)
		}
	}
	// the cap: 256 KiB per transcript, plus what the host reads anyway
	if limit := int64(n)*(256<<10) + allow(time.Since(t0)); r1-r0 > limit {
		t.Errorf("A-1: the host read %d bytes to list %d transcripts; the bound is %d (%d x 256 KiB + its own floor)", r1-r0, n, limit, n)
	}
	if log := c.hostLog(); strings.Contains(log, "conversations: ") {
		t.Errorf("A-1: the host logged a failed read:\n%s", log)
	}
	// A-2: two idle heartbeats read no transcript bytes
	time.Sleep(2 * time.Second)
	ra, _ := clCounters(t, pid)
	time.Sleep(65 * time.Second)
	rb, _ := clCounters(t, pid)
	if limit := allow(65 * time.Second); rb-ra > limit {
		t.Errorf("A-2: with no transcript changed, two heartbeats read %d bytes; want no transcript bytes (the host's own floor allows %d)", rb-ra, limit)
	}
	// A-2: one file appended to is read, alone
	changed := filepath.Join(cfg, "projects", "proj-"+strconv.Itoa(1%7), clUUID(1)+".jsonl")
	f, err := os.OpenFile(changed, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"type":"assistant","uuid":"x","message":{"role":"assistant","content":[{"type":"text","text":"one more line"}]}}` + "\n")
	f.Close()
	now := time.Now()
	_ = os.Chtimes(changed, now, now)
	rc, _ := clCounters(t, pid)
	// the same window as the idle one: it holds the heartbeat that reads the changed file
	time.Sleep(65 * time.Second)
	rd, _ := clCounters(t, pid)
	rows = c.waitRows(45*time.Second, func(r []clRow) bool { return len(r) > 0 && r[0].Conversation == clUUID(1) }, "the appended file listed first (newest)")
	if limit := int64(256<<10) + allow(65*time.Second); rd-rc > limit {
		t.Errorf("A-2: after one file changed the host read %d bytes; want its first 256 KiB only (bound %d with the host's own floor)", rd-rc, limit)
	}
}

// A-3 (B-1): a transcript whose first user line lies past 256 KiB is listed
// with an empty title; one with no cwd in its first 256 KiB is not listed.
func TestCLA3TitleAndFolderBounds(t *testing.T) {
	c := newCLHost(t)
	cfg := c.cfg
	folder := t.TempDir()
	p := func(i int) string { return filepath.Join(cfg, "projects", "p", clUUID(i)+".jsonl") }
	clTranscript(t, p(1), folder, "an ordinary question", 1<<20, 1500)
	clTranscript(t, p(2), folder, "a question far down", 2<<20, 300<<10)
	clTranscript(t, p(3), "", "no folder recorded", 1<<20, 1500)
	rows := c.waitRows(75*time.Second, func(r []clRow) bool { return len(r) >= 2 }, "the listable conversations listed")
	got := map[string]clRow{}
	for _, r := range rows {
		got[r.Conversation] = r
	}
	if r := got[clUUID(1)]; r.Title != "an ordinary question" || r.Folder != folder {
		t.Errorf("A-3: ordinary transcript: %+v", r)
	}
	if r, ok := got[clUUID(2)]; !ok || r.Title != "" || r.Folder != folder {
		t.Errorf("A-3: first user line past 256 KiB: want listed with an empty title and the folder, got %+v (listed %v)", r, ok)
	}
	if _, ok := got[clUUID(3)]; ok {
		t.Errorf("A-3: a transcript with no cwd is listed: %+v", got[clUUID(3)])
	}
	if len(rows) != 2 {
		ids := []string{}
		for _, r := range rows {
			ids = append(ids, r.Conversation)
		}
		sort.Strings(ids)
		t.Errorf("A-3: want exactly two rows, got %v", ids)
	}
}

// A-4 (B-1, B-2): the host on the owner's own ~/.claude (read-only), a scratch
// project and room, for CL_MIN minutes of heartbeats: no failed-read line, and
// the host process averages under 5% of one core.
func TestCLA4OwnHistoryTenMinutes(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home")
	}
	own := filepath.Join(home, ".claude")
	if _, err := os.Stat(filepath.Join(own, "projects")); err != nil {
		t.Skip("the owner has no Claude history here")
	}
	minutes := clKnob("CL_MIN", 10)
	c := newCLHost(t)
	if err := os.Symlink(own, c.cfg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(c.cfg) })
	pid := c.hostProc()
	// let the first listing complete: 2 heartbeats
	listed := len(c.waitRows(75*time.Second, func(r []clRow) bool { return len(r) > 0 }, "the owner's conversations listed"))
	r0, cpu0 := clCounters(t, pid)
	t0 := time.Now()
	time.Sleep(time.Duration(minutes) * time.Minute)
	r1, cpu1 := clCounters(t, pid)
	wall := time.Since(t0)
	c.h.owner = c.h.f.operator() // the session has expired over the wait
	share := float64(cpu1-cpu0) / float64(wall)
	t.Logf("A-4: %s: host CPU %s (%.2f%% of one core), %d bytes read, %d conversations listed", wall.Round(time.Second), (cpu1 - cpu0).Round(10*time.Millisecond), share*100, r1-r0, listed)
	if share >= 0.05 {
		t.Errorf("A-4: the host used %.1f%% of one core over %s; want under 5%%", share*100, wall.Round(time.Second))
	}
	if log := c.hostLog(); strings.Contains(log, "Couldn't read Claude Code's conversations") {
		t.Errorf("A-4: the host logged a failed read:\n%s", log)
	}
}
