//go:build acceptance

package followup

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// S4 cases (FUC-5, FUC-6, FUC-7b plugin arm; follow-up A6, A9, A20, A22, A26).
// Stage: slice for everything here (room files, CLI, config route, a real
// session-manager bundle and a tester-owned fixture bundle). Worker restart
// behaviour after a room restart (FUC-5b, A29's off arm) and the stop-code
// reading (FUC-5f) need a real worker on the old host: integration, see
// STAGES.md.

const retiredRestartLine = "settings.json: agents_after_server_restart: retired; it is now restart_policy.default in plugins/teamup.session-manager.json"

const hostSection = "plugins/" + sessionManagerID + ".json"

// installHost installs and enables the real session manager with no profiles.
func (f *fixture) installHost() {
	f.t.Helper()
	f.installSessionManager()
	f.up()
	f.must("plugin", "enable", sessionManagerID, "--json")
}

func (f *fixture) diagnostics() string {
	out, errOut, _ := f.run("config", "show")
	return out + errOut + readLogs(filepath.Join(f.teamup(), "logs"))
}

// FUC-5a: the retired key is warned about at start and refused at reload.
func TestFUC5aRetiredRestartKey(t *testing.T) {
	f := newFixture(t)
	f.up()
	f.writeCfg("settings.json", settingsJSON("agents_after_server_restart", `"off"`))
	out, code := f.reload()
	if code == 0 || !strings.Contains(out, "Nothing applied.") || !strings.Contains(out, retiredRestartLine) {
		t.Fatalf("reload with the retired key: want a non-zero exit, `Nothing applied.` and %q; got exit %d:\n%s", retiredRestartLine, code, out)
	}
	f.down()
	f.up()
	if f.socket() == "" {
		t.Fatal("the room did not start with a retired key in settings.json (A9: warn and start)")
	}
	if !strings.Contains(f.diagnostics(), retiredRestartLine) {
		t.Fatalf("after start, neither `config show` nor the logs carry the exact line %q:\n%s", retiredRestartLine, f.diagnostics())
	}
}

// FUC-5c, 5d: the host section's restart_policy is validated against the host's
// own schema; per-worker entries are unknown keys (A6 item 7).
func TestFUC5cHostRestartPolicyIsValidated(t *testing.T) {
	f := newFixture(t)
	f.installHost()
	for _, v := range []string{"on", "off", "last_state"} {
		f.writeCfg(hostSection, `{"restart_policy": {"default": "`+v+`"}}`+"\n")
		if out, code := f.reload(); code != 0 {
			t.Fatalf("restart_policy.default %q must be accepted, got exit %d:\n%s", v, code, out)
		}
	}
	good := `{"restart_policy": {"default": "off"}}` + "\n"
	f.writeCfg(hostSection, good)
	if out, code := f.reload(); code != 0 {
		t.Fatalf("reload: %d\n%s", code, out)
	}
	for name, content := range map[string]string{
		"unknown value":        `{"restart_policy": {"default": "sometimes"}}`,
		"wrong type":           `{"restart_policy": {"default": 3}}`,
		"unknown extra key":    `{"restart_policy": {"default": "off", "bogus": true}}`,
		"per-worker workers":   `{"restart_policy": {"default": "off", "workers": {"mem_x": "on"}}}`,
		"unknown section key":  `{"restart_policy": {"default": "off"}, "bogus_key": 1}`,
		"restart_policy typed": `{"restart_policy": "off"}`,
	} {
		f.writeCfg(hostSection, content+"\n")
		out, code := f.reload()
		if code == 0 || !strings.Contains(out, "Nothing applied.") || !strings.Contains(out, hostSection+": ") {
			t.Errorf("%s: want a non-zero exit, `Nothing applied.` and a line `%s: …`; got exit %d:\n%s", name, hostSection, code, out)
		}
		if got := f.readCfg(hostSection); got != content+"\n" {
			t.Errorf("%s: the room rewrote the refused section", name)
		}
		f.writeCfg(hostSection, good)
		if out, code := f.reload(); code != 0 {
			t.Fatalf("%s: restoring the good section failed: %d\n%s", name, code, out)
		}
	}
}

