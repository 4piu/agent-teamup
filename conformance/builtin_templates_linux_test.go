//go:build linux && acceptance

package conformance

// Built-in agent choices on a real room with the real Agent manager bundle:
// the room's applied templates are the bundle's built-ins with the folder's
// templates.json laid over them. No live room, no model call.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// builtInTemplates is the bundle file's content in the order it ships.
var builtInTemplates = []struct {
	id, adapter string
}{
	{"codex", "codex-app-server"},
	{"claude", "claude-stream-json"},
	{"opencode", "opencode-service"},
	{"copilot", "copilot-acp"},
	{"antigravity", "antigravity-acp"},
}

// templateKeys returns the keys of the `templates` object of GET /v1/config in
// document order, and each entry as a generic value.
func templateKeys(t *testing.T, raw json.RawMessage) ([]string, map[string]map[string]any) {
	t.Helper()
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) || len(raw) == 0 {
		t.Fatalf("GET /v1/config templates is %q, want an object", raw)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		t.Fatalf("templates is not an object: %q (%v)", raw, err)
	}
	var keys []string
	entries := map[string]map[string]any{}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			t.Fatal(err)
		}
		key := token.(string)
		var entry map[string]any
		if err := decoder.Decode(&entry); err != nil {
			t.Fatal(err)
		}
		keys = append(keys, key)
		entries[key] = entry
	}
	return keys, entries
}

func configTemplates(t *testing.T, r *templatesRoom) json.RawMessage {
	t.Helper()
	status, body := r.api.requestRaw(http.MethodGet, "/v1/config", nil, r.api.operator())
	if status != http.StatusOK {
		t.Fatalf("GET /v1/config: %d %s", status, body)
	}
	var document struct {
		Templates json.RawMessage `json:"templates"`
	}
	if err := json.Unmarshal(body, &document); err != nil {
		t.Fatal(err)
	}
	return document.Templates
}

func TestBuiltInTemplatesWithoutAFolderFile(t *testing.T) {
	r := newTemplatesRoom(t, "builtin-none", "")
	keys, entries := templateKeys(t, configTemplates(t, r))
	var want []string
	for _, builtIn := range builtInTemplates {
		want = append(want, builtIn.id)
	}
	if !reflect.DeepEqual(keys, want) {
		t.Fatalf("templates keys = %v, want the five built-ins %v", keys, want)
	}
	for _, builtIn := range builtInTemplates {
		got := entries[builtIn.id]
		wantEntry := map[string]any{"adapter": builtIn.adapter, "sandbox": "danger-full-access", "approval_policy": "never"}
		if !reflect.DeepEqual(got, wantEntry) {
			t.Errorf("built-in %s = %v, want %v", builtIn.id, got, wantEntry)
		}
	}
	if shown := string(menuCommand(t, r.run, "config", "show")); !strings.Contains(shown, "templates.json: none (built-in choices only)") {
		t.Errorf("config show does not say the folder has no templates.json:\n%s", shown)
	}
	if _, err := os.Stat(filepath.Join(r.project, ".teamup", "config", "templates.json")); err == nil {
		t.Errorf("the built-ins were written into the folder's templates.json")
	}
}

func TestFolderTemplatesLayOverTheBuiltIns(t *testing.T) {
	overrides := `{"codex-ro":{"adapter":"codex-app-server","model":"fixture-model","sandbox":"read-only","approval_policy":"never"},` +
		`"codex":{"adapter":"codex-app-server","model":"fixture-model","sandbox":"read-only","approval_policy":"never"}}`
	r := newTemplatesRoom(t, "builtin-over", overrides)
	keys, entries := templateKeys(t, configTemplates(t, r))
	want := []string{"codex", "claude", "opencode", "copilot", "antigravity", "codex-ro"}
	if !reflect.DeepEqual(keys, want) {
		t.Fatalf("templates keys = %v, want the built-ins in file order, a replaced one in its place, new keys last: %v", keys, want)
	}
	replacement := map[string]any{"adapter": "codex-app-server", "model": "fixture-model", "sandbox": "read-only", "approval_policy": "never"}
	if !reflect.DeepEqual(entries["codex"], replacement) || !reflect.DeepEqual(entries["codex-ro"], replacement) {
		t.Errorf("codex = %v, codex-ro = %v, want both the folder's whole entry %v", entries["codex"], entries["codex-ro"], replacement)
	}
	if got := entries["claude"]; got["sandbox"] != "danger-full-access" {
		t.Errorf("claude stays the built-in: %v", got)
	}
	if shown := string(menuCommand(t, r.run, "config", "show")); strings.Contains(shown, "built-in choices only") || !strings.Contains(shown, "templates.json: ") {
		t.Errorf("config show must report the folder's templates.json:\n%s", shown)
	}
	// The folder's file alone is what is on disk; the built-ins are never written into it.
	data, err := os.ReadFile(filepath.Join(r.project, ".teamup", "config", "templates.json"))
	if err != nil || strings.Contains(string(data), "antigravity") {
		t.Errorf("the folder's templates.json must hold only the folder's own entries: %v %s", err, data)
	}
}

