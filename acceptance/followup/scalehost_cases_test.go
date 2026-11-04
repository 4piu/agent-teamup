//go:build acceptance && p6one

package followup

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// SCALEHOST A-10 / R-7. Real room and service credentials: events are observed
// on independent service/member streams, never by reading the room database.
func TestSCALEHOSTA10RefreshAuthorizationAndStreamIsolation(t *testing.T) {
	r := newP6Room(t)
	_, agent := r.f.connectOrFatal("scalehost-viewer", "scalehost-viewer")
	path := "/v1/hosts/" + r.host.serviceID + "/candidates:refresh"
	t.Run("non-controller", func(t *testing.T) {
		expectRefusal(t, "refresh", r.f.do(http.MethodPost, path, agent.Handle, nil), 403, "forbidden", "You can't control this worker.")
	})
	t.Run("disconnected", func(t *testing.T) {
		id := "svc_00000000000000000000000000"
		expectRefusal(t, "refresh", r.f.do(http.MethodPost, "/v1/hosts/"+id+"/candidates:refresh", r.owner, nil), 409, "host_not_connected", "The host "+id+" isn't connected.")
	})
	t.Run("body", func(t *testing.T) {
		expectRefusal(t, "refresh", r.f.do(http.MethodPost, path, r.owner, map[string]any{}), 400, "invalid_request", "body is invalid")
	})
	t.Run("query", func(t *testing.T) {
		expectRefusal(t, "refresh", r.f.do(http.MethodPost, path+"?extra=1", r.owner, nil), 400, "invalid_request", "query is invalid")
	})
	t.Run("service-only", func(t *testing.T) {
		other := r.f.installFakeHost("fu.scale-other", "Other host", "claude-stream-json")
		member := r.f.openLedger(agent.Handle, r.f.through(r.owner))
		defer member.stop()
		person := r.f.openLedger(r.f.sender(), r.f.through(r.owner))
		defer person.stop()
		names := []string{}
		for _, h := range []*fakeHost{r.host, other} {
			name := fmt.Sprintf("scale-refresh-%d", time.Now().UnixNano())
			names = append(names, name)
			raw, _ := json.Marshal(map[string]any{"name": name, "kind": "events", "count": 3000})
			if err := os.WriteFile(filepath.Join(h.dir, "cmd", name+".json"), raw, 0600); err != nil {
				t.Fatal(err)
			}
		}
		// Both real streams have time to attach; replay from 0 also covers events
		// admitted between fixture dispatch and the GET becoming readable.
		time.Sleep(200 * time.Millisecond)
		res := r.f.do(http.MethodPost, path, r.owner, nil)
		if res.Status != 204 {
			t.Fatalf("refresh: %d %s", res.Status, res.Body)
		}
		for i, h := range []*fakeHost{r.host, other} {
			var out struct {
				Frames string `json:"frames"`
			}
			r.f.waitFor(actionTimeout, func() bool {
				raw, e := os.ReadFile(filepath.Join(h.dir, "out", names[i]+".json"))
				return e == nil && json.Unmarshal(raw, &out) == nil
			}, "service stream sample")
			got := strings.Contains(out.Frames, "host.candidates_requested")
			if got != (i == 0) {
				t.Errorf("service %s received refresh=%t; target=%t; frames=%s", h.serviceID, got, i == 0, out.Frames)
			}
			if i == 0 && (!strings.Contains(out.Frames, `"resource_type":"host"`) || !strings.Contains(out.Frames, r.host.serviceID)) {
				t.Errorf("wrong hint envelope: %s", out.Frames)
			}
		}
		for _, frames := range []string{member.text(), person.text()} {
			if strings.Contains(frames, "host.candidates_requested") {
				t.Errorf("refresh leaked to person/member stream: %s", frames)
			}
		}
	})
}

