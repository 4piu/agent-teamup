//go:build acceptance && p6one

package followup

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

// Real host + actual adapter/native transports. Only the native applications
// are replaced with model-free wire peers; their executable launches and
// list requests are recorded separately, so probes cannot masquerade as lists.
func scaleHost(t *testing.T, history bool, failingCodex bool) *p6RealHost {
	return scaleHostWithListCount(t, history, failingCodex, 0)
}

func scaleHostWithListCount(t *testing.T, history bool, failingCodex bool, listCount int) *p6RealHost {
	t.Helper()
	f := newFixture(t)
	f.installSessionManager()
	native := filepath.Join(f.root, "native")
	os.MkdirAll(native, 0700)
	f.goBuildTagged("plugins/session-manager", filepath.Join(native, "peer"), "./acceptance/scalehost-native", "acceptance")
	data, e := os.ReadFile(filepath.Join(native, "peer"))
	if e != nil {
		t.Fatal(e)
	}
	for _, name := range []string{"codex", "copilot", "opencode", "fail-codex"} {
		if e = os.WriteFile(filepath.Join(native, name), data, 0700); e != nil {
			t.Fatal(e)
		}
	}
	if listCount > 0 {
		if e := os.WriteFile(filepath.Join(native, "list-count"), []byte(strconv.Itoa(listCount)), 0600); e != nil {
			t.Fatal(e)
		}
	}
	dir := filepath.Join(f.root, "fakeclaude")
	f.goBuildTagged(".", filepath.Join(dir, "claude"), "./acceptance/followup/fake-claude", "acceptance")
	claudeDir := filepath.Join(f.root, "home", ".claude")
	f.env = append(f.env, "CLAUDE_CONFIG_DIR="+claudeDir)
	if history {
		scaleTranscripts(t, filepath.Join(claudeDir, "projects", "scale"), f.project)
	}
	codex := "codex"
	if failingCodex {
		codex = "fail-codex"
	}
	doc, _ := json.Marshal(map[string]any{"claude_binary": filepath.Join(dir, "claude"), "codex_binary": filepath.Join(native, codex), "copilot_binary": filepath.Join(native, "copilot"), "opencode_binary": filepath.Join(native, "opencode"), "candidate_refresh_ms": 60000})
	f.writeCfg("plugins/"+sessionManagerID+".json", string(doc))
	f.writeCfg("templates.json", `{"claude-worker":{"adapter":"claude-stream-json","model":"sonnet","reasoning_effort":"medium"}}`)
	f.up()
	f.must("plugin", "enable", sessionManagerID, "--json")
	h := &p6RealHost{f: f, owner: f.operator(), records: filepath.Join(dir, "records")}
	f.waitFor(60*time.Second, func() bool {
		var d struct {
			Hosts []struct {
				ID     string          `json:"host_id"`
				Report json.RawMessage `json:"report"`
			} `json:"hosts"`
		}
		res := f.do(http.MethodGet, "/v1/hosts", h.owner, nil)
		if res.Status != 200 || json.Unmarshal(res.Body, &d) != nil || len(d.Hosts) != 1 || string(d.Hosts[0].Report) == "null" {
			return false
		}
		h.hostID = d.Hosts[0].ID
		return true
	}, "SCALEHOST real host report")
	if history {
		var d struct {
			Hosts []struct {
				Report struct {
					Adapters []struct {
						Adapter    string `json:"adapter"`
						Candidates []any  `json:"candidates"`
					} `json:"adapters"`
				} `json:"report"`
			} `json:"hosts"`
		}
		f.do(http.MethodGet, "/v1/hosts", h.owner, nil).decode(t, &d)
		count := 0
		for _, host := range d.Hosts {
			for _, app := range host.Report.Adapters {
				if app.Adapter == "claude-stream-json" {
					count = len(app.Candidates)
				}
			}
		}
		if count != 200 {
			t.Fatalf("fixture precondition: host must see 200 candidates from the 2000 physical transcripts; got %d", count)
		}
	}
	return h
}

