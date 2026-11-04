//go:build acceptance

package followup

import (
	"context"
	"crypto/rand"
	byteorder "encoding/binary"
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

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// SCALECONN Codex cases (A-1, A-2, A-3, A-10). The connector is the real
// `connector codex mcp` serving root conversations whose rollouts the test
// writes (a controlled peer; no Codex CLI is run), as protocolClientJoin does.

// uuidV7 makes a UUID v7 whose embedded time is at.
func uuidV7(at time.Time, n int) string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	ms := uint64(at.UnixMilli())
	var ts [8]byte
	byteorder.BigEndian.PutUint64(ts[:], ms<<16)
	copy(b[:6], ts[:6])
	b[6] = 0x70 | b[6]&0x0f
	b[8] = 0x80 | b[8]&0x3f
	b[10], b[11] = byte(n>>8), byte(n)
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

type codexHome struct {
	root string
}

func newCodexHome(t *testing.T) *codexHome {
	t.Helper()
	// tmpfs: directory access times follow relatime there, which the cases read
	root, err := os.MkdirTemp("/tmp", "scaleconn-codex-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	return &codexHome{root: root}
}

func (h *codexHome) dayDir(day time.Time) string {
	return filepath.Join(h.root, "sessions", day.Format("2006"), day.Format("01"), day.Format("02"))
}

// rollout writes a rollout file for thread under the day folder of at.
func (h *codexHome) rollout(t *testing.T, thread string, at time.Time, lines ...string) string {
	t.Helper()
	dir := h.dayDir(at)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-"+at.Format("2006-01-02T15-04-05")+"-"+thread+".jsonl")
	body := fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"source":"cli"}}`+"\n", thread) + strings.Join(lines, "")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func taskLine(kind, turn string, at time.Time) string {
	return fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":%q,"turn_id":%q}}`+"\n", at.UTC().Format(time.RFC3339Nano), kind, turn)
}

// codexPeer starts the Codex connector as Codex does, over MCP.
func (f *fixture) codexPeer(h *codexHome) (*mcp.ClientSession, int) {
	f.t.Helper()
	cmd := exec.Command(f.executable(), "connector", "codex", "mcp", "--codex-bin", "/bin/false", "--expected-room-id", f.projectID())
	cmd.Dir = f.project
	cmd.Env = append(append([]string{}, f.env...), "CODEX_HOME="+h.root, "GODEBUG=gctrace=1")
	if log, err := os.Create(filepath.Join(f.root, "connector-gc.log")); err == nil {
		cmd.Stderr = log
		f.t.Cleanup(func() { _ = log.Close() })
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "scaleconn-codex-peer", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		f.t.Fatalf("fixture precondition: connect the Codex connector: %v", err)
	}
	f.t.Cleanup(func() { _ = session.Close() })
	return session, cmd.Process.Pid
}

func (f *fixture) codexCall(session *mcp.ClientSession, thread, tool string, args map[string]any) (string, bool) {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args, Meta: mcp.Meta{"threadId": thread}})
	if err != nil {
		f.t.Fatalf("fixture precondition: Codex connector %s for %s: %v", tool, thread, err)
	}
	var text []string
	for _, part := range result.Content {
		if p, ok := part.(*mcp.TextContent); ok {
			text = append(text, p.Text)
		}
	}
	return strings.Join(text, "\n"), result.IsError
}

func (f *fixture) codexJoin(session *mcp.ClientSession, thread string) string {
	f.t.Helper()
	text, failed := f.codexCall(session, thread, "join", map[string]any{"session_id": thread, "idempotency_key": "scaleconn-join-" + thread[len(thread)-8:]})
	if failed || !strings.Contains(text, "joined_ready") {
		f.t.Fatalf("fixture precondition: join %s: %v %s", thread, failed, text)
	}
	return text
}

