//go:build linux && acceptance

package conformance

// Plugin state words and settings in the terminal menu and the command line,
// on a real room with the real Web UI and Agent manager bundles. The Agent
// manager's app is the model-free fake Codex app. No model call, no live room.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

type formsRoom struct {
	h         *conformanceHarness
	project   string
	run       func(...string) ([]byte, error)
	api       *externalAPI
	serviceID string
}

// newFormsRoom starts a room with both first-party plugins installed and the
// Agent manager enabled and ready.
func newFormsRoom(t *testing.T, name string) *formsRoom {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Fatalf("terminal menu acceptance requires tmux: %v", err)
	}
	h := newConformanceHarness(t)
	h.env = replaceEnvironment(h.env, "TERM=xterm-256color", "TEAMUP_TEST_IDLE_TIMEOUT=5m", "DISPLAY=", "WAYLAND_DISPLAY=", "SSH_CONNECTION=", "NO_COLOR=")
	web := buildTerminalMenuBundle(t, h.root, "webui", []string{"plugin.schema.json"})
	manager := buildTerminalMenuBundle(t, h.root, "session-manager", []string{"plugin.schema.json", "templates.schema.json"})
	bin := filepath.Join(h.root, "apps")
	codexHome := filepath.Join(h.root, "codex-home")
	for _, dir := range []string{bin, codexHome} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	buildBinary(t, "fixture-codex-app-server", filepath.Join(bin, "fixture-codex-app-server"), ".")
	buildBinary(t, "..", filepath.Join(bin, "codex"), "-tags", "acceptance", "./acceptance/followup/fake-codex-app")
	h.env = replaceEnvironment(h.env, "CODEX_HOME="+codexHome, "PATH="+bin+":/usr/bin:/bin")
	project := h.project(t, name)
	h.installBundle(t, project, web)
	h.installBundle(t, project, manager)
	templates := `{"forms-codex":{"adapter":"codex-app-server","model":"fixture-model","sandbox":"read-only","approval_policy":"never"}}`
	if err := os.WriteFile(filepath.Join(project, ".teamup", "config", "templates.json"), []byte(templates), 0o600); err != nil {
		t.Fatal(err)
	}
	run := webProjectCommand(h, project, 30*time.Second)
	t.Cleanup(func() { _, _ = run("web", "stop") })
	menuCommand(t, run, "config", "set", "on_demand", "true")
	menuCommand(t, run, "start")
	serviceID := serviceIDFromEnablement(t, menuCommand(t, run, "plugin", "enable", "teamup.session-manager", "--json"))
	api := h.api(t, project)
	waitServiceAvailabilityWithin(t, api, api.operator(), serviceID, "ready", 60*time.Second)
	return &formsRoom{h: h, project: project, run: run, api: api, serviceID: serviceID}
}

// words is the state words `plugin status` prints for one plugin.
func (r *formsRoom) words(t *testing.T, id string) string {
	t.Helper()
	for _, line := range strings.Split(string(menuCommand(t, r.run, "plugin", "status")), "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) >= 2 && fields[0] == id {
			return fields[1]
		}
	}
	t.Fatalf("plugin status has no line for %s", id)
	return ""
}

func (r *formsRoom) waitWords(t *testing.T, id, want string) {
	t.Helper()
	var got string
	for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline); time.Sleep(300 * time.Millisecond) {
		out, err := r.run("plugin", "status")
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(out), "\n") {
			if fields := strings.Split(line, "\t"); len(fields) >= 2 && fields[0] == id {
				got = fields[1]
			}
		}
		if got == want {
			return
		}
	}
	t.Fatalf("%s never read %q; last %q", id, want, got)
}

// configText is `config show` as people read it.
func (r *formsRoom) configText(t *testing.T) string {
	t.Helper()
	return string(menuCommand(t, r.run, "config", "show"))
}