// A-6: actual schema/configuration-problem path and live host report. The
// invalid file must not silently replace the previously accepted limit.
func TestSCALEHOSTA6LiveLimitAndInvalidConfiguration(t *testing.T) {
	h := integrationS4Host(t, "off")
	dir := filepath.Join(h.f.root, "home", ".claude", "projects", "scale")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2000; i++ {
		id := fmt.Sprintf("00000000-0000-4000-8000-%012d", i)
		raw := fmt.Sprintf("{\"type\":\"user\",\"cwd\":%q,\"message\":{\"role\":\"user\",\"content\":\"scale %d\"}}\n", h.f.project, i)
		if err := os.WriteFile(filepath.Join(dir, id+".jsonl"), []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
	}
	config := map[string]any{"claude_binary": filepath.Join(h.f.root, "fakeclaude", "claude"), "codex_binary": "/nonexistent/scale-codex", "copilot_binary": "/nonexistent/scale-copilot", "opencode_binary": "/nonexistent/scale-opencode", "max_candidates": 50}
	write := func() { raw, _ := json.Marshal(config); h.f.writeCfg("plugins/"+sessionManagerID+".json", string(raw)) }
	write()
	out, code := h.f.reload()
	if code != 0 {
		t.Fatalf("max_candidates=50 must be accepted through real configuration: %d %s", code, out)
	}
	candidates := func() int {
		var doc struct {
			Hosts []struct {
				Report struct {
					Adapters []struct {
						Adapter    string `json:"adapter"`
						Candidates []any  `json:"candidates"`
					} `json:"adapters"`
				} `json:"report"`
			} `json:"hosts"`
		}
		h.f.do(http.MethodGet, "/v1/hosts", h.owner, nil).decode(t, &doc)
		for _, host := range doc.Hosts {
			for _, app := range host.Report.Adapters {
				if app.Adapter == "claude-stream-json" {
					return len(app.Candidates)
				}
			}
		}
		return -1
	}
	h.f.waitFor(30*time.Second, func() bool { return candidates() == 50 }, "live accepted max_candidates 50")
	config["max_candidates"] = 0
	write()
	out, code = h.f.reload()
	t.Logf("invalid configuration reload exit=%d output=%s", code, out)
	var doc map[string]any
	h.f.do(http.MethodGet, "/v1/config", h.owner, nil).decode(t, &doc)
	raw, _ := json.Marshal(doc)
	problems, _ := json.Marshal(doc["problems"])
	if !strings.Contains(string(problems), "max_candidates") {
		t.Errorf("configuration problem must identify max_candidates: %s", raw)
	}
	if n := candidates(); n != 50 {
		t.Errorf("invalid 0 must preserve 50, got %d", n)
	}
}

// A-6 also checks nonempty lists from every native transport. Claude's physical
// 2,000-transcript and invalid-setting arm is above; this arm makes a limit of
// 50 meaningful for Codex, Copilot and OpenCode rather than accepting empty lists.
func TestSCALEHOSTA6NativeAppLimits(t *testing.T) {
	h := scaleHostWithListCount(t, false, false, 2000)
	counts := func() map[string]int {
		var doc struct {
			Hosts []struct {
				Report struct {
					Adapters []struct {
						Adapter    string `json:"adapter"`
						Candidates []any  `json:"candidates"`
					} `json:"adapters"`
				} `json:"report"`
			} `json:"hosts"`
		}
		h.f.do(http.MethodGet, "/v1/hosts", h.owner, nil).decode(t, &doc)
		out := map[string]int{}
		for _, host := range doc.Hosts {
			for _, a := range host.Report.Adapters {
				out[a.Adapter] = len(a.Candidates)
			}
		}
		return out
	}
	apps := []string{"codex-app-server", "copilot-acp", "opencode-service"}
	// The actual adapter IDs are taken from the frozen adapter offers.
	waitCounts := func(want int) {
		h.f.waitFor(60*time.Second, func() bool {
			d := counts()
			for _, app := range apps {
				if d[app] != want {
					return false
				}
			}
			return true
		}, fmt.Sprintf("all three native app lists have %d candidates", want))
	}
	waitCounts(200)
	t.Logf("before live setting, nonempty native lists: %v", counts())
	path := h.f.cfgPath("plugins/" + sessionManagerID + ".json")
	raw, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	config := map[string]any{}
	if e = json.Unmarshal(raw, &config); e != nil {
		t.Fatal(e)
	}
	config["max_candidates"] = 50
	raw, e = json.Marshal(config)
	if e != nil {
		t.Fatal(e)
	}
	h.f.writeCfg("plugins/"+sessionManagerID+".json", string(raw))
	out, code := h.f.reload()
	if code != 0 {
		t.Fatalf("max_candidates=50 must be accepted for native apps: %d %s", code, out)
	}
	waitCounts(50)
	t.Logf("after live setting, native lists: %v", counts())
	config["max_candidates"] = 0
	raw, e = json.Marshal(config)
	if e != nil {
		t.Fatal(e)
	}
	h.f.writeCfg("plugins/"+sessionManagerID+".json", string(raw))
	out, code = h.f.reload()
	t.Logf("invalid native limit reload exit=%d output=%s", code, out)
	var doc map[string]any
	h.f.do(http.MethodGet, "/v1/config", h.owner, nil).decode(t, &doc)
	problems, _ := json.Marshal(doc["problems"])
	if !strings.Contains(string(problems), "max_candidates") {
		t.Errorf("invalid native limit must expose max_candidates problem: %s", problems)
	}
	for _, app := range apps {
		if n := counts()[app]; n != 50 {
			t.Errorf("invalid zero must preserve %s list at 50; got %d", app, n)
		}
	}
}