// activityOf is the room's activity status for member.
func (f *fixture) activityOf(member string) string {
	f.t.Helper()
	var out struct {
		Members []struct {
			ID       string `json:"id"`
			Activity *struct {
				Status string `json:"status"`
			} `json:"activity"`
		} `json:"members"`
	}
	f.do("GET", "/v1/members", f.operator(), nil).decode(f.t, &out)
	for _, m := range out.Members {
		if m.ID == member && m.Activity != nil {
			return m.Activity.Status
		}
	}
	return ""
}

func (f *fixture) agentMembers() []string {
	var ids []string
	for _, m := range f.members(f.operator()) {
		if m.Kind == "agent" && m.Membership == "active" {
			ids = append(ids, m.ID)
		}
	}
	return ids
}

// A-1 (R-1): ~/.codex/sessions with 5,000 rollouts in 180 date folders; one
// connector serves 30 joined threads. After each thread's first search no
// directory outside its own three date folders is listed (a listing updates a
// directory's access time on this tmpfs; the test sets every access time to the
// past and reads them again), and activity still shows within 2 s. The 10 min of
// the contract are 90 s here.
func TestScaleconnA1CodexRolloutSearch(t *testing.T) {
	f := newFixture(t)
	f.up()
	h := newCodexHome(t)
	start := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	own := map[string]bool{}
	var threads []string
	for k := 0; k < 30; k++ {
		day := start.AddDate(0, 0, k*6)
		thread := uuidV7(day, k)
		threads = append(threads, thread)
		h.rollout(t, thread, day)
		for d := -1; d <= 1; d++ {
			own[h.dayDir(day.AddDate(0, 0, d))] = true
		}
	}
	for i := 0; i < 5000-30; i++ {
		day := start.AddDate(0, 0, i%180)
		h.rollout(t, uuidV7(day, 1000+i), day.Add(time.Duration(i)*time.Second))
	}
	session, _ := f.codexPeer(h)
	for _, thread := range threads {
		f.codexJoin(session, thread)
	}
	time.Sleep(5 * time.Second) // each thread's first search is done
	past := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	var dirs []string
	_ = filepath.WalkDir(filepath.Join(h.root, "sessions"), func(path string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			dirs = append(dirs, path)
		}
		return nil
	})
	// set the times after the walk: setting them inside the walk made the walk's own listing of each folder reset them
	for _, dir := range dirs {
		_ = os.Chtimes(dir, past, time.Now())
	}
	time.Sleep(90 * time.Second)
	listed := 0
	for _, dir := range dirs {
		if filepath.Dir(filepath.Dir(filepath.Dir(dir))) != filepath.Join(h.root, "sessions") || own[dir] {
			continue
		}
		info, err := os.Stat(dir)
		if err != nil {
			continue
		}
		if at := atimeOf(info); at.After(past.Add(time.Hour)) {
			listed++
		}
	}
	if listed != 0 {
		t.Errorf("SCALECONN_PRODUCT_FAILURE: %d date folders outside the threads' own three were listed during 90 s", listed)
	}
	// activity still shows within 2 s of a change in the active thread's rollout
	members := f.agentMembers()
	if len(members) != 30 {
		t.Fatalf("fixture precondition: 30 joined members, got %d", len(members))
	}
	// the active thread is the last one joined (the earlier attachments retire: connector.md section 1; Alice's ruling)
	lastDay := start.AddDate(0, 0, 29*6)
	path := filepath.Join(h.dayDir(lastDay), "rollout-"+lastDay.Format("2006-01-02T15-04-05")+"-"+threads[29]+".jsonl")
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	_, _ = file.WriteString(taskLine("task_started", "turn-a1", now))
	file.Close()
	f.waitFor(2*time.Second, func() bool {
		for _, m := range members {
			if f.activityOf(m) == "busy" {
				return true
			}
		}
		return false
	}, "SCALECONN_PRODUCT_FAILURE: a thread's activity shows busy within 2 s of its rollout changing")
}

// atimeOf is the access time of a file (Linux).
func atimeOf(info os.FileInfo) time.Time {
	stat := info.Sys().(*syscall.Stat_t)
	return time.Unix(stat.Atim.Sec, stat.Atim.Nsec)
}