func (r *formsRoom) file(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(r.project, ".teamup", "config", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// ---- the configuration document ----------------------------------------------

// pluginSettingsSchema is the interface file's PluginSettingsSection and
// PluginSetting, as JSON Schema.
const pluginSettingsSchema = `{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "$ref": "#/$defs/PluginSettingsSection",
  "$defs": {
    "PluginSettingsSection": {
      "type": "object", "additionalProperties": false, "required": ["short", "file", "entries"],
      "properties": {
        "short": {"type": "string", "minLength": 1},
        "file": {"type": "string"},
        "entries": {"type": "array", "items": {"$ref": "#/$defs/PluginSetting"}}
      }
    },
    "PluginSetting": {
      "type": "object", "additionalProperties": false, "required": ["key", "kind", "value", "default", "title", "description"],
      "properties": {
        "key": {"type": "string", "minLength": 1},
        "kind": {"enum": ["integer", "number", "string", "boolean", "other"]},
        "value": {}, "default": {},
        "title": {"type": "string", "minLength": 1, "maxLength": 40},
        "description": {"type": "string", "minLength": 1},
        "unit": {"enum": ["duration_ms", "bytes", "count", "port"]},
        "minimum": {"type": "number"}, "maximum": {"type": "number"}
      }
    }
  }
}`

func TestConfigurationDocumentCarriesPluginSettings(t *testing.T) {
	r := newFormsRoom(t, "forms-doc")
	operator := r.api.operator()
	status, doc := r.api.request(http.MethodGet, "/v1/config", nil, operator)
	if status != http.StatusOK {
		t.Fatalf("GET /v1/config: %d %#v", status, doc)
	}
	settings, ok := doc["plugin_settings"].(map[string]any)
	if !ok {
		t.Fatalf("GET /v1/config has no plugin_settings: %#v", doc)
	}
	var ids []string
	for id := range settings {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	if !reflect.DeepEqual(ids, []string{"teamup.session-manager", "teamup.webui"}) {
		t.Fatalf("plugin_settings members = %v, want both first-party plugins", ids)
	}

	// The same entries as `config show --json`, kind included.
	var shown struct {
		Configuration struct {
			Plugins map[string]json.RawMessage `json:"plugins"`
		} `json:"configuration"`
	}
	if err := json.Unmarshal(menuCommand(t, r.run, "config", "show", "--json"), &shown); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		raw, present := shown.Configuration.Plugins[id]
		if !present {
			t.Fatalf("config show --json has no configuration.plugins[%s]", id)
		}
		want := decodeObject(t, raw)
		if !reflect.DeepEqual(settings[id], any(want)) {
			t.Errorf("%s: room answer differs from config show --json\nroom: %#v\nshow: %#v", id, settings[id], want)
		}
	}

	kind := func(id, key string) string {
		t.Helper()
		section, _ := settings[id].(map[string]any)
		entries, _ := section["entries"].([]any)
		for _, raw := range entries {
			if entry, _ := raw.(map[string]any); entry["key"] == key {
				k, _ := entry["kind"].(string)
				return k
			}
		}
		t.Fatalf("%s has no entry %s", id, key)
		return ""
	}
	for _, want := range []struct{ id, key, kind string }{
		{"teamup.session-manager", "restart_policy", "other"},
		{"teamup.webui", "port", "integer"},
		{"teamup.webui", "listen_host", "string"},
	} {
		if got := kind(want.id, want.key); got != want.kind {
			t.Errorf("%s %s kind = %q, want %q", want.id, want.key, got, want.kind)
		}
	}

	// Schema conformance with the interface file.
	compiler := jsonschema.NewCompiler()
	schema, err := jsonschema.UnmarshalJSON(strings.NewReader(pluginSettingsSchema))
	if err != nil {
		t.Fatal(err)
	}
	if err := compiler.AddResource("section.json", schema); err != nil {
		t.Fatal(err)
	}
	compiled, err := compiler.Compile("section.json")
	if err != nil {
		t.Fatal(err)
	}
	for id, section := range settings {
		data, _ := json.Marshal(section)
		value, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		if err := compiled.Validate(value); err != nil {
			t.Errorf("%s does not conform to the interface file: %v", id, err)
		}
	}

	// An agent session does not see plugin_settings.
	code, attached := r.api.joinAndBootstrap(map[string]any{
		"adapter_id": "fixture.local", "adapter_version": "1", "subject_namespace": "fixture",
		"subject_value": "forms-agent", "display_name": "forms-agent",
	})
	if code != http.StatusCreated {
		t.Fatalf("agent bootstrap: %d %#v", code, attached)
	}
	agent, _ := attached["session_handle"].(string)
	code, agentDoc := r.api.request(http.MethodGet, "/v1/config", nil, agent)
	if code == http.StatusOK {
		if _, leaked := agentDoc["plugin_settings"]; leaked {
			t.Errorf("an agent session's GET /v1/config carries plugin_settings: %#v", agentDoc["plugin_settings"])
		}
	} else if code != http.StatusForbidden {
		t.Errorf("agent GET /v1/config: %d %#v, want 200 without plugin_settings or 403", code, agentDoc)
	}
}

// ---- state words on the command line --------------------------------------------

var runningOnLoopback = regexp.MustCompile(`^Running on 127\.0\.0\.1:[0-9]+$`)

func TestPluginStatusUsesStateWords(t *testing.T) {
	r := newFormsRoom(t, "forms-words")
	const manager, web = "teamup.session-manager", "teamup.webui"
	r.waitWords(t, manager, "Enabled · Running")
	if got := r.words(t, web); got != "Stopped" {
		t.Errorf("web page plugin with its server stopped reads %q, want Stopped", got)
	}
	// The state names the listener, the same host:port `web status` prints on
	// its Listening on line.
	listener := func() string {
		var status struct {
			Listen string `json:"listen"`
		}
		raw := menuCommand(t, r.run, "web", "status", "--json")
		if err := json.Unmarshal(raw, &status); err != nil || status.Listen == "" {
			t.Fatalf("web status has no listener: %s (%v)", raw, err)
		}
		return status.Listen
	}
	menuCommand(t, r.run, "web", "start")
	if got := r.words(t, web); !runningOnLoopback.MatchString(got) {
		t.Errorf("web page plugin with its server running reads %q, want Running on 127.0.0.1:<port>", got)
	}
	if got, want := r.words(t, web), "Running on "+listener(); got != want {
		t.Errorf("web page words %q do not carry the listener, want %q", got, want)
	}
	menuCommand(t, r.run, "web", "stop")
	if got := r.words(t, web); got != "Stopped" {
		t.Errorf("web page plugin after stop reads %q, want Stopped", got)
	}
	// A page that listens on every network reads that listener, not one address.
	menuCommand(t, r.run, "config", "set", "webui.listen_host", "0.0.0.0")
	menuCommand(t, r.run, "web", "start")
	if got, want := r.words(t, web), "Running on "+listener(); got != want || !strings.HasPrefix(got, "Running on 0.0.0.0:") {
		t.Errorf("web page listening on every network reads %q, want %q starting Running on 0.0.0.0:", got, want)
	}
	menuCommand(t, r.run, "web", "stop")
	menuCommand(t, r.run, "config", "set", "webui.listen_host", "127.0.0.1")

	detail := func() string { return string(menuCommand(t, r.run, "plugin", "status", manager)) }
	if d := detail(); !regexp.MustCompile(`(?m)^State: Enabled · Running$`).MatchString(d) || regexp.MustCompile(`(?m)^Enabled:`).MatchString(d) {
		t.Errorf("detail block must have a State line and no Enabled line:\n%s", d)
	}
	menuCommand(t, r.run, "plugin", "disable", manager, "--yes")
	if got := r.words(t, manager); got != "Disabled" {
		t.Errorf("disabled Agent manager reads %q, want Disabled", got)
	}
	if d := detail(); !regexp.MustCompile(`(?m)^State: Disabled$`).MatchString(d) {
		t.Errorf("detail block of a disabled plugin:\n%s", d)
	}
	menuCommand(t, r.run, "plugin", "enable", manager)
	// While the service starts, the state line says so in plain words and never
	// shows the raw availability value.
	plain := regexp.MustCompile(`^Enabled · Running(, (starting|not ready|offline|not answering|status unknown))?$`)
	for deadline := time.Now().Add(90 * time.Second); ; time.Sleep(300 * time.Millisecond) {
		got := r.words(t, manager)
		if !plain.MatchString(got) {
			t.Fatalf("Agent manager after enable reads %q, want Enabled · Running with at most a plain availability word", got)
		}
		if got == "Enabled · Running" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Agent manager still reads %q after 90s", got)
		}
	}
}

// ---- the terminal menu --------------------------------------------------------

func (menu *menuTerminal) toPluginsTab() {
	menu.t.Helper()
	menu.keys("Right", "Right", "Right")
	menu.wait("Plugins")
}

// waitSelected waits for the selection marker to sit on the named row, without
// sending any navigation key.
func (menu *menuTerminal) waitSelected(label string) {
	menu.t.Helper()
	var screen string
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		screen = menu.screen()
		for _, line := range strings.Split(screen, "\n") {
			row, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimSpace(line), "│"), "│")
			row = strings.TrimSpace(row)
			if !strings.HasPrefix(row, "▸") {
				continue
			}
			row = strings.TrimSpace(strings.TrimPrefix(row, "▸"))
			if row == label || strings.HasPrefix(row, label+"  ") {
				return
			}
		}
	}
	menu.t.Fatalf("the selection is not on %q after leaving the page:\n%s", label, screen)
}

