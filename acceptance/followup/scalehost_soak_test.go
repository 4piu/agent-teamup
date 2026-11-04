//go:build acceptance && p6one

package followup

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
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
	doc, _ := json.Marshal(map[string]any{"claude_binary": filepath.Join(dir, "claude"), "codex_binary": filepath.Join(native, codex), "copilot_binary": filepath.Join(native, "copilot"), "opencode_binary": filepath.Join(native, "opencode")})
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

// A-1: full 1h observation, stopping early only on a decisive violation.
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
	for time.Since(started) < time.Hour {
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
			t.Fatalf("A-1 rchar grew %d bytes at %s, must stay below 64 MiB over hour", growth, time.Since(started))
		}
		if strings.Contains(readLogs(filepath.Join(h.f.teamup(), "logs", "plugins")), "Couldn't read Claude Code's conversations") {
			t.Fatal("A-1 host logged Claude conversation read failure")
		}
	}
	t.Logf("one hour completed; rchar_growth=%d", scaleRChar(t, pid)-before)
}

// A-3: 1h, defaults, no dialog. Count list-bearing temporary processes,
// excluding the initial capability read; reject immediately once >6 is proven.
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
	baseline := len(scaleReadRows(t, h))
	start := time.Now()
	for time.Since(start) < time.Hour {
		time.Sleep(time.Second)
		seen := map[string]map[float64]bool{}
		for _, row := range scaleReadRows(t, h)[baseline:] {
			app := row["app"].(string)
			method := row["method"].(string)
			if method != "thread/list" && method != "session/list" && method != "/api/session" {
				continue
			}
			if seen[app] == nil {
				seen[app] = map[float64]bool{}
			}
			seen[app][row["pid"].(float64)] = true
		}
		for _, app := range []string{"codex", "copilot", "opencode"} {
			if len(seen[app]) > 6 {
				t.Fatalf("A-3 %s temporary list processes=%d at %s; bound 6/hour", app, len(seen[app]), time.Since(start))
			}
		}
	}
}

// A-11: 1h capability failures, defaults. Seven includes the startup probe.
func TestSCALEHOSTA11UnavailableCapabilityBackoff(t *testing.T) {
	t.Parallel()
	h := scaleHost(t, false, true)
	c := h.create("backoff-claude", "sonnet", "medium")
	if got := h.waitCommand(c.MemberID, c.Command.CommandID, 40*time.Second); got.State != "done" {
		t.Fatal(got)
	}
	h.waitState(c.MemberID, "running", 30*time.Second)
	start := time.Now()
	for time.Since(start) < time.Hour {
		time.Sleep(time.Second)
		n := 0
		for _, row := range scaleReadRows(t, h) {
			if row["app"] == "fail-codex" && row["method"] == "launch" {
				n++
			}
		}
		if n > 7 {
			t.Fatalf("A-11 failed Codex capability launches=%d at %s; bound start+6/hour", n, time.Since(start))
		}
		if w := h.worker(c.MemberID); w == nil || w.State != "running" {
			t.Fatalf("unrelated Claude worker affected: %+v", w)
		}
	}
}
