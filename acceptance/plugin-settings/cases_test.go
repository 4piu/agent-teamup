//go:build acceptance

package pluginsettings

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const webuiDefaults = `{"listen_host":"127.0.0.1","port":0,"public_url":""}`

func wantJSON(t *testing.T, raw string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// a fresh project's installs write one short file per plugin.
func TestInstallWritesPluginSettingsFiles(t *testing.T) {
	s := newSandbox(t)
	s.installPlugins("session-manager", "webui")
	names := s.configNames()
	for _, want := range []string{"plugin.webui.json", "plugin.session-manager.json"} {
		found := false
		for _, n := range names {
			found = found || n == want
		}
		if !found {
			t.Fatalf("config folder has %v, want %s", names, want)
		}
	}
	for _, n := range names {
		if n == "plugins/" {
			t.Fatalf("install created config/plugins/: %v", names)
		}
	}
	if got := s.fileJSON("plugin.webui.json"); !reflect.DeepEqual(got, wantJSON(t, webuiDefaults)) {
		t.Fatalf("plugin.webui.json = %v, want %s", got, webuiDefaults)
	}
	keys, props := schemaKeys(t, "session-manager")
	if len(keys) != 10 {
		t.Fatalf("session manager schema has %d settings, want 10: %v", len(keys), keys)
	}
	got := s.fileJSON("plugin.session-manager.json")
	if _, present := got["teamup_binary"]; present {
		t.Fatalf("plugin.session-manager.json still holds the removed teamup_binary: %v", got)
	}
	if len(got) != len(keys) {
		t.Fatalf("plugin.session-manager.json has %d keys, schema has %d: %v", len(got), len(keys), got)
	}
	for _, k := range keys {
		def, has := props[k]["default"]
		if !has {
			t.Fatalf("schema key %s has no default", k)
		}
		if !reflect.DeepEqual(got[k], def) {
			t.Fatalf("plugin.session-manager.json %s = %v, schema default %v", k, got[k], def)
		}
		if strings.HasSuffix(k, "_binary") && got[k] != "" {
			t.Fatalf("%s = %v, want empty", k, got[k])
		}
	}
	if !reflect.DeepEqual(got["restart_policy"], map[string]any{"default": "last_state"}) {
		t.Fatalf("restart_policy = %v", got["restart_policy"])
	}
}

// the page saves the port it picked, and the room line shows it.
func TestPageSavesItsPortAndRoomLineShowsIt(t *testing.T) {
	s := newSandbox(t)
	s.installPlugins("session-manager", "webui")
	s.must("start")
	out := s.must("web", "start")
	port := portOf(t, s.fileJSON("plugin.webui.json"))
	if port < 1 || port > 65535 {
		t.Fatalf("saved port %d, want the bound port 1-65535", port)
	}
	want := fmt.Sprintf("http://127.0.0.1:%d/", port)
	if got := startedAddress(t, out); got != want {
		t.Fatalf("web start address %s, saved port gives %s", got, want)
	}
	if addr, ok := s.webStatus(); !ok || addr != want {
		t.Fatalf("web status address %q running=%v, want %s", addr, ok, want)
	}
	doc := s.fileJSON("plugin.webui.json")
	if doc["listen_host"] != "127.0.0.1" || doc["public_url"] != "" {
		t.Fatalf("saving the port changed other keys: %v", doc)
	}
	// The same port after a stop and start of the page.
	s.must("web", "stop")
	if got := startedAddress(t, s.must("web", "start")); got != want {
		t.Fatalf("restart bound %s, want the same %s", got, want)
	}
	// Room line: the room restarts and names the saved address.
	s.must("web", "stop")
	s.must("stop")
	if line := s.must("start"); !strings.Contains(line, "Room running. Open it at "+want) {
		t.Fatalf("room line does not show %s:\n%s", want, line)
	}
	// The terminal status screen (`teamup` alone in the project) shows it too.
	if screen := s.must(); !strings.Contains(screen, "Room     "+want) {
		t.Fatalf("status screen address line does not show %s:\n%s", want, screen)
	}
}

// a listen host set with the room running and stopped, then the page
// binds every address and answers on another address of the machine.
func TestListenHostSetRunningAndStopped(t *testing.T) {
	s := newSandbox(t)
	s.installPlugins("session-manager", "webui")
	other := otherAddress(t)
	s.must("start")
	s.must("config", "set", "webui.listen_host", "0.0.0.0")
	if got := s.fileJSON("plugin.webui.json"); got["listen_host"] != "0.0.0.0" || portOf(t, got) != 0 || got["public_url"] != "" {
		t.Fatalf("running write left %v", got)
	}
	s.must("stop")
	s.must("config", "set", "webui.listen_host", "127.0.0.1")
	if got := s.fileJSON("plugin.webui.json"); got["listen_host"] != "127.0.0.1" {
		t.Fatalf("stopped write left %v", got)
	}
	s.must("config", "set", "webui.listen_host", "0.0.0.0")
	if got := s.fileJSON("plugin.webui.json"); got["listen_host"] != "0.0.0.0" {
		t.Fatalf("stopped write left %v", got)
	}
	out := s.must("web", "start")
	port := portOf(t, s.fileJSON("plugin.webui.json"))
	if !strings.Contains(out, "plain HTTP") {
		t.Fatalf("no plain-HTTP warning:\n%s", out)
	}
	if !strings.Contains(out, "accepts any host name") {
		t.Fatalf("no any-host line:\n%s", out)
	}
	out2, _, _ := s.run("web", "status", "--json")
	if !strings.Contains(out2, fmt.Sprintf(`"listen":"0.0.0.0:%d"`, port)) {
		t.Fatalf("page is not bound to 0.0.0.0:%d:\n%s", port, out2)
	}
	code, body := httpGet(t, fmt.Sprintf("http://%s:%d/", other, port))
	if code != 200 {
		t.Fatalf("GET from %s answered %d:\n%.300s", other, code, body)
	}
}

// refusals name the file and key and leave the file alone.
func TestSettingRefusalsLeaveTheFileAlone(t *testing.T) {
	for _, running := range []bool{true, false} {
		name := "stopped"
		if running {
			name = "running"
		}
		t.Run(name, func(t *testing.T) {
			s := newSandbox(t)
			s.installPlugins("session-manager", "webui")
			if running {
				s.must("start")
			}
			before := s.fileBytes("plugin.webui.json")
			for _, c := range []struct{ key, value string }{{"webui.port", "70000"}, {"webui.colour", "red"}} {
				out, errOut := s.refused("config", "set", c.key, c.value)
				field := strings.TrimPrefix(c.key, "webui.")
				if problemLine(errOut, "plugin.webui.json", field) == "" {
					t.Fatalf("%s: no problem line on stderr naming plugin.webui.json and %s:\nstdout:\n%s\nstderr:\n%s", c.key, field, out, errOut)
				}
			}
			_, errOut := s.refused("config", "set", "nosuch.key", "1")
			if !strings.Contains(errOut, "teamup: config set: no setting named nosuch.key.\n") {
				t.Fatalf("no unknown-setting text:\n%s", errOut)
			}
			if after := s.fileBytes("plugin.webui.json"); string(after) != string(before) {
				t.Fatalf("refused writes changed the file:\n%s\n%s", before, after)
			}
		})
	}
}

// --listen overrides this run only.
func TestListenOverrideIsForOneRun(t *testing.T) {
	s := newSandbox(t)
	s.installPlugins("session-manager", "webui")
	s.must("start")
	s.must("config", "set", "webui.listen_host", "0.0.0.0")
	before := s.fileBytes("plugin.webui.json")
	other := freePort(t)
	out := s.must("web", "start", "--listen", fmt.Sprintf("127.0.0.1:%d", other))
	if got, want := startedAddress(t, out), fmt.Sprintf("http://127.0.0.1:%d/", other); got != want {
		t.Fatalf("override bound %s, want %s", got, want)
	}
	if status, _, _ := s.run("web", "status", "--json"); !strings.Contains(status, fmt.Sprintf(`"listen":"127.0.0.1:%d"`, other)) {
		t.Fatalf("status does not show the override:\n%s", status)
	}
	if after := s.fileBytes("plugin.webui.json"); string(after) != string(before) {
		t.Fatalf("--listen changed the file:\n%s\n%s", before, after)
	}
}

// config show lists every plugin key in the stated form.
func TestConfigShowListsPluginSettings(t *testing.T) {
	s := newSandbox(t)
	s.installPlugins("session-manager", "webui")
	s.must("start")
	text := s.must("config", "show")
	lines := strings.Split(text, "\n")
	index := func(prefix string) int {
		for i, l := range lines {
			if strings.HasPrefix(l, prefix) {
				return i
			}
		}
		return -1
	}
	// The plugin lines follow the room's setting lines.
	last := index("format_version:")
	jsonOf := func(v any) string { b, _ := json.Marshal(v); return string(b) }
	prev := last
	var out map[string]any
	raw := s.must("config", "show", "--json")
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("config show --json: %v\n%s", err, raw)
	}
	for _, p := range []string{"session-manager", "webui"} { // short-name order
		keys, props := schemaKeys(t, p)
		if p == "session-manager" && len(keys) != 10 {
			t.Fatalf("session manager schema has %d settings, want 10: %v", len(keys), keys)
		}
		file := s.fileJSON("plugin." + p + ".json")
		for _, k := range keys {
			prefix := p + "." + k + ": "
			i := index(prefix)
			if i < 0 {
				t.Fatalf("no line for %s%s", prefix, k)
			}
			if i <= prev {
				t.Fatalf("line %s is out of order (after plugin keys of an earlier plugin or room lines)", prefix)
			}
			prev = i
			want := prefix + jsonOf(file[k]) + ". Default " + jsonOf(props[k]["default"]) + ". " + props[k]["description"].(string)
			if lines[i] != want {
				t.Fatalf("line\n%s\nwant\n%s", lines[i], want)
			}
		}
	}
	count := 0
	for _, l := range lines {
		if strings.HasPrefix(l, "session-manager.") {
			count++
		}
	}
	if count != 10 {
		t.Fatalf("config show lists %d session-manager lines, want exactly 10:\n%s", count, text)
	}
	// The Web UI lines carry the spec's literal titles' descriptions.
	for _, want := range []string{
		`webui.listen_host: "127.0.0.1". Default "127.0.0.1". The address the web page listens on. 127.0.0.1 is this computer only; 0.0.0.0 is every network, over plain HTTP. Applies at the next start of the web page.`,
		`webui.port: 0. Default 0. The port the web page listens on. 0 picks a free port at the next start and saves it here. Applies at the next start of the web page.`,
		`webui.public_url: "". Default "". The address a reverse proxy serves the page at, with any path. Empty when there is none. Applies at the next start of the web page.`,
	} {
		if !strings.Contains(text, want+"\n") {
			t.Fatalf("missing line:\n%s", want)
		}
	}
	// --json: the plugins object is inside "configuration", keyed by full id.
	configuration, _ := out["configuration"].(map[string]any)
	plugins, _ := configuration["plugins"].(map[string]any)
	for id, p := range map[string]string{"teamup.session-manager": "session-manager", "teamup.webui": "webui"} {
		entry, _ := plugins[id].(map[string]any)
		if entry == nil {
			t.Fatalf("--json has no plugins[%s]: %v", id, plugins)
		}
		if entry["short"] != p || entry["file"] != "plugin."+p+".json" {
			t.Fatalf("plugins[%s] short/file = %v/%v", id, entry["short"], entry["file"])
		}
		keys, props := schemaKeys(t, p)
		entries, _ := entry["entries"].([]any)
		if len(entries) != len(keys) {
			t.Fatalf("plugins[%s] has %d entries, schema has %d", id, len(entries), len(keys))
		}
		for i, k := range keys {
			e, _ := entries[i].(map[string]any)
			if e["key"] != k {
				t.Fatalf("plugins[%s] entry %d is %v, want %s", id, i, e["key"], k)
			}
			for _, field := range []string{"title", "description", "default"} {
				want := props[k][field]
				if want == nil {
					t.Fatalf("schema %s.%s has no %s", p, k, field)
				}
				if !reflect.DeepEqual(e[field], want) {
					t.Fatalf("%s.%s %s = %v, want %v", p, k, field, e[field], want)
				}
			}
			if _, ok := e["value"]; !ok {
				t.Fatalf("%s.%s has no value", p, k)
			}
			for _, field := range []string{"minimum", "maximum"} {
				if want, ok := props[k][field]; ok && !reflect.DeepEqual(e[field], want) {
					t.Fatalf("%s.%s %s = %v, want %v", p, k, field, e[field], want)
				}
			}
		}
	}
	// The spec's own literals for the Web UI port.
	port := plugins["teamup.webui"].(map[string]any)["entries"].([]any)[1].(map[string]any)
	if port["key"] != "port" || port["title"] != "Page port" || port["unit"] != "port" || port["minimum"] != float64(0) || port["maximum"] != float64(65535) {
		t.Fatalf("webui port entry = %v", port)
	}
}