func (menu *menuTerminal) screenText() string {
	return strings.Join(strings.Fields(strings.ReplaceAll(menu.screen(), "│", " ")), " ")
}

func (menu *menuTerminal) waitLong(timeout time.Duration, words ...string) {
	menu.t.Helper()
	menu.waitForScreen(timeout, fmt.Sprintf("%q", words), func(screen string) bool {
		text := strings.Join(strings.Fields(strings.ReplaceAll(screen, "│", " ")), " ")
		for _, word := range words {
			if !strings.Contains(text, word) {
				return false
			}
		}
		return true
	})
}

// waitHelp waits until the help text is on the screen, wherever the layout puts
// it (a side panel or the bottom line) and however it wraps. Whitespace and
// the panel border are ignored.
func (menu *menuTerminal) waitHelp(text string) {
	menu.t.Helper()
	compact := func(value string) string { return strings.Join(strings.Fields(value), "") }
	want := compact(text)
	menu.waitForScreen(12*time.Second, fmt.Sprintf("help %q", text), func(screen string) bool {
		var side, whole []string
		for _, line := range strings.Split(screen, "\n") {
			whole = append(whole, strings.ReplaceAll(line, "│", " "))
			if _, right, ok := strings.Cut(line, "│"); ok {
				side = append(side, right)
			}
		}
		return strings.Contains(compact(strings.Join(side, " ")), want) || strings.Contains(compact(strings.Join(whole, " ")), want)
	})
}

