//go:build acceptance

package followup

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The room refuses a session-manager
// file the host can't use, with the schema's own text, and writes nothing. The
// host is the real session-manager; Claude Code is the fake-claude stand-in, so
// no model account is involved.

const settingsRefusalsHostLog = "logs/plugins/teamup.session-manager.stderr.log"

type settingsRefusalsRoom struct {
	f     *fixture
	owner string
}

type settingsRefusalsConfig struct {
	Revision  string          `json:"revision"`
	Problems  []string        `json:"problems"`
	Templates json.RawMessage `json:"templates"`
}

// newSettingsRefusalsRoom installs the session manager with a claude-worker template and,
// when preTemplates is not empty, writes that text as templates.json instead,
// before the room starts (settings-refusals-5, which doesn't wait for the host: at the base a
// host given that file exits, and the case's own assertions must still run).
func newSettingsRefusalsRoom(t *testing.T, preTemplates string, wantHost bool) *settingsRefusalsRoom {
	t.Helper()
	f := newFixture(t)
	var env []string
	for _, kv := range f.env {
		if strings.HasPrefix(kv, "TEAMUP_") || strings.HasPrefix(kv, "OPENCODE") || strings.HasPrefix(kv, "CLAUDE_CODE_") {
			continue
		}
		env = append(env, kv)
	}
	f.env = env
	claudeDir := filepath.Join(f.root, "fakeclaude")
	f.installSessionManager()
	f.goBuildTagged(".", filepath.Join(claudeDir, "claude"), "./acceptance/followup/fake-claude", "acceptance")
	section, _ := json.Marshal(map[string]any{"claude_binary": filepath.Join(claudeDir, "claude")})
	f.writeCfg("plugins/"+sessionManagerID+".json", string(section))
	templates := preTemplates
	if templates == "" {
		doc, _ := json.Marshal(map[string]any{"claude-worker": map[string]any{"adapter": "claude-stream-json", "model": "sonnet", "reasoning_effort": "medium"}})
		templates = string(doc)
	}
	f.writeCfg("templates.json", templates)
	f.up()
	f.must("plugin", "enable", sessionManagerID, "--json")
	r := &settingsRefusalsRoom{f: f, owner: f.operator()}
	if wantHost {
		r.waitHost()
	}
	return r
}

// waitHost waits for the one session-manager host to be listed with its report.
func (r *settingsRefusalsRoom) waitHost() {
	r.f.waitFor(60*time.Second, func() bool { return r.hostConnected() }, "the session-manager host listed with its capability report")
}

func (r *settingsRefusalsRoom) hostConnected() bool {
	var hosts struct {
		Hosts []struct {
			Report json.RawMessage `json:"report"`
		} `json:"hosts"`
	}
	res := r.f.do(http.MethodGet, "/v1/hosts", r.owner, nil)
	return res.Status == http.StatusOK && json.Unmarshal(res.Body, &hosts) == nil && len(hosts.Hosts) == 1 && string(hosts.Hosts[0].Report) != "null"
}

func (r *settingsRefusalsRoom) config(t *testing.T) settingsRefusalsConfig {
	t.Helper()
	var doc settingsRefusalsConfig
	r.f.do(http.MethodGet, "/v1/config", r.owner, nil).decode(t, &doc)
	return doc
}

func (r *settingsRefusalsRoom) hostLog() string {
	raw, _ := os.ReadFile(filepath.Join(r.f.teamup(), filepath.FromSlash(settingsRefusalsHostLog)))
	return string(raw)
}

// refuseTemplates saves one template and expects 422 config_invalid carrying
// wantProblem, with the templates' revision and content unchanged.
func (r *settingsRefusalsRoom) refuseTemplates(t *testing.T, name string, template map[string]any, wantProblem string) {
	t.Helper()
	before := r.config(t)
	put := r.f.do(http.MethodPut, "/v1/config/templates", r.owner, map[string]any{"expected_revision": before.Revision, "values": map[string]any{name: template}})
	if put.Status != http.StatusUnprocessableEntity || !strings.Contains(string(put.Body), `"config_invalid"`) || !strings.Contains(string(put.Body), wantProblem) {
		t.Errorf("%s: want 422 config_invalid with %q, got %d %s", name, wantProblem, put.Status, put.Body)
	}
	after := r.config(t)
	if after.Revision != before.Revision || string(after.Templates) != string(before.Templates) {
		t.Errorf("%s: nothing is written: revision %s -> %s, templates changed = %v", name, before.Revision, after.Revision, string(after.Templates) != string(before.Templates))
	}
}

// reload runs POST /v1/config:reload and returns the outcome and problem lines.
func (r *settingsRefusalsRoom) reload(t *testing.T) (outcome string, problems []string) {
	t.Helper()
	res := r.f.do(http.MethodPost, "/v1/config:reload", r.owner, nil)
	var doc struct {
		Outcome  string   `json:"outcome"`
		Problems []string `json:"problems"`
	}
	res.decode(t, &doc)
	if res.Status != http.StatusOK {
		t.Fatalf("reload: %d %s", res.Status, res.Body)
	}
	return doc.Outcome, doc.Problems
}