// the old folder is refused visibly and nothing in it applies.
func TestOldPluginFolderIsRefused(t *testing.T) {
	s := newSandbox(t)
	s.installPlugins("session-manager", "webui")
	old := filepath.Join(s.project, ".teamup", "config", "plugins")
	if err := os.MkdirAll(old, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"teamup.session-manager.json": `{"max_candidates": 7}`, "x.json": `{"a": 1}`} {
		if err := os.WriteFile(filepath.Join(old, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	startOut := s.must("start")
	if status := s.must("status", "--json"); !strings.Contains(status, `"state":"running"`) {
		t.Fatalf("room is not running:\n%s", status)
	}
	show := s.must("config", "show")
	// One problem for the folder, naming each file in it.
	var folder []string
	for _, l := range strings.Split(show, "\n") {
		if strings.HasPrefix(l, "config/plugins/: ") {
			folder = append(folder, l)
		}
	}
	if len(folder) != 1 || !strings.HasPrefix(folder[0], "config/plugins/: no longer read; move ") {
		t.Fatalf("want one `config/plugins/: no longer read; move <file> to plugin.<short>.json` problem, got %q\n%s\nstart said:\n%s", folder, show, startOut)
	}
	for _, want := range []string{"move teamup.session-manager.json to plugin.session-manager.json", "move x.json to plugin.x.json"} {
		if !strings.Contains(folder[0], want) {
			t.Fatalf("problem line lacks %q:\n%s", want, folder[0])
		}
	}
	if !strings.Contains(show, "session-manager.max_candidates: 200.") {
		t.Fatalf("the old folder's value was applied or the key is missing:\n%s", show)
	}
}

// bundleWithManifest assembles a bundle of a shipped plugin whose manifest id
// and schema key are changed.
func (s *sandbox) bundleWithManifest(from, id string, schemaKey string) string {
	s.t.Helper()
	dir := s.bundle(from)
	renamed := filepath.Join(s.root, "t-"+strings.ReplaceAll(id, ".", "-"))
	if err := os.Rename(dir, renamed); err != nil {
		s.t.Fatal(err)
	}
	path := filepath.Join(renamed, "manifest.json")
	data, err := os.ReadFile(path)
	if err != nil {
		s.t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		s.t.Fatal(err)
	}
	m["plugin_id"] = id
	if schemaKey != "" {
		schemas, _ := m["config_schemas"].(map[string]any)
		out := map[string]any{}
		for k, v := range schemas {
			if k == "templates.json" {
				out[k] = v
			}
		}
		out[schemaKey] = "schemas/plugin.schema.json"
		m["config_schemas"] = out
	}
	data, _ = json.MarshalIndent(m, "", "  ")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		s.t.Fatal(err)
	}
	return renamed
}

// a wrong schema key and a shared short name are refused before any change.
func TestInstallRefusalsChangeNothing(t *testing.T) {
	s := newSandbox(t)
	s.installPlugins("session-manager", "webui")
	before := snapshot(t, filepath.Join(s.project, ".teamup"))

	bad := s.bundleWithManifest("session-manager", "acme.notes", "plugins/acme.notes.json")
	out, errOut, code := s.run("install", bad)
	if code == 0 || !strings.Contains(out+errOut, "config_schemas key plugins/acme.notes.json must be plugin.acme.notes.json") {
		t.Fatalf("wrong schema key: exit %d\n%s%s", code, out, errOut)
	}
	sameSnapshot(t, "after the wrong-key refusal", before, snapshot(t, filepath.Join(s.project, ".teamup")))

	clash := s.bundleWithManifest("webui", "webui", "")
	out, errOut, code = s.run("install", clash)
	all := out + errOut
	one := "teamup: install: teamup.webui and webui would share the settings file plugin.webui.json."
	two := "teamup: install: webui and teamup.webui would share the settings file plugin.webui.json."
	if code == 0 || (!strings.Contains(all, one) && !strings.Contains(all, two)) {
		t.Fatalf("shared short name: exit %d\n%s", code, all)
	}
	sameSnapshot(t, "after the shared-name refusal", before, snapshot(t, filepath.Join(s.project, ".teamup")))
}

// A settings file that still holds the removed teamup_binary key is refused
// like any unknown key, and the room lists the problem naming the key.
func TestRemovedTeamupBinarySettingIsRefused(t *testing.T) {
	s := newSandbox(t)
	s.installPlugins("session-manager", "webui")
	s.must("start")
	_, errOut := s.refused("config", "set", "session-manager.teamup_binary", "/bin/true")
	if problemLine(errOut, "plugin.session-manager.json", "/teamup_binary") == "" {
		t.Fatalf("config set: no problem line naming plugin.session-manager.json and /teamup_binary:\n%s", errOut)
	}
	// By hand: the file holds the key; the room runs and lists the problem.
	file := s.config("plugin.session-manager.json")
	doc := s.fileJSON("plugin.session-manager.json")
	doc["teamup_binary"] = ""
	raw, _ := json.Marshal(doc)
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	s.must("stop")
	s.must("start")
	if status := s.must("status", "--json"); !strings.Contains(status, `"state":"running"`) {
		t.Fatalf("the room is not running:\n%s", status)
	}
	show := s.must("config", "show")
	if problemLine(show, "plugin.session-manager.json", "/teamup_binary") == "" {
		t.Fatalf("config show lists no problem naming plugin.session-manager.json and /teamup_binary:\n%s", show)
	}
}