// waitState waits until the page's State row, scrolled into view, reads words.
func (menu *menuTerminal) waitState(timeout time.Duration, words string) {
	menu.t.Helper()
	var screen string
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		screen = menu.screen()
		for _, line := range strings.Split(screen, "\n") {
			row := strings.Join(strings.Fields(strings.ReplaceAll(line, "│", " ")), " ")
			if strings.HasPrefix(strings.TrimPrefix(row, "▸ "), "State "+words) {
				return
			}
		}
		menu.keys("Up")
	}
	menu.t.Fatalf("the State row never read %q:\n%s", words, screen)
}

func (menu *menuTerminal) assertAbsent(words ...string) {
	menu.t.Helper()
	text := menu.screenText()
	for _, word := range words {
		if strings.Contains(text, word) {
			menu.t.Fatalf("the screen shows %q, which it must not:\n%s", word, menu.screen())
		}
	}
}

func TestMenuPluginPages(t *testing.T) {
	for _, size := range []struct{ cols, rows int }{{100, 30}, {60, 20}} {
		t.Run(fmt.Sprintf("%dx%d", size.cols, size.rows), func(t *testing.T) {
			r := newFormsRoom(t, fmt.Sprintf("forms-menu-%d", size.cols))
			menu := newMenuTerminal(t, r.h.root, size.cols, size.rows)
			menu.open(r.project, r.h.env, r.h.manager)
			menu.wait("Web page server")
			menu.toPluginsTab()
			menu.waitLong(30*time.Second, "Agent manager", "Enabled · Running", "Web UI", "Stopped")

			// The Agent manager's page.
			menu.selectRow("Agent manager", "Enabled · Running")
			menu.keys("Enter")
			menu.wait("State", "Enabled · Running", "Enabled", "[Disable]", "Restart ▸")
			menu.selectRow("Enabled", "[Disable]")
			menu.waitHelp("Enabled: the room starts it now and after every restart. Disabled: it stays stopped until you enable it.")
			menu.selectRow("Restart", "▸")
			menu.waitHelp("Stops it and starts it again, to apply an update or settings.")
			menu.selectRow("Enabled", "[Disable]")
			menu.keys("Enter")
			menu.wait("Disable the Agent manager? Its agents stop until you enable it again.", "[No]", "[Yes]")
			menu.keys("Right", "Enter")
			menu.wait("Agent manager disabled.")
			menu.waitState(30*time.Second, "Disabled")
			menu.wait("[Enable]")
			menu.assertAbsent("Restart ▸")
			menu.selectRow("Enabled", "[Enable]")
			menu.keys("Enter")
			menu.wait("Agent manager enabled.")
			menu.waitState(60*time.Second, "Enabled · Running")
			menu.wait("[Disable]", "Restart ▸")
			menu.selectRow("Restart", "▸")
			menu.keys("Enter")
			menu.wait("Restart the Agent manager? Every managed agent stops and starts again; work in progress is interrupted.", "[No]", "[Yes]")
			menu.keys("Right", "Enter")
			menu.wait("Agent manager restarted.")
			menu.keys("Escape")
			menu.wait("Plugins", "Web UI")
			menu.waitSelected("Agent manager")

			// The Web UI's page: a server to start and stop, never an on/off switch.
			menu.selectRow("Web UI", "Stopped")
			menu.keys("Enter")
			menu.waitState(10*time.Second, "Stopped")
			menu.wait("Web page server", "[Start]")
			menu.assertAbsent("[Enable]", "[Disable]", "Restart ▸", "Enabled")
			menu.selectRow("Web page server", "[Start]")
			menu.waitHelp("The web page runs while this computer's server runs. Settings changes apply at its next start.")
			menu.keys("Enter")
			menu.wait("Web page server started.")
			menu.waitState(30*time.Second, "Running on 127.0.0.1:")
			menu.wait("[Stop]")
			menu.assertAbsent("[Enable]", "[Disable]", "Restart ▸")
			menu.selectRow("Web page server", "[Stop]")
			menu.keys("Enter")
			menu.wait("Web page server stopped.")
			menu.waitState(30*time.Second, "Stopped")
			menu.wait("[Start]")
			menu.keys("Escape")
			menu.wait("Plugins", "Agent manager")
			menu.waitSelected("Web UI")

			// With the room stopped, enablement is not known.
			menu.quit()
			menuCommand(t, r.run, "stop")
			menu.open(r.project, r.h.env, r.h.manager)
			menu.wait("Web page server")
			menu.toPluginsTab()
			menu.waitLong(30*time.Second, "Agent manager", "—")
			menu.selectRow("Agent manager", "")
			menu.keys("Enter")
			menu.wait("State", "Enabled", "Restart ▸")
			// A disabled row says why when the person tries it.
			menu.selectRow("Enabled", "")
			menu.keys("Enter")
			menu.wait("Start the room first.")
			menu.selectRow("Restart", "▸")
			menu.keys("Enter")
			menu.wait("Start the room first.")
			menu.keys("Escape")
			menu.wait("Plugins", "Web UI")
			menu.quit()
		})
	}
}