// searchBursts watches probe, a date folder that only a search of the whole
// sessions tree lists. Each time its access time moves it records the time and
// sets it back to the past.
func searchBursts(t *testing.T, probe string, stop <-chan struct{}) func() []time.Time {
	t.Helper()
	past := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	_ = os.Chtimes(probe, past, time.Now())
	var mu sync.Mutex
	var bursts []time.Time
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(100 * time.Millisecond):
			}
			if info, err := os.Stat(probe); err == nil && atimeOf(info).After(past.Add(time.Hour)) {
				mu.Lock()
				if n := len(bursts); n == 0 || time.Since(bursts[n-1]) > 2*time.Second {
					bursts = append(bursts, time.Now())
				}
				mu.Unlock()
				_ = os.Chtimes(probe, past, time.Now())
			}
		}
	}()
	return func() []time.Time { mu.Lock(); defer mu.Unlock(); return append([]time.Time(nil), bursts...) }
}

// A-2 (R-1): a thread whose rollout is not found. Searches of the whole tree
// are at least 30 s apart, and busy shows within 31 s of the rollout appearing.
func TestScaleconnA2MissingRolloutSearchSpacing(t *testing.T) {
	f := newFixture(t)
	f.up()
	h := newCodexHome(t)
	day := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	thread := uuidV7(day, 7)
	path := h.rollout(t, thread, day)
	decoy := h.dayDir(day.AddDate(0, 0, 40))
	if err := os.MkdirAll(decoy, 0o700); err != nil {
		t.Fatal(err)
	}
	h.rollout(t, uuidV7(day.AddDate(0, 0, 40), 8), day.AddDate(0, 0, 40))
	session, _ := f.codexPeer(h)
	f.codexJoin(session, thread)
	members := f.agentMembers()
	stop := make(chan struct{})
	defer close(stop)
	bursts := searchBursts(t, decoy, stop)
	if err := os.Remove(path); err != nil { // the rollout is not found
		t.Fatal(err)
	}
	time.Sleep(75 * time.Second)
	got := bursts()
	if len(got) < 2 {
		t.Errorf("fixture precondition: %d whole-tree searches seen in 75 s, want at least 2 to compare their spacing", len(got))
	}
	tooClose := 0
	shortest := time.Hour
	for i := 1; i < len(got); i++ {
		if gap := got[i].Sub(got[i-1]); gap < 29*time.Second {
			tooClose++
			if gap < shortest {
				shortest = gap
			}
		}
	}
	if tooClose > 0 {
		t.Errorf("SCALECONN_PRODUCT_FAILURE: %d of %d whole-tree searches came less than 30 s after the previous one while the rollout is missing (shortest gap %s)", tooClose, len(got)-1, shortest)
	}
	// the rollout appears with its first turn
	h.rollout(t, thread, day, taskLine("task_started", "turn-a2", time.Now()))
	appeared := time.Now()
	f.waitFor(31*time.Second, func() bool { return f.activityOf(members[0]) == "busy" },
		"SCALECONN_PRODUCT_FAILURE: busy shows within 31 s of the rollout appearing")
	_ = appeared
}

// A-3 (R-1): the followed rollout is deleted and a newer one for the thread is
// written; the connector follows the new file.
func TestScaleconnA3NewerRolloutFollowed(t *testing.T) {
	f := newFixture(t)
	f.up()
	h := newCodexHome(t)
	day := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	thread := uuidV7(day, 9)
	path := h.rollout(t, thread, day, taskLine("task_started", "turn-old", day), taskLine("task_complete", "turn-old", day.Add(time.Minute)))
	session, _ := f.codexPeer(h)
	f.codexJoin(session, thread)
	members := f.agentMembers()
	f.waitFor(5*time.Second, func() bool { return f.activityOf(members[0]) == "idle" }, "the connector follows the first rollout (idle)")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	h.rollout(t, thread, day.Add(2*time.Hour), taskLine("task_started", "turn-new", time.Now()))
	f.waitFor(32*time.Second, func() bool { return f.activityOf(members[0]) == "busy" },
		"the connector follows the newer rollout (busy) at its next search")
}

