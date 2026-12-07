//go:build acceptance && workerhost && linux

package followup

import (
	"net/http"
	"testing"
	"time"
)

// 10 minutes, 60-second refresh, no dialog. Include the startup read.
func TestNativeListsLaunchAtMostSixPerHour(t *testing.T) {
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
		scaleAssertNativeReadBound(t, scaleReadRows(t, h), []string{"codex", "copilot", "opencode"}, map[string]bool{"thread/list": true, "session/list": true, "/api/session": true}, "startup native reads", 1)
	}
}

// 10 minutes at the 60-second interval; 11 includes startup.
func TestUnavailableCapabilityBackoff(t *testing.T) {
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
		scaleAssertNativeReadBound(t, scaleReadRows(t, h), []string{"fail-codex"}, map[string]bool{"launch": true}, "failed workers do not relaunch", 0)
		if w := h.worker(c.MemberID); w == nil || w.State != "running" {
			t.Fatalf("unrelated Claude worker affected: %+v", w)
		}
	}
}