// ---- settings in the menu ------------------------------------------------------

func TestMenuPluginSettings(t *testing.T) {
	r := newFormsRoom(t, "forms-settings")
	menu := newMenuTerminal(t, r.h.root, 100, 30)
	menu.open(r.project, r.h.env, r.h.manager)
	menu.wait("Web page server")
	menu.toPluginsTab()
	menu.waitLong(30*time.Second, "Agent manager", "Enabled · Running")

	// The Agent manager: three minutes is saved as 180000 milliseconds.
	menu.selectRow("Agent manager", "")
	menu.keys("Enter")
	menu.wait("Agent start timeout", "2 minutes")
	menu.selectRow("Agent start timeout", "")
	menu.waitHelp("Default: 2 minutes.")
	menu.keys("Enter")
	menu.wait("Enter save", "Esc cancel")
	menu.replaceInput("3 minutes")
	menu.keys("Enter")
	menu.wait("Saved.", "Applies at next start.")
	if got := r.configText(t); !strings.Contains(got, "session-manager.worker_start_timeout_ms: 180000") {
		t.Errorf("config show does not list the saved start timeout:\n%s", got)
	}
	if !strings.Contains(r.file(t, "plugin.session-manager.json"), "180000") {
		t.Errorf("plugin.session-manager.json does not hold 180000:\n%s", r.file(t, "plugin.session-manager.json"))
	}
	// A setting the menu cannot edit points to its file.
	menu.selectRow("After the room restarts", "")
	menu.waitHelp("Change it in .teamup/config/plugin.session-manager.json, or with teamup config set.")
	menu.keys("Escape")
	menu.wait("Plugins")

	// The Web UI: a port out of range is refused and the file is unchanged.
	webSettings := filepath.Join(r.project, ".teamup", "config", "plugin.webui.json")
	beforeBytes, err := os.ReadFile(webSettings)
	if err != nil {
		t.Fatalf("the installed Web UI settings file must be readable before the refused save: %v", err)
	}
	before := string(beforeBytes)
	menu.selectRow("Web UI", "")
	menu.keys("Enter")
	menu.wait("Page port")
	menu.selectRow("Page port", "")
	menu.keys("Enter")
	menu.wait("Enter save", "Esc cancel")
	menu.replaceInput("70000")
	menu.keys("Enter")
	menu.wait("Couldn't save Page port: plugin.webui.json: /port: maximum: got 70,000, want 65,535")
	afterBytes, err := os.ReadFile(webSettings)
	if err != nil {
		t.Fatalf("the Web UI settings file must be readable after the refused save: %v", err)
	}
	after := string(afterBytes)
	if before != after {
		t.Errorf("a refused port changed plugin.webui.json:\nbefore: %s\nafter: %s", before, after)
	}
	menu.selectRow("Page port", "")
	menu.keys("Enter")
	menu.wait("Enter save", "Esc cancel")
	menu.replaceInput("44590")
	menu.keys("Enter")
	menu.wait("Saved.", "Applies at next start.")
	if got := r.configText(t); !strings.Contains(got, "webui.port: 44590") {
		t.Errorf("config show does not list the saved port:\n%s", got)
	}
	menu.keys("Escape")
	menu.quit()
}
