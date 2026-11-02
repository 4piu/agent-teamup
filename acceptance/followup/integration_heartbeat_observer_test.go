//go:build acceptance

package followup

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The observer traces only the test-owned host's public heartbeat requests and
// successful room responses. It never substitutes a capability report time.
func (f *fixture) installHeartbeatObserver(bundle string) {
	template := os.Getenv("FU_HEARTBEAT_OBSERVER")
	if template == "" {
		return
	}
	data, err := os.ReadFile(template)
	if err != nil {
		f.t.Fatal(err)
	}
	entry := filepath.Join(bundle, "teamup-session-manager")
	if err := os.Rename(entry, entry+".real"); err != nil {
		f.t.Fatal(err)
	}
	text := strings.ReplaceAll(string(data), "OUTPUT", strconv.Quote(filepath.Join(f.root, "heartbeats.jsonl")))
	if strings.Contains(text, "STRACE") {
		trace := os.Getenv("FU_HEARTBEAT_STRACE")
		if trace == "" {
			f.t.Fatal("fixture precondition: FU_HEARTBEAT_STRACE names the owned strace executable")
		}
		text = strings.ReplaceAll(text, "STRACE", strconv.Quote(trace))
	}
	data = []byte(text)
	if err := os.WriteFile(entry, data, 0700); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) observedHeartbeat() (int64, bool) {
	data, err := os.ReadFile(filepath.Join(f.root, "heartbeats.jsonl"))
	if err != nil {
		return 0, false
	}
	var at int64
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var row struct {
			At     int64 `json:"at_us"`
			Status int   `json:"status"`
		}
		if json.Unmarshal([]byte(line), &row) != nil || row.Status != 200 {
			return 0, false
		}
		if row.At > at {
			at = row.At
		}
	}
	return at, at > 0
}

// A no-model dry run must prove the observer before native cases rely on it.
func TestIntegrationHeartbeatObserverDryRun(t *testing.T) {
	if os.Getenv("FU_HEARTBEAT_OBSERVER") == "" {
		t.Skip("integration observer opt-in")
	}
	f := newFixture(t)
	f.installSessionManager()
	f.writeCfg("plugins/"+sessionManagerID+".json", `{"claude_binary":"/nonexistent/integration-claude","codex_binary":"/nonexistent/integration-codex","copilot_binary":"/nonexistent/integration-copilot","opencode_binary":"/nonexistent/integration-opencode"}`)
	f.up()
	f.must("plugin", "enable", sessionManagerID, "--json")
	var first int64
	f.waitFor(45*time.Second, func() bool { var ok bool; first, ok = f.observedHeartbeat(); return ok }, "actual host heartbeat request and successful core response")
	f.waitFor(35*time.Second, func() bool { last, ok := f.observedHeartbeat(); return ok && last > first }, "a subsequent actual heartbeat response")
	t.Logf("observer dry run: first=%d; subsequent heartbeat observed", first)
}

// A hung native capability probe is a realistic failure. This diagnostic
// measures the actual heartbeat interval without changing the native cases.
func TestIntegrationHeartbeatSlowCapabilityDiagnostic(t *testing.T) {
	if os.Getenv("FU_HEARTBEAT_OBSERVER") == "" {
		t.Skip("integration observer opt-in")
	}
	f := newFixture(t)
	f.installSessionManager()
	probe := filepath.Join(f.root, "slow-capability")
	if err := os.WriteFile(probe, []byte("#!/bin/sh\nexec sleep 60\n"), 0700); err != nil {
		t.Fatal(err)
	}
	config, err := json.Marshal(map[string]string{"claude_binary": "/nonexistent/integration-claude", "codex_binary": probe, "copilot_binary": "/nonexistent/integration-copilot", "opencode_binary": "/nonexistent/integration-opencode"})
	if err != nil {
		t.Fatal(err)
	}
	f.writeCfg("plugins/"+sessionManagerID+".json", string(config))
	f.up()
	f.must("plugin", "enable", sessionManagerID, "--json")
	var first, last int64
	f.waitFor(90*time.Second, func() bool { var ok bool; first, ok = f.observedHeartbeat(); return ok }, "first actual heartbeat after bounded capability probe")
	f.waitFor(65*time.Second, func() bool { var ok bool; last, ok = f.observedHeartbeat(); return ok && last > first }, "subsequent actual heartbeat after bounded capability probe")
	t.Logf("DIAGNOSTIC: actual successful heartbeat request interval=%s; native acceptance bound remains 32s", time.Duration(last-first)*time.Microsecond)
}