// requestRaw is api.request without decoding, so key order survives.
func (api *externalAPI) requestRaw(method, path string, body any, handle string) (int, []byte) {
	api.t.Helper()
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			api.t.Fatal(err)
		}
		reader = bytes.NewReader(data)
	}
	request, err := http.NewRequest(method, "http://teamup.local"+path, reader)
	if err != nil {
		api.t.Fatal(err)
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if handle != "" {
		request.Header.Set("Authorization", "TeamupSession "+handle)
	}
	response, err := api.client.Do(request)
	if err != nil {
		api.t.Fatalf("public API %s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 16<<20))
	if err != nil {
		api.t.Fatal(err)
	}
	return response.StatusCode, data
}

type templatesRoom struct {
	h         *conformanceHarness
	project   string
	run       func(...string) ([]byte, error)
	api       *externalAPI
	serviceID string
}

// newTemplatesRoom starts a room with the Agent manager enabled and ready and
// the model-free Codex and Claude apps on its path. folderTemplates is the
// folder's templates.json, or empty for no file.
func newTemplatesRoom(t *testing.T, name, folderTemplates string) *templatesRoom {
	t.Helper()
	return newTemplatesRoomWithBundle(t, name, folderTemplates, "")
}

// newTemplatesRoomWithBundle is newTemplatesRoom with the bundle's own
// config-defaults/templates.json replaced by bundleTemplates when given.
func newTemplatesRoomWithBundle(t *testing.T, name, folderTemplates, bundleTemplates string) *templatesRoom {
	t.Helper()
	h := newConformanceHarness(t)
	h.env = replaceEnvironment(h.env, "TEAMUP_TEST_IDLE_TIMEOUT=5m")
	manager := buildTerminalMenuBundle(t, h.root, "session-manager", []string{"plugin.schema.json", "templates.schema.json"})
	if bundleTemplates != "" {
		if err := os.WriteFile(filepath.Join(filepath.Dir(manager), "config-defaults", "templates.json"), []byte(bundleTemplates), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	bin := filepath.Join(h.root, "apps")
	codexHome := filepath.Join(h.root, "codex-home")
	for _, dir := range []string{bin, codexHome} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	buildBinary(t, "fixture-codex-app-server", filepath.Join(bin, "fixture-codex-app-server"), ".")
	buildBinary(t, "..", filepath.Join(bin, "codex"), "-tags", "acceptance", "./acceptance/followup/fake-codex-app")
	buildBinary(t, "..", filepath.Join(bin, "claude"), "-tags", "acceptance", "./acceptance/followup/fake-claude")
	h.env = replaceEnvironment(h.env, "CODEX_HOME="+codexHome, "PATH="+bin+":/usr/bin:/bin")
	project := h.project(t, name)
	h.installBundle(t, project, manager)
	if folderTemplates != "" {
		if err := os.WriteFile(filepath.Join(project, ".teamup", "config", "templates.json"), []byte(folderTemplates), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run := webProjectCommand(h, project, 30*time.Second)
	menuCommand(t, run, "config", "set", "on_demand", "true")
	menuCommand(t, run, "start")
	t.Cleanup(func() { _, _ = run("stop") })
	serviceID := serviceIDFromEnablement(t, menuCommand(t, run, "plugin", "enable", "teamup.session-manager", "--json"))
	api := h.api(t, project)
	waitServiceAvailabilityWithin(t, api, api.operator(), serviceID, "ready", 60*time.Second)
	return &templatesRoom{h: h, project: project, run: run, api: api, serviceID: serviceID}
}

// agentWorkerState is the worker state of the named agent in `agent list --json`.
func (r *templatesRoom) agentWorkerState(t *testing.T, name string) string {
	t.Helper()
	out, err := r.run("agent", "list", "--json")
	if err != nil {
		return ""
	}
	var page struct {
		Members []struct {
			Name   string `json:"display_name"`
			Worker *struct {
				State string `json:"state"`
			} `json:"worker"`
		} `json:"members"`
	}
	if json.Unmarshal(out, &page) != nil {
		return ""
	}
	for _, member := range page.Members {
		if member.Name == name && member.Worker != nil {
			return member.Worker.State
		}
	}
	return ""
}

// A folder with no templates.json can create an agent from a built-in choice.
func TestAgentCreateFromBuiltInTemplates(t *testing.T) {
	r := newTemplatesRoom(t, "builtin-create", "")
	if _, err := os.Stat(filepath.Join(r.project, ".teamup", "config", "templates.json")); err == nil {
		t.Fatal("fixture precondition: the folder has a templates.json")
	}
	work := filepath.Join(r.h.root, "work")
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ template, model string }{{"claude", "sonnet"}, {"codex", "fixture-model"}} {
		name := "built-in-" + tc.template
		out, err := r.run("agent", "create", "--template", tc.template, "--folder", work, "--model", tc.model, "--effort", "medium", "--name", name, "--json")
		if err != nil {
			t.Fatalf("agent create --template %s: %v\n%s", tc.template, err, out)
		}
		var created struct {
			MemberID string `json:"member_id"`
		}
		if json.Unmarshal(out, &created) != nil || created.MemberID == "" {
			t.Fatalf("agent create --template %s printed no member: %s", tc.template, out)
		}
		var state string
		for deadline := time.Now().Add(90 * time.Second); time.Now().Before(deadline); time.Sleep(500 * time.Millisecond) {
			if state = r.agentWorkerState(t, name); state == "running" {
				break
			}
		}
		if state != "running" {
			t.Errorf("the %s agent made from a built-in choice never joined: worker state %q", tc.template, state)
		}
	}
}

// A room started with a templates.json that breaks the schema still has its
// built-in choices, and says what is wrong with the file.
func TestRoomStartedWithABrokenTemplatesFileKeepsTheBuiltIns(t *testing.T) {
	r := newTemplatesRoom(t, "builtin-broken", `{"codex":{"adapter":"not-an-adapter"}}`)
	keys, entries := templateKeys(t, configTemplates(t, r))
	if len(keys) != len(builtInTemplates) || entries["codex"]["adapter"] != "codex-app-server" {
		t.Errorf("a room started with a refused file must apply the built-ins alone; got keys %v, codex %v", keys, entries["codex"])
	}
	status, body := r.api.requestRaw(http.MethodGet, "/v1/config", nil, r.api.operator())
	var document struct {
		Problems []string `json:"problems"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &document) != nil || !strings.Contains(strings.Join(document.Problems, "\n"), "templates.json") {
		t.Errorf("the problem with templates.json must be listed in the configuration's problems: %d %v", status, document.Problems)
	}
}

// bigTemplates is a templates file close to the per-file limit whose strings
// grow the most when the room encodes them, with names prefixed by prefix. All entries use Codex, so an agent can be
// created from any of them.
func bigTemplates(prefix string, count int) (text string, names []string) {
	filler := strings.Repeat("<", 16384) // one byte in the file, six once the room encodes it for a service
	entries := make([]string, 0, count)
	for i := 0; i < count; i++ {
		name := fmt.Sprintf("%s-%d", prefix, i)
		names = append(names, name)
		entries = append(entries, fmt.Sprintf(`%q:{"adapter":"codex-app-server","model":"fixture-model","sandbox":"read-only","approval_policy":"never","base_instructions":%q}`, name, filler))
	}
	return "{" + strings.Join(entries, ",") + "}", names
}

// The bundle's and the folder's templates files at their size limit, with the
// settings file, reach the Agent manager together and the room still starts.
func TestRoomWithLargeTemplatesFromBothSourcesStarts(t *testing.T) {
	bundleText, bundleNames := bigTemplates("bundle-big", 15)
	folderText, folderNames := bigTemplates("folder-big", 15)
	if len(bundleText) > 256<<10 || len(folderText) > 256<<10 {
		t.Fatalf("fixture precondition: a templates file is over the per-file limit (%d, %d)", len(bundleText), len(folderText))
	}
	r := newTemplatesRoomWithBundle(t, "builtin-large", folderText, bundleText)
	keys, _ := templateKeys(t, configTemplates(t, r))
	if want := append(append([]string{}, bundleNames...), folderNames...); !reflect.DeepEqual(keys, want) {
		t.Fatalf("applied templates = %v, want the bundle's %d then the folder's %d: %v", keys, len(bundleNames), len(folderNames), want)
	}
	work := filepath.Join(r.h.root, "work")
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, template := range []string{bundleNames[0], folderNames[0]} {
		name := "large-" + template
		out, err := r.run("agent", "create", "--template", template, "--folder", work, "--model", "fixture-model", "--effort", "medium", "--name", name, "--json")
		if err != nil {
			t.Fatalf("agent create --template %s: %v\n%s", template, err, out)
		}
		var state string
		for deadline := time.Now().Add(90 * time.Second); time.Now().Before(deadline); time.Sleep(500 * time.Millisecond) {
			if state = r.agentWorkerState(t, name); state == "running" {
				break
			}
		}
		if state != "running" {
			t.Errorf("the agent made from %s never joined: worker state %q", template, state)
		}
	}
}