// FUC-5e: the room reports no restart policy: not in its configuration entries
// and not in the published API.
func TestFUC5eRoomCarriesNoRestartPolicy(t *testing.T) {
	f := newFixture(t)
	f.up()
	op := f.operator()
	r := f.do("GET", "/v1/config", op, nil)
	if strings.Contains(string(r.Body), "agents_after_server_restart") {
		t.Errorf("GET /v1/config still lists agents_after_server_restart: %.300s", r.Body)
	}
	data, err := os.ReadFile(filepath.Join(f.repoRoot(), "protocol", "openapi-v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "agents_after_server_restart") {
		t.Error("protocol/openapi-v1.json still carries agents_after_server_restart")
	}
}

// FUC-7b, plugin-section arm (A20): moved here from S1. Run with FU_STAGE=S4.
// (The test itself is TestFUC7bStatePathKeyIsRefused in s1_test.go.)

var templateBaseline = `{
  "a": {"adapter": "claude-stream-json", "model": "haiku"},
  "b": {"adapter": "claude-stream-json", "model": "haiku"},
  "c": {"adapter": "claude-stream-json", "model": "haiku"}
}
`

func templatesWith(bad string, defect string) string {
	build := func(id string) string {
		if id != bad {
			return `{"adapter": "claude-stream-json", "model": "haiku"}`
		}
		switch defect {
		case "wrong type":
			return `{"adapter": "claude-stream-json", "model": 5}`
		case "missing required":
			return `{"model": "haiku"}`
		case "unknown field":
			return `{"adapter": "claude-stream-json", "model": "haiku", "bogus_field": 1}`
		default: // enum
			return `{"adapter": "claude-stream-json", "model": "haiku", "sandbox": "nope"}`
		}
	}
	return "{\n  \"a\": " + build("a") + ",\n  \"b\": " + build("b") + ",\n  \"c\": " + build("c") + "\n}\n"
}

func (f *fixture) configTemplates() string {
	f.t.Helper()
	r := f.do("GET", "/v1/config", f.operator(), nil)
	var doc struct {
		Templates json.RawMessage `json:"templates"`
	}
	r.decode(f.t, &doc)
	return string(doc.Templates)
}

// FUC-6a: a bad template is refused by the host's declared schema, wherever it
// sits; the previous templates stay.
func TestFUC6aBadTemplateIsRefused(t *testing.T) {
	f := newFixture(t)
	f.installHost()
	f.writeCfg("templates.json", templateBaseline)
	if out, code := f.reload(); code != 0 {
		t.Fatalf("a valid baseline must apply: %d\n%s", code, out)
	}
	before := f.configTemplates()
	for _, defect := range []string{"wrong type", "missing required", "unknown field", "bad enum value"} {
		for _, id := range []string{"a", "b", "c"} {
			label := defect + " in template " + id
			content := templatesWith(id, defect)
			f.writeCfg("templates.json", content)
			out, code := f.reload()
			if code == 0 || !strings.Contains(out, "Nothing applied.") {
				t.Errorf("%s: want a non-zero exit and `Nothing applied.`, got exit %d:\n%s", label, code, out)
			}
			found := false
			for _, l := range strings.Split(out, "\n") {
				l = strings.TrimSpace(l)
				if strings.HasPrefix(l, "templates.json: /") && strings.Contains(l, "/"+id) {
					found = true
				}
			}
			if !found {
				t.Errorf("%s: no line `templates.json: /<pointer to %s>…` in:\n%s", label, id, out)
			}
			if f.readCfg("templates.json") != content {
				t.Errorf("%s: the room rewrote templates.json", label)
			}
			if got := f.configTemplates(); got != before {
				t.Errorf("%s: the running templates changed to %s", label, got)
			}
			f.writeCfg("templates.json", templateBaseline)
			if out, code := f.reload(); code != 0 {
				t.Fatalf("%s: restoring the baseline failed: %d\n%s", label, code, out)
			}
		}
	}
}

// FUC-6b (room part): a valid change applies live at reload. (The new worker
// reporting the new model needs a real host create: integration.)
func TestFUC6bValidTemplateChangeApplies(t *testing.T) {
	f := newFixture(t)
	f.installHost()
	f.writeCfg("templates.json", templateBaseline)
	if out, code := f.reload(); code != 0 {
		t.Fatalf("baseline: %d\n%s", code, out)
	}
	f.writeCfg("templates.json", strings.Replace(templateBaseline, `"model": "haiku"}`, `"model": "sonnet"}`, 1))
	if out, code := f.reload(); code != 0 || !strings.Contains(out, "Applied configuration") {
		t.Fatalf("a valid change must apply: %d\n%s", code, out)
	}
	if got := f.configTemplates(); !strings.Contains(got, "sonnet") {
		t.Fatalf("the running templates do not show the change: %s", got)
	}
}

// FUC-6d: no installed host declares templates.json.
func TestFUC6dNoHostDeclaresTemplates(t *testing.T) {
	f := newFixture(t)
	f.up()
	f.writeCfg("templates.json", templateBaseline)
	out, code := f.reload()
	const line = "templates.json: not used (no installed host declares it)."
	if code != 0 || !strings.Contains(out, line) {
		t.Fatalf("want a successful reload printing %q; got exit %d:\n%s", line, code, out)
	}
	if got := f.configTemplates(); strings.Contains(got, `"a"`) {
		t.Fatalf("nothing from the file may apply, running templates: %s", got)
	}
}

// FUC-6c: the core has no app list. A fixture host declares an app no real host
// knows; a template for it is accepted, and a template for a real app name its
// schema excludes is refused.
func TestFUC6cCoreHasNoAppList(t *testing.T) {
	f := newFixture(t)
	f.up()
	f.installChangeServiceWith("manifest-schema.json")
	f.writeCfg("templates.json", `{"x": {"adapter": "fixture-app"}}`+"\n")
	if out, code := f.reload(); code != 0 {
		t.Fatalf("a template for the fixture host's own app must be accepted: %d\n%s", code, out)
	}
	f.writeCfg("templates.json", `{"y": {"adapter": "claude-stream-json"}}`+"\n")
	out, code := f.reload()
	if code == 0 || !strings.Contains(out, "Nothing applied.") || !strings.Contains(out, "templates.json: /y") {
		t.Fatalf("a real app name the fixture schema excludes must be refused with a pointer line; got exit %d:\n%s", code, out)
	}
}

// FUC-6f (A6 item 3, A26 S4-Q2): a broken schema file in an installed bundle
// never refuses the start. The room starts, and that bundle's host is not loaded.
func TestFUC6fBrokenSchemaDoesNotRefuseStart(t *testing.T) {
	f := newFixture(t)
	f.up()
	f.installChangeServiceWith("manifest-schema.json")
	f.down()
	var schemas []string
	_ = filepath.WalkDir(f.teamup(), func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == "schema.json" && strings.Contains(path, "fu.changes") {
			schemas = append(schemas, path)
		}
		return nil
	})
	if len(schemas) == 0 {
		t.Fatal("fixture precondition: the installed bundle's schema file was not found under .teamup")
	}
	for _, p := range schemas {
		// Installed bundle files are read-only (mode 0400); this controlled
		// fault injection makes the file writable first.
		if err := os.Chmod(p, 0o600); err != nil {
			t.Fatalf("fixture precondition: make the installed schema writable: %v", err)
		}
		if err := os.WriteFile(p, []byte("{ not json"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f.up()
	if f.socket() == "" {
		t.Fatal("a broken bundle schema refused the start (A26: per-bundle problems never refuse)")
	}
	pattern := regexp.MustCompile(`fu\.changes: config_schemas \S+: .+; the host is not loaded\.`)
	if !pattern.MatchString(f.diagnostics()) {
		t.Fatalf("no line like `fu.changes: config_schemas <path>: <reason>; the host is not loaded.` in the diagnostics:\n%s", f.diagnostics())
	}
}

// FUC-6f at reload (A32 N2; use case: a broken installed bundle must not hold
// the owner's other settings hostage). One bundle's schema is broken after the
// room is up. At reload: that bundle's files are not applied, its host stays
// unloaded and its problem line shows; unrelated settings and the other healthy
// bundle still apply; the first reload after the repair clears the problem.
func TestFUC6fBrokenBundleAtReloadIsIsolated(t *testing.T) {
	f := newFixture(t)
	f.installHost()
	f.installChangeServiceWith("manifest-schema-own.json")
	if out, code := f.reload(); code != 0 {
		t.Fatalf("fixture precondition: reload with both bundles healthy: %d\n%s", code, out)
	}
	var schemas []string
	_ = filepath.WalkDir(f.teamup(), func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == "schema.json" && strings.Contains(path, "fu.changes") {
			schemas = append(schemas, path)
		}
		return nil
	})
	if len(schemas) == 0 {
		t.Fatal("fixture precondition: the fixture bundle's installed schema file was not found")
	}
	original := map[string][]byte{}
	for _, p := range schemas {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		original[p] = data
		if err := os.Chmod(p, 0o600); err != nil {
			t.Fatalf("fixture precondition: make the installed schema writable: %v", err)
		}
		if err := os.WriteFile(p, []byte("{ not json"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// An unrelated room setting, the healthy host's section, and a change to the
	// broken bundle's own file, all in one reload.
	f.writeCfg("settings.json", settingsJSON("normal_delay_ms", "1500"))
	f.writeCfg(hostSection, `{"restart_policy": {"default": "off"}}`+"\n")
	var own map[string]any
	if err := json.Unmarshal([]byte(f.readCfg("plugins/fu.changes.json")), &own); err != nil {
		t.Fatalf("fixture precondition: the fixture bundle's section file: %v", err)
	}
	own["k"] = 1
	ownBytes, _ := json.Marshal(own)
	f.writeCfg("plugins/fu.changes.json", string(ownBytes)+"\n")
	out, code := f.reload()
	problem := regexp.MustCompile(`fu\.changes: config_schemas \S+: .+; the host is not loaded\.`)
	if code != 0 {
		t.Fatalf("a broken bundle must not refuse the reload (A32): exit %d\n%s", code, out)
	}
	if !problem.MatchString(out + f.diagnostics()) {
		t.Errorf("no problem line for the broken bundle in the reload output or diagnostics:\n%s", out)
	}
	if _, v := f.configAs(f.operator()); v != 1500 {
		t.Errorf("the unrelated setting did not apply: normal_delay_ms reads %d, want 1500", v)
	}
	if !strings.Contains(out, "restart_policy") && !strings.Contains(out, hostSection) {
		t.Errorf("the healthy host's section change was not reported as applied:\n%s", out)
	}
	// A33: an unloaded bundle's own changed file prints `<file>: not applied; the
	// host is not loaded.`, never `changed`, next to the bundle's problem line.
	if f.servedPluginKey("fu.changes", "k") {
		t.Errorf("state: the broken bundle's changed key k is already served while its host is unloaded")
	}
	const notApplied = "plugins/fu.changes.json: not applied; the host is not loaded."
	if !strings.Contains(out, notApplied) {
		t.Errorf("the reload output lacks %q:\n%s", notApplied, out)
	}
	if strings.Contains(out, "plugins/fu.changes.json: changed") {
		t.Errorf("the unloaded bundle's file is reported as changed:\n%s", out)
	}
	// Repair: the first reload after it clears the problem and the host loads.
	for p, data := range original {
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	out, code = f.reload()
	if code != 0 {
		t.Fatalf("reload after the repair: exit %d\n%s", code, out)
	}
	if problem.MatchString(out) || problem.MatchString(f.diagnostics()) {
		t.Errorf("the problem line outlived the repair:\n%s", out)
	}
	if !f.servedPluginKey("fu.changes", "k") {
		t.Errorf("state: after the repair the bundle's key k is not served")
	}
}

// servedPluginKey reads GET /v1/config as the operator and reports whether the
// served configuration carries key in plugin id's section (T1: a state oracle).
func (f *fixture) servedPluginKey(id, key string) bool {
	f.t.Helper()
	r := f.do("GET", "/v1/config", f.operator(), nil)
	var doc struct {
		Plugins map[string]json.RawMessage `json:"plugins"`
	}
	r.decode(f.t, &doc)
	section, ok := doc.Plugins[id]
	if !ok {
		return false // an unloaded bundle's section is not served at all
	}
	var fields map[string]any
	if err := json.Unmarshal(section, &fields); err != nil {
		f.t.Fatalf("section for %s is not an object: %s", id, section)
	}
	_, present := fields[key]
	return present
}