func rssKB(t *testing.T, pid int) int64 {
	t.Helper()
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if v, ok := strings.CutPrefix(line, "VmRSS:"); ok {
			var n int64
			fmt.Sscanf(strings.TrimSpace(v), "%d", &n)
			return n
		}
	}
	return 0
}

// A-10 (R-5): one Codex app-server's connector serves 1,000 distinct threads
// in turn, then returns to the first. No call is refused; its memory after
// 1,000 threads is within 10% of that after 300.
func TestScaleconnA10ThousandThreads(t *testing.T) {
	f := newFixture(t)
	f.up()
	h := newCodexHome(t)
	day := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	var threads []string
	for i := 0; i < 1000; i++ {
		thread := uuidV7(day.AddDate(0, 0, i%30), 2000+i)
		threads = append(threads, thread)
		h.rollout(t, thread, day.AddDate(0, 0, i%30).Add(time.Duration(i)*time.Second))
	}
	session, pid := f.codexPeer(h)
	var live300 int64
	var rss300 int64
	for i, thread := range threads {
		text, failed := f.codexCall(session, thread, "join", map[string]any{"session_id": thread, "idempotency_key": "scaleconn-join-" + thread[len(thread)-8:]})
		if failed || !strings.Contains(text, "joined_ready") {
			t.Fatalf("SCALECONN_PRODUCT_FAILURE: the call for thread %d was refused: %s", i+1, text)
		}
		if i == 299 {
			live300, rss300 = f.liveHeapAfterForcedGC(t, pid)
		}
	}
	live1000, rss1000 := f.liveHeapAfterForcedGC(t, pid)
	t.Logf("connector in-use heap after a forced collection: %d kB after 300 threads, %d kB after 1,000 (RSS for information: %d kB, %d kB)", live300, live1000, rss300, rss1000)
	if float64(live1000) > float64(live300)*1.10 {
		t.Errorf("SCALECONN_PRODUCT_FAILURE: in-use heap after 1,000 threads (%d kB) is more than 10%% above that after 300 (%d kB)", live1000, live300)
	}
	text, failed := f.codexCall(session, threads[0], "join", map[string]any{"session_id": threads[0], "idempotency_key": "scaleconn-join-" + threads[0][len(threads[0])-8:]})
	if failed || !strings.Contains(text, "joined_ready") {
		t.Errorf("SCALECONN_PRODUCT_FAILURE: returning to the first thread after 1,000 others failed: %s", text)
	}
}

var gcLine = regexp.MustCompile(`^gc \d+ @([0-9.]+)s .*? (\d+)->(\d+)->(\d+) MB`)

// liveHeapAfterForcedGC lets the connector sit idle past the Go runtime's own
// forced collection (every 2 minutes with no other collection; the connector
// runs with GODEBUG=gctrace=1) and returns the live heap that last collection
// left (kB; the trace prints whole MB), with the process's RSS beside it.
func (f *fixture) liveHeapAfterForcedGC(t *testing.T, pid int) (liveKB, rssKB_ int64) {
	t.Helper()
	time.Sleep(135 * time.Second)
	raw, _ := os.ReadFile(filepath.Join(f.root, "connector-gc.log"))
	var live int64 = -1
	var last float64
	for _, line := range strings.Split(string(raw), "\n") {
		if m := gcLine.FindStringSubmatch(line); m != nil {
			at, _ := strconv.ParseFloat(m[1], 64)
			n, _ := strconv.ParseInt(m[4], 10, 64)
			if at >= last {
				last, live = at, n
			}
		}
	}
	if live < 0 {
		t.Fatalf("fixture precondition: no collection in the connector's gc trace")
	}
	return live * 1024, rssKB(t, pid)
}
