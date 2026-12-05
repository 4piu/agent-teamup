//go:build acceptance && p6one && linux

package followup

import (
	"net/http"
	"testing"
	"time"
)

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