func scaleTranscripts(t *testing.T, dir, project string) {
	t.Helper()
	if e := os.MkdirAll(dir, 0700); e != nil {
		t.Fatal(e)
	}
	const total = int64(2 << 30)
	const big = int64(64 << 20)
	small := (total - 20*big) / 1980
	remaining := total
	block := []byte(`{"type":"progress","padding":"` + strings.Repeat("p", 4050) + `"}` + "\n")
	at := time.Now().Add(-24 * time.Hour)
	for i := 0; i < 2000; i++ {
		size := small
		if i < 20 {
			size = big
		}
		if i == 1999 {
			size = remaining
		}
		remaining -= size
		name := filepath.Join(dir, fmt.Sprintf("00000000-0000-4000-8000-%012d.jsonl", i))
		f, e := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			t.Fatal(e)
		}
		head := []byte(fmt.Sprintf("{\"type\":\"user\",\"cwd\":%q,\"message\":{\"role\":\"user\",\"content\":\"scale %04d\"}}\n", project, i))
		if _, e = f.Write(head); e != nil {
			t.Fatal(e)
		}
		left := size - int64(len(head))
		chunk := bytes.Repeat(block, 256)
		for left >= int64(len(chunk)) {
			if _, e = f.Write(chunk); e != nil {
				t.Fatal(e)
			}
			left -= int64(len(chunk))
		}
		for left >= int64(len(block)) {
			if _, e = f.Write(block); e != nil {
				t.Fatal(e)
			}
			left -= int64(len(block))
		}
		// JSON whitespace is valid between complete JSONL records and makes the
		// total byte size exact without a giant record or sparse-file shortcut.
		if left > 0 {
			pad := bytes.Repeat([]byte(" "), int(left))
			pad[len(pad)-1] = '\n'
			if _, e = f.Write(pad); e != nil {
				t.Fatal(e)
			}
		}
		if e = f.Close(); e != nil {
			t.Fatal(e)
		}
		stamp := at.Add(time.Duration(i) * time.Second)
		if e = os.Chtimes(name, stamp, stamp); e != nil {
			t.Fatal(e)
		}
	}
	t.Logf("fixture: 2000 canonical transcripts, %d bytes, 20 x 64 MiB, first user/cwd in first 64 KiB", total)
}
func scaleReadRows(t *testing.T, h *p6RealHost) []map[string]any {
	t.Helper()
	raw, e := os.ReadFile(filepath.Join(h.f.root, "native", "native-reads.jsonl"))
	if e != nil {
		t.Fatal(e)
	}
	var rows []map[string]any
	for _, line := range bytes.Split(bytes.TrimSpace(raw), []byte("\n")) {
		var r map[string]any
		if e = json.Unmarshal(line, &r); e != nil {
			t.Fatal(e)
		}
		rows = append(rows, r)
	}
	return rows
}
func scaleRChar(t *testing.T, pid int) int64 {
	t.Helper()
	raw, e := os.ReadFile(fmt.Sprintf("/proc/%d/io", pid))
	if e != nil {
		t.Fatal(e)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "rchar:") {
			n, e := strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(line, "rchar:")), 10, 64)
			if e != nil {
				t.Fatal(e)
			}
			return n
		}
	}
	t.Fatal("rchar missing")
	return 0
}

// A-1: full 10-minute observation at a 60-second refresh interval.
// Proc I/O belongs to the actual host process, never this observer/test process.
func TestSCALEHOSTA1HourRCharAndThirtyWorkers(t *testing.T) {
	t.Parallel()
	h := scaleHost(t, true, false)
	for i := 0; i < 30; i++ {
		c := h.create(fmt.Sprintf("scale-%02d", i), "sonnet", "medium")
		if got := h.waitCommand(c.MemberID, c.Command.CommandID, 40*time.Second); got.State != "done" {
			t.Fatalf("worker setup: %+v", got)
		}
		h.waitState(c.MemberID, "running", 30*time.Second)
	}
	pid := integrationS4HostPID(t, h.f)
	before := scaleRChar(t, pid)
	db := integrationS4DB(t, h.f)
	beat := func() (int64, int64) {
		var at, timeout int64
		if e := db.QueryRow("SELECT s.last_renewed_at_us,s.expires_at_us-s.last_renewed_at_us FROM plugin_service_sessions s JOIN plugin_service_current_sessions c USING(session_id) WHERE c.service_id=?", h.hostID).Scan(&at, &timeout); e != nil {
			t.Fatal(e)
		}
		return at, timeout / 3
	}
	previous, interval := beat()
	started := time.Now()
	t.Logf("host_pid=%d start_rchar=%d heartbeat_recommendation_us=%d", pid, before, interval)
	for time.Since(started) < 10*time.Minute {
		time.Sleep(time.Second)
		now, nextInterval := beat()
		if now != previous {
			if now-previous > nextInterval+2_000_000 {
				t.Fatalf("heartbeat late by >2s: gap_us=%d interval_us=%d", now-previous, nextInterval)
			}
			previous = now
		}
		if time.Now().UnixMicro()-previous > nextInterval+2_000_000 {
			t.Fatal("heartbeat deadline exceeded without renewal")
		}
		growth := scaleRChar(t, pid) - before
		if growth >= 64<<20 {
			t.Fatalf("A-1 rchar grew %d bytes at %s, must stay below 64 MiB over 10 minutes", growth, time.Since(started))
		}
		if strings.Contains(readLogs(filepath.Join(h.f.teamup(), "logs", "plugins")), "Couldn't read Claude Code's conversations") {
			t.Fatal("A-1 host logged Claude conversation read failure")
		}
	}
	t.Logf("ten minutes completed; rchar_growth=%d", scaleRChar(t, pid)-before)
}