func TestSettingsRefusalsOnSaveAndReload(t *testing.T) {
	r := newSettingsRefusalsRoom(t, "", true)
	pluginFile := "plugins/" + sessionManagerID + ".json"
	goodPlugin := r.f.readCfg(pluginFile)

	t.Run("settings-refusals-1 OpenCode template rules", func(t *testing.T) {
		r.refuseTemplates(t, "oc", map[string]any{"adapter": "opencode-service", "sandbox": "workspace-write"},
			"templates.json: /oc/sandbox: value must be 'danger-full-access'")
		r.refuseTemplates(t, "oc", map[string]any{"adapter": "opencode-service", "sandbox": "danger-full-access", "base_instructions": "x"},
			"templates.json: /oc/base_instructions: value must be ''")
	})

	t.Run("settings-refusals-2 Copilot base_instructions", func(t *testing.T) {
		r.refuseTemplates(t, "cp", map[string]any{"adapter": "copilot-acp", "sandbox": "danger-full-access", "base_instructions": "x"},
			"templates.json: /cp/base_instructions: value must be ''")
	})

	t.Run("settings-refusals-3 binary settings on reload", func(t *testing.T) {
		rev := r.config(t).Revision
		refuse := func(value, wantReason string) {
			doc, _ := json.Marshal(map[string]any{"claude_binary": "claude", "codex_binary": value})
			r.f.writeCfg(pluginFile, string(doc))
			outcome, problems := r.reload(t)
			var line string
			for _, p := range problems {
				if strings.Contains(p, ": /codex_binary: ") {
					line = p
				}
			}
			if outcome != "refused" || !strings.Contains(line, sessionManagerID+".json: /codex_binary: ") {
				t.Errorf("codex_binary (%d chars): want a refused reload with a /codex_binary line, got %s %v", len(value), outcome, problems)
			}
			if wantReason != "" && !strings.Contains(line, wantReason) {
				t.Errorf("codex_binary (%d chars): the line carries %q, got %q", len(value), wantReason, line)
			}
			if got := r.config(t).Revision; got != rev {
				t.Errorf("codex_binary (%d chars): the previous settings stay applied, revision %s -> %s", len(value), rev, got)
			}
		}
		refuse("codex --x\n", "")
		refuse(strings.Repeat("a", 1025), sessionManagerID+".json: /codex_binary: maxLength: got 1,025, want 1,024")
		doc, _ := json.Marshal(map[string]any{"claude_binary": "claude", "codex_binary": strings.Repeat("a", 1024)})
		r.f.writeCfg(pluginFile, string(doc))
		if outcome, problems := r.reload(t); outcome != "applied" {
			t.Errorf("a 1024-character codex_binary: want applied, got %s %v", outcome, problems)
		}
		// Put the room's file back: the host must keep its working claude binary.
		r.f.writeCfg(pluginFile, goodPlugin)
		if outcome, problems := r.reload(t); outcome != "applied" {
			t.Fatalf("fixture precondition: restoring the plugin file: %s %v", outcome, problems)
		}
	})

	t.Run("settings-refusals-4 nothing reaches the host", func(t *testing.T) {
		// One heartbeat interval and 2 s after the last refusal, as the old host-log
		// cases waited, so a refusal the room let through would have shown by now.
		time.Sleep(32 * time.Second)
		if log := r.hostLog(); strings.Contains(log, "Host configuration refresh failed") {
			t.Errorf("the host log has a `Host configuration refresh failed` line:\n%s", log)
		}
		if !r.hostConnected() {
			t.Errorf("the host is not connected with its report")
		}
	})
}

func TestSettingsStartWithRefusedFile(t *testing.T) {
	bad, _ := json.Marshal(map[string]any{"oc": map[string]any{"adapter": "opencode-service", "sandbox": "workspace-write"}})
	r := newSettingsRefusalsRoom(t, string(bad), false)
	const want = "templates.json: /oc/sandbox: value must be 'danger-full-access'"
	doc := r.config(t)
	found := false
	for _, p := range doc.Problems {
		found = found || p == want
	}
	if !found {
		t.Errorf("settings-refusals-5: GET /v1/config lists %q, got %v", want, doc.Problems)
	}
	var templates map[string]json.RawMessage
	if len(doc.Templates) > 0 && string(doc.Templates) != "null" {
		if err := json.Unmarshal(doc.Templates, &templates); err != nil {
			t.Fatalf("templates: %v: %s", err, doc.Templates)
		}
	}
	if _, ok := templates["oc"]; ok {
		t.Errorf("settings-refusals-5: the templates hold no oc, got %s", doc.Templates)
	}
}