// A-3: 10 minutes, 60-second refresh, no dialog. Include the startup read.
func TestSCALEHOSTA3NativeListsLaunchAtMostSixPerHour(t *testing.T) {
	t.Parallel()
	h := scaleHost(t, false, false)
	var d struct {
		Hosts []struct {
			Report struct {
				Adapters []struct {
					Adapter   string `json:"adapter"`
					Available bool   `json:"available"`
				} `json:"adapters"`
			} `json:"report"`
		} `json:"hosts"`
	}
	h.f.do(http.MethodGet, "/v1/hosts", h.owner, nil).decode(t, &d)
	available := map[string]bool{}
	for _, host := range d.Hosts {
		for _, app := range host.Report.Adapters {
			available[app.Adapter] = app.Available
		}
	}
	for _, id := range []string{"codex-app-server", "copilot-acp", "opencode-service"} {
		if !available[id] {
			t.Fatalf("fixture precondition: wire peer %s must be available: %+v", id, available)
		}
	}
	start := time.Now()
	for time.Since(start) < 10*time.Minute {
		time.Sleep(time.Second)
		scaleAssertNativeReadBound(t, scaleReadRows(t, h), []string{"codex", "copilot", "opencode"}, map[string]bool{"thread/list": true, "session/list": true, "/api/session": true}, "A-3", 1)
	}
}

// A-11: 10 minutes at the 60-second interval; 11 includes startup.
func TestSCALEHOSTA11UnavailableCapabilityBackoff(t *testing.T) {
	t.Parallel()
	h := scaleHost(t, false, true)
	c := h.create("backoff-claude", "sonnet", "medium")
	if got := h.waitCommand(c.MemberID, c.Command.CommandID, 40*time.Second); got.State != "done" {
		t.Fatal(got)
	}
	h.waitState(c.MemberID, "running", 30*time.Second)
	start := time.Now()
	for time.Since(start) < 10*time.Minute {
		time.Sleep(time.Second)
		scaleAssertNativeReadBound(t, scaleReadRows(t, h), []string{"fail-codex"}, map[string]bool{"launch": true}, "A-11", 0)
		if w := h.worker(c.MemberID); w == nil || w.State != "running" {
			t.Fatalf("unrelated Claude worker affected: %+v", w)
		}
	}
}

// Count each list-bearing temporary native process once, including startup;
// compare its actual launch timestamp for the interval oracle.
func scaleAssertNativeReadBound(t *testing.T, rows []map[string]any, apps []string, methods map[string]bool, label string, openingReads int) {
	t.Helper()
	for _, app := range apps {
		first := map[float64]time.Time{}
		seenMethods := map[float64]map[string]bool{}
		for _, row := range rows {
			if row["app"] != app {
				continue
			}
			pid := row["pid"].(float64)
			if seenMethods[pid] == nil {
				seenMethods[pid] = map[string]bool{}
			}
			method := row["method"].(string)
			seenMethods[pid][method] = true
			if !methods[method] {
				continue
			}
			at, err := time.Parse(time.RFC3339Nano, row["at"].(string))
			if err != nil {
				t.Fatal(err)
			}
			prior, ok := first[pid]
			if !ok || at.Before(prior) {
				first[pid] = at
			}
		}
		launches := map[float64]bool{}
		for _, row := range rows {
			if row["app"] != app || row["method"] != "launch" {
				continue
			}
			pid := row["pid"].(float64)
			if _, ok := first[pid]; !ok {
				continue
			}
			at, err := time.Parse(time.RFC3339Nano, row["at"].(string))
			if err != nil {
				t.Fatal(err)
			}
			first[pid] = at
			launches[pid] = true
		}
		if len(launches) != len(first) {
			t.Fatalf("%s %s missing raw launch records for list-bearing processes", label, app)
		}
		if len(first) > 11+openingReads {
			t.Fatalf("%s %s native list/read processes=%d; bound11 plus %d event-stream opening read(s) over10min", label, app, len(first), openingReads)
		}
		type nativeRead struct {
			pid float64
			at  time.Time
		}
		reads := make([]nativeRead, 0, len(first))
		for pid, at := range first {
			reads = append(reads, nativeRead{pid: pid, at: at})
		}
		sort.Slice(reads, func(i, j int) bool { return reads[i].at.Before(reads[j].at) })
		remainingOpeningReads := openingReads
		for i := 1; i < len(reads); i++ {
			gap := reads[i].at.Sub(reads[i-1].at)
			if gap >= 60*time.Second {
				continue
			}
			if remainingOpeningReads > 0 && scaleListOnlyProcess(app, seenMethods[reads[i].pid]) {
				remainingOpeningReads--
				t.Logf("%s %s accepted event-stream opening list read %s after the prior read", label, app, gap)
				continue
			}
			t.Fatalf("%s %s consecutive native list/read starts %s apart; require >=60s except one list-only read per event-stream opening (%s, %s)", label, app, gap, reads[i-1].at, reads[i].at)
		}
	}
}

func scaleListOnlyProcess(app string, methods map[string]bool) bool {
	switch app {
	case "codex":
		return methods["thread/list"] && !methods["model/list"]
	case "opencode":
		return methods["/api/session"] && !methods["/api/model"]
	case "copilot":
		// Copilot's static model catalog means its capability and list-only
		// processes have the same native calls. The per-opening allowance and
		// total bound still admit only one extra process.
		return methods["session/list"]
	default:
		return false
	}
}
