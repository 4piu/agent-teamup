//go:build acceptance && p6one

package followup

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// P6-1 slice cases (logs/P6/cases/P6-case-list.md, sha fee357d8; contract
// 2026-10-27-p6-worker-management-contract-claude.md and the normative
// interfaces/p6-1.yaml at dev-notes d75a42a). A fake worker host is the
// tester's fixture service under a manifest that declares managed_adapters;
// it sends the host routes with its own service session. No app, no model.
// Build tag p6one keeps these out of root runs until P6-1 is built.
//
// Run: go test -tags 'acceptance p6one' -count=1 -timeout 30m -run '^TestP6' -v ./acceptance/followup

const p6Model = "claude-sonnet-5-5"

// fakeHost is one installed fake worker host.
type fakeHost struct {
	f         *fixture
	pluginID  string
	name      string // manifest display_name
	dir       string // the fixture service's state directory
	serviceID string
	n         int
}

// installFakeHost installs and enables the fixture service as a host plugin
// (pluginID, display name) whose manifest declares the given adapters, or no
// managed_adapters at all when adapters is empty.
func (f *fixture) installFakeHost(pluginID, name string, adapters ...string) *fakeHost {
	f.t.Helper()
	h := &fakeHost{f: f, pluginID: pluginID, name: name, dir: filepath.Join(f.root, "service-"+pluginID)}
	bundle := filepath.Join(h.dir, "bundle")
	state := filepath.Join(h.dir, "state")
	for _, d := range []string{filepath.Join(bundle, "config-defaults"), state} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			f.t.Fatal(err)
		}
	}
	f.goBuildTagged(".", filepath.Join(bundle, "teamup-fu-fixture-service"), "./acceptance/followup/fixture-service", "acceptance")
	raw, err := os.ReadFile(filepath.Join(f.repoRoot(), "acceptance", "followup", "fixture-service", "manifest.json"))
	if err != nil {
		f.t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		f.t.Fatal(err)
	}
	doc["plugin_id"], doc["display_name"] = pluginID, name
	doc["entrypoint"].(map[string]any)["arguments"] = []string{state}
	if len(adapters) > 0 && pluginID == "fu.host" {
		// The first host declares the templates.json schema, as the session
		// manager does; without a declaring plugin the room treats templates
		// as unused (configprovider), and create has no template to read.
		doc["config_schemas"] = map[string]any{"templates.json": "schemas/templates.schema.json"}
		schema, err := os.ReadFile(filepath.Join(f.repoRoot(), "plugins", "session-manager", "schemas", "templates.schema.json"))
		if err != nil {
			f.t.Fatalf("fixture precondition: the templates schema: %v", err)
		}
		if err := os.MkdirAll(filepath.Join(bundle, "schemas"), 0o700); err != nil {
			f.t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(bundle, "schemas", "templates.schema.json"), schema, 0o600); err != nil {
			f.t.Fatal(err)
		}
	}
	if len(adapters) > 0 {
		var list []map[string]any
		for _, a := range adapters {
			ns := map[string]string{"claude-stream-json": "claude-code-session-v1", "codex-app-server": "codex", "opencode-service": "opencode", "copilot-acp": "copilot"}[a]
			list = append(list, map[string]any{"adapter_id": a, "adapter_version": "1", "subject_namespace": ns})
		}
		doc["managed_adapters"] = list
	}
	manifest, _ := json.Marshal(doc)
	defaults, _ := json.Marshal(map[string]any{"state_dir": state})
	for file, data := range map[string][]byte{"manifest.json": manifest, "THIRD_PARTY_NOTICES.txt": []byte("Test fixture has no third-party dependencies.\n"), "config-defaults/settings.json": defaults} {
		if err := os.WriteFile(filepath.Join(bundle, file), data, 0o600); err != nil {
			f.t.Fatal(err)
		}
	}
	manager := filepath.Join(f.root, "teamup-entry")
	if _, err := os.Lstat(manager); err != nil {
		f.goBuild(".", manager, "./cmd/teamup")
	}
	install := exec.Command(manager, "install", bundle)
	install.Dir, install.Env = f.project, f.env
	if out, err := install.CombinedOutput(); err != nil {
		f.t.Fatalf("fixture precondition: install host bundle %s: %v\n%s", pluginID, err, out)
	}
	f.must("plugin", "enable", pluginID, "--json")
	h.dir = state
	f.waitFor(actionTimeout, func() bool { _, err := os.Stat(filepath.Join(state, "ready")); return err == nil }, "the fake host's ready marker")
	id, err := os.ReadFile(filepath.Join(state, "service_id"))
	if err != nil || !strings.HasPrefix(string(id), "svc_") {
		f.t.Fatalf("fixture precondition: the fake host's service ID: %q %v", id, err)
	}
	h.serviceID = string(id)
	return h
}

type hostReply struct {
	Status int    `json:"status"`
	Body   string `json:"body"`
	Err    string `json:"error"`
}

func (r hostReply) code() string {
	var e struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal([]byte(r.Body), &e)
	return e.Error.Code + ": " + e.Error.Message
}

// call sends one request as the host (its own service session).
func (h *fakeHost) call(method, path string, body any) hostReply {
	h.f.t.Helper()
	h.n++
	name := fmt.Sprintf("p6-%d-%d", time.Now().UnixNano(), h.n)
	cmd := map[string]any{"name": name, "kind": "http", "method": method, "path": path}
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			h.f.t.Fatal(err)
		}
		cmd["body"] = json.RawMessage(raw)
	}
	enc, _ := json.Marshal(cmd)
	tmp := filepath.Join(h.dir, "cmd", name+".tmp")
	if err := os.WriteFile(tmp, enc, 0o600); err != nil {
		h.f.t.Fatal(err)
	}
	if err := os.Rename(tmp, filepath.Join(h.dir, "cmd", name+".json")); err != nil {
		h.f.t.Fatal(err)
	}
	out := filepath.Join(h.dir, "out", name+".json")
	var reply hostReply
	h.f.waitFor(actionTimeout, func() bool {
		data, err := os.ReadFile(out)
		return err == nil && json.Unmarshal(data, &reply) == nil
	}, "the fake host's answer to "+method+" "+path)
	if reply.Err != "" {
		h.f.t.Fatalf("fixture precondition: the fake host could not reach the room: %s", reply.Err)
	}
	return reply
}

// report sends the host's capability report.
func (h *fakeHost) report(candidates ...string) hostReply {
	h.f.t.Helper()
	var cands []map[string]any
	for _, c := range candidates {
		cands = append(cands, map[string]any{"conversation": c, "title": "conversation " + c[:8], "folder": h.f.project})
	}
	if cands == nil {
		cands = []map[string]any{}
	}
	return h.call(http.MethodPut, "/v1/hosts/self", map[string]any{
		"default_folder": h.f.project,
		"adapters": []map[string]any{{
			"adapter": "claude-stream-json", "available": true, "default_model": p6Model, "default_effort": "medium",
			"models":         []map[string]any{{"model": p6Model, "efforts": []string{"low", "medium", "high"}}},
			"remove_options": []string{"keep"}, "candidates": cands,
			"capabilities": map[string]any{"compact": false, "stop_task": false, "change_model": true},
			"autocompact":  map[string]any{"min": 100000, "max": 1000000},
		}},
	})
}

type p6Command struct {
	CommandID  string          `json:"command_id"`
	MemberID   string          `json:"member_id"`
	Kind       string          `json:"kind"`
	Args       json.RawMessage `json:"args"`
	State      string          `json:"state"`
	ResultText *string         `json:"result_text"`
}

// pending returns the commands the host fetches.
func (h *fakeHost) pending() []p6Command {
	h.f.t.Helper()
	r := h.call(http.MethodGet, "/v1/hosts/self/commands?state=pending", nil)
	if r.Status != http.StatusOK {
		h.f.t.Fatalf("host GET /v1/hosts/self/commands: %d %s", r.Status, r.Body)
	}
	var page struct {
		Items []p6Command `json:"items"`
	}
	if err := json.Unmarshal([]byte(r.Body), &page); err != nil {
		h.f.t.Fatalf("host commands page: %v %s", err, r.Body)
	}
	return page.Items
}

// p6Room is a room with one connected, reporting fake host and a template.
type p6Room struct {
	f     *fixture
	owner string
	host  *fakeHost
}

func newP6Room(t *testing.T) *p6Room {
	t.Helper()
	f := newFixture(t)
	f.up()
	r := &p6Room{f: f, owner: f.operator()}
	r.host = f.installFakeHost("fu.host", "Fixture Host", "claude-stream-json")
	r.templates(map[string]any{"claude-worker": map[string]any{"adapter": "claude-stream-json", "model": p6Model, "reasoning_effort": "medium"}})
	if rep := r.host.report(); rep.Status != http.StatusNoContent {
		t.Fatalf("PUT /v1/hosts/self (capability report) = %d %s, want 204", rep.Status, rep.Body)
	}
	return r
}

func (r *p6Room) templates(doc map[string]any) {
	r.f.t.Helper()
	raw, _ := json.Marshal(doc)
	r.f.writeCfg("templates.json", string(raw))
	if out, code := r.f.reload(); code != 0 {
		r.f.t.Fatalf("fixture precondition: reload templates.json: %d\n%s", code, out)
	}
}

func createBody(host, template, name string) map[string]any {
	return map[string]any{"kind": "create", "idempotency_key": "p6-" + name + "-" + randomHex32()[:8], "args": map[string]any{
		"host": host, "template": template, "folder": "/tmp", "model": p6Model, "effort": "medium",
		"display_name": name, "description": "", "autocompact": "auto",
	}}
}

func errorOf(r apiResult) (code, message string) {
	var e struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(r.Body, &e)
	return e.Error.Code, e.Error.Message
}

func expectRefusal(t *testing.T, what string, r apiResult, status int, code, message string) {
	t.Helper()
	gotCode, gotMessage := errorOf(r)
	if r.Status != status || gotCode != code || (message != "" && gotMessage != message) {
		t.Errorf("%s: want %d %s %q, got %d %s %q", what, status, code, message, r.Status, gotCode, gotMessage)
	}
}

type p6Created struct {
	MemberID string    `json:"member_id"`
	Command  p6Command `json:"command"`
}

// create admits a create command and returns the member and command.
func (r *p6Room) create(name string) p6Created {
	r.f.t.Helper()
	res := r.f.do(http.MethodPost, "/v1/workers", r.owner, createBody(r.host.serviceID, "claude-worker", name))
	if res.Status != http.StatusCreated {
		r.f.t.Fatalf("POST /v1/workers create %s = %d %s, want 201", name, res.Status, res.Body)
	}
	var c p6Created
	res.decode(r.f.t, &c)
	return c
}

func (r *p6Room) countAgents() int {
	n := 0
	for _, m := range r.f.members(r.owner) {
		if m.Kind == "agent" {
			n++
		}
	}
	return n
}

// ---- A. hosts ---------------------------------------------------------------

// A1 (R-3, room.md §1): the reporting host is listed once, with its report;
// a service whose running manifest declares no managed_adapters is refused
// 403 not_a_host on every /v1/hosts/self* route.
func TestP6A1HostListedAndNotAHost(t *testing.T) {
	r := newP6Room(t)
	var hosts struct {
		Hosts []struct {
			HostID      string `json:"host_id"`
			DisplayName string `json:"display_name"`
			Report      *struct {
				DefaultFolder string `json:"default_folder"`
				Adapters      []struct {
					Adapter string `json:"adapter"`
				} `json:"adapters"`
			} `json:"report"`
		} `json:"hosts"`
	}
	res := r.f.do(http.MethodGet, "/v1/hosts", r.owner, nil)
	if res.Status != http.StatusOK {
		t.Fatalf("GET /v1/hosts = %d %s", res.Status, res.Body)
	}
	res.decode(t, &hosts)
	if len(hosts.Hosts) != 1 || hosts.Hosts[0].HostID != r.host.serviceID || hosts.Hosts[0].DisplayName != "Fixture Host" ||
		hosts.Hosts[0].Report == nil || hosts.Hosts[0].Report.DefaultFolder != r.f.project ||
		len(hosts.Hosts[0].Report.Adapters) != 1 || hosts.Hosts[0].Report.Adapters[0].Adapter != "claude-stream-json" {
		t.Errorf("want exactly the fake host with its report (adapter claude-stream-json, default_folder): %s", res.Body)
	}
	plain := r.f.installFakeHost("fu.plain", "Plain Service")
	for _, call := range []struct{ method, path string }{
		{http.MethodPut, "/v1/hosts/self"},
		{http.MethodGet, "/v1/hosts/self/commands?state=pending"},
		{http.MethodPut, "/v1/hosts/self/workers/mem_00000000000000000000000000"},
		{http.MethodPost, "/v1/hosts/self/commands/cmd_00000000000000000000000000:result"},
	} {
		var body any
		if call.method != http.MethodGet {
			body = map[string]any{}
		}
		got := plain.call(call.method, call.path, body)
		if got.Status != http.StatusForbidden || got.code() != "not_a_host: Only a worker host can send this." {
			t.Errorf("%s %s from a service without managed_adapters: want 403 not_a_host `Only a worker host can send this.`, got %d %s", call.method, call.path, got.Status, got.Body)
		}
	}
	res = r.f.do(http.MethodGet, "/v1/hosts", r.owner, nil)
	if strings.Contains(string(res.Body), plain.serviceID) {
		t.Errorf("a service that isn't a host is listed by GET /v1/hosts: %s", res.Body)
	}
}

// A5 (D-R7): with no host connected, create is refused `No worker host is
// connected.`; with the chosen host gone, `The host <name> isn't connected.`;
// both before any member is created.
func TestP6A5NoEligibleHost(t *testing.T) {
	f := newFixture(t)
	f.up()
	owner := f.operator()
	before := len(f.members(owner))
	res := f.do(http.MethodPost, "/v1/workers", owner, createBody("svc_00000000000000000000000000", "claude-worker", "a5-none"))
	expectRefusal(t, "create with no host", res, http.StatusConflict, "no_host", "No worker host is connected.")
	h := f.installFakeHost("fu.host", "Fixture Host", "claude-stream-json")
	h.report()
	f.must("plugin", "disable", "fu.host", "--json")
	f.waitFor(actionTimeout, func() bool {
		return !strings.Contains(string(f.do(http.MethodGet, "/v1/hosts", owner, nil).Body), h.serviceID)
	}, "the disabled host to leave GET /v1/hosts")
	res = f.do(http.MethodPost, "/v1/workers", owner, createBody(h.serviceID, "claude-worker", "a5-gone"))
	if res.Status != http.StatusConflict {
		t.Errorf("create on a host that isn't connected: want 409, got %d %s", res.Status, res.Body)
	}
	if code, msg := errorOf(res); code != "host_not_connected" && code != "no_host" {
		t.Errorf("create on a host that isn't connected: want host_not_connected `The host Fixture Host isn't connected.` (or no_host when it was the only one), got %s %q", code, msg)
	} else if code == "host_not_connected" && msg != "The host Fixture Host isn't connected." {
		t.Errorf("host_not_connected text: got %q", msg)
	}
	if after := len(f.members(owner)); after != before {
		t.Errorf("a refused create made a member (%d -> %d)", before, after)
	}
}

// ---- B. create / add existing -----------------------------------------------

// B1 and I8 (R-5, R-10, R-18, interface file): create admits a managed member
// and a pending command; a replay returns the same 201 body; the host fetches
// the command; its result is recorded and the exact command read shows it.
func TestP6B1CreateAdmittedAndDone(t *testing.T) {
	r := newP6Room(t)
	body := createBody(r.host.serviceID, "claude-worker", "b1-worker")
	first := r.f.do(http.MethodPost, "/v1/workers", r.owner, body)
	if first.Status != http.StatusCreated {
		t.Fatalf("POST /v1/workers create = %d %s, want 201", first.Status, first.Body)
	}
	var c p6Created
	first.decode(t, &c)
	if !regexp.MustCompile(`^mem_[0-9a-z]{26}$`).MatchString(c.MemberID) || c.Command.Kind != "create" || c.Command.State != "pending" || c.Command.ResultText != nil {
		t.Errorf("want a member ID and a pending create command with null result_text: %s", first.Body)
	}
	if replay := r.f.do(http.MethodPost, "/v1/workers", r.owner, body); replay.Status != http.StatusCreated || string(replay.Body) != string(first.Body) {
		t.Errorf("a replay of the idempotency key returns the original 201 body: %d %s", replay.Status, replay.Body)
	}
	found := false
	for _, cmd := range r.host.pending() {
		if cmd.CommandID == c.Command.CommandID && cmd.Kind == "create" && cmd.MemberID == c.MemberID {
			found = true
		}
	}
	if !found {
		t.Fatalf("the host does not receive the pending create")
	}
	if res := r.host.call(http.MethodPost, "/v1/hosts/self/commands/"+c.Command.CommandID+":result", map[string]any{"outcome": "done", "text": ""}); res.Status != http.StatusNoContent {
		t.Fatalf("host result = %d %s, want 204", res.Status, res.Body)
	}
	var cmd p6Command
	read := r.f.do(http.MethodGet, "/v1/workers/"+c.MemberID+"/commands/"+c.Command.CommandID, r.owner, nil)
	if read.Status != http.StatusOK {
		t.Fatalf("GET one command = %d %s", read.Status, read.Body)
	}
	read.decode(t, &cmd)
	if cmd.State != "done" || cmd.CommandID != c.Command.CommandID {
		t.Errorf("the exact command read shows the recorded result: %s", read.Body)
	}
	unknown := r.f.do(http.MethodGet, "/v1/workers/"+c.MemberID+"/commands/cmd_00000000000000000000000000", r.owner, nil)
	expectRefusal(t, "an unknown command ID (R-12a)", unknown, http.StatusNotFound, "not_found", "No such command.")
	other := r.create("b1-other")
	cross := r.f.do(http.MethodGet, "/v1/workers/"+other.MemberID+"/commands/"+c.Command.CommandID, r.owner, nil)
	expectRefusal(t, "another member's command ID (R-12a)", cross, http.StatusNotFound, "not_found", "No such command.")
	again := r.host.call(http.MethodPost, "/v1/hosts/self/commands/"+c.Command.CommandID+":result", map[string]any{"outcome": "failed", "text": "changed"})
	if again.Status != http.StatusConflict || again.code() != "result_conflict: This command already has a different result." {
		t.Errorf("a different result for a finished create: want 409 result_conflict, got %d %s", again.Status, again.Body)
	}
}

// B3, B10(d), G3 (D-R8): a duplicate name, an empty name, a 65-character
// name and a control character are refused with D-R8's texts; nothing made.
func TestP6B3NameRules(t *testing.T) {
	r := newP6Room(t)
	r.create("b3-taken")
	before := r.countAgents()
	expectRefusal(t, "duplicate name", r.f.do(http.MethodPost, "/v1/workers", r.owner, createBody(r.host.serviceID, "claude-worker", "b3-taken")),
		http.StatusConflict, "name_taken", "A member called b3-taken already exists.")
	for _, name := range []string{"", strings.Repeat("n", 65), "bad\x07name"} {
		// The key must be valid on its own, so the name rule is what refuses.
		body := createBody(r.host.serviceID, "claude-worker", name)
		body["idempotency_key"] = "p6-b3-" + randomHex32()[:8]
		expectRefusal(t, fmt.Sprintf("name %q", name), r.f.do(http.MethodPost, "/v1/workers", r.owner, body),
			http.StatusUnprocessableEntity, "input_invalid", "Names must be 1–64 characters with no control characters.")
	}
	if after := r.countAgents(); after != before {
		t.Errorf("a refused create made a member (%d -> %d)", before, after)
	}
}

// B5 (R-19, interface file): adding a conversation already in the room is
// refused at admission, 409 conversation_in_room, with no member or command.
func TestP6B5DuplicateAddExisting(t *testing.T) {
	r := newP6Room(t)
	const conv = "123e4567-e89b-12d3-a456-4266141740d5"
	r.host.report(conv)
	add := func(name string) apiResult {
		return r.f.do(http.MethodPost, "/v1/workers", r.owner, map[string]any{"kind": "add_existing", "idempotency_key": "p6-b5-" + name, "args": map[string]any{
			"host": r.host.serviceID, "template": "claude-worker", "adapter": "claude-stream-json", "conversation": conv, "display_name": name, "description": "", "autocompact": "auto",
		}})
	}
	if res := add("b5-first"); res.Status != http.StatusCreated {
		t.Fatalf("first add_existing = %d %s, want 201", res.Status, res.Body)
	}
	before := r.countAgents()
	pendingBefore := len(r.host.pending())
	expectRefusal(t, "the same conversation again", add("b5-second"), http.StatusConflict, "conversation_in_room", "This conversation is already in the room as b5-first.")
	if after := r.countAgents(); after != before {
		t.Errorf("a refused add_existing made a member (%d -> %d)", before, after)
	}
	if n := len(r.host.pending()); n != pendingBefore {
		t.Errorf("a refused add_existing made a command (%d -> %d pending)", pendingBefore, n)
	}
}

// B10 (D-R7, D-R8, R-19, interface file): adapter_unavailable, the
// template/adapter mismatch, and the body shape checked before value rules.
func TestP6B10AdmissionRefusals(t *testing.T) {
	r := newP6Room(t)
	r.templates(map[string]any{
		"claude-worker": map[string]any{"adapter": "claude-stream-json", "model": p6Model, "reasoning_effort": "medium"},
		"codex-worker":  map[string]any{"adapter": "codex-app-server", "model": "gpt-5.5"},
	})
	r.create("b10-taken")
	before := r.countAgents()
	res := r.f.do(http.MethodPost, "/v1/workers", r.owner, createBody(r.host.serviceID, "codex-worker", "b10-codex"))
	if code, msg := errorOf(res); res.Status != http.StatusConflict || code != "adapter_unavailable" || !regexp.MustCompile(`^The host Fixture Host can't run .+ workers\.$`).MatchString(msg) {
		t.Errorf("a template whose adapter the host doesn't run: want 409 adapter_unavailable `The host Fixture Host can't run <App> workers.`, got %d %s %q", res.Status, code, msg)
	}
	res = r.f.do(http.MethodPost, "/v1/workers", r.owner, map[string]any{"kind": "add_existing", "idempotency_key": "p6-b10-mismatch", "args": map[string]any{
		"host": r.host.serviceID, "template": "claude-worker", "adapter": "codex-app-server", "conversation": "conv-b10", "display_name": "b10-mismatch", "description": "", "autocompact": "auto",
	}})
	if code, msg := errorOf(res); res.Status != http.StatusUnprocessableEntity || code != "input_invalid" || !regexp.MustCompile(`^The template claude-worker is for .+, not .+\.$`).MatchString(msg) {
		t.Errorf("add_existing adapter unlike its template's: want 422 input_invalid `The template claude-worker is for <App>, not <App2>.`, got %d %s %q", res.Status, code, msg)
	}
	shape := createBody(r.host.serviceID, "claude-worker", "b10-taken") // also a duplicate name
	delete(shape["args"].(map[string]any), "model")
	expectRefusal(t, "a body missing a field (and a duplicate name)", r.f.do(http.MethodPost, "/v1/workers", r.owner, shape), http.StatusBadRequest, "invalid_request", "")
	wrongType := createBody(r.host.serviceID, "claude-worker", "b10-type")
	wrongType["args"].(map[string]any)["description"] = 7
	expectRefusal(t, "a field of the wrong type", r.f.do(http.MethodPost, "/v1/workers", r.owner, wrongType), http.StatusBadRequest, "invalid_request", "")
	if after := r.countAgents(); after != before {
		t.Errorf("a refused admission made a member (%d -> %d)", before, after)
	}
}

// B11 (R-9): before any report, a command targets the host the create
// targeted, and only that host fetches it.
func TestP6B11TargetHostBeforeFirstReport(t *testing.T) {
	r := newP6Room(t)
	other := r.f.installFakeHost("fu.host2", "Second Host", "claude-stream-json")
	if rep := other.report(); rep.Status != http.StatusNoContent {
		t.Fatalf("second host report = %d %s", rep.Status, rep.Body)
	}
	c := r.create("b11-worker")
	res := r.f.do(http.MethodPost, "/v1/workers/"+c.MemberID+"/commands", r.owner, map[string]any{"kind": "stop", "args": map[string]any{}, "idempotency_key": "p6-b11-stop"})
	if res.Status != http.StatusCreated {
		t.Fatalf("stop before the first report = %d %s, want 201", res.Status, res.Body)
	}
	var stop p6Command
	res.decode(t, &stop)
	has := func(h *fakeHost, id string) bool {
		for _, cmd := range h.pending() {
			if cmd.CommandID == id {
				return true
			}
		}
		return false
	}
	if !has(r.host, stop.CommandID) {
		t.Errorf("the stop must go to the host the create targeted")
	}
	if has(other, stop.CommandID) {
		t.Errorf("the other host must not receive the stop")
	}
}

// ---- C. removal -------------------------------------------------------------

// C16 (R-31, interface file): `:dismiss` on a managed worker admits remove
// keep and returns the DismissalResult; a replay is replayed:true; a new key
// on the removed worker is 409 member_removed; the Dismissal has exactly its
// fields, kind remove (R-31, Claude-PM msg_rq0ztpjcdp1ceqy60hkka60bf4).
func TestP6C16DismissManagedWorker(t *testing.T) {
	r := newP6Room(t)
	c := r.create("c16-worker")
	var member struct {
		Revision int `json:"revision"`
	}
	r.f.do(http.MethodGet, "/v1/members/"+c.MemberID, r.owner, nil).decode(t, &member)
	body := map[string]any{"expected_revision": member.Revision, "confirm": true, "idempotency_key": "p6-c16-dismiss", "options": map[string]any{"delete_native_session": true}}
	res := r.f.do(http.MethodPost, "/v1/members/"+c.MemberID+":dismiss", r.owner, body)
	if res.Status != http.StatusOK {
		t.Fatalf(":dismiss = %d %s, want 200", res.Status, res.Body)
	}
	var result struct {
		Result      string  `json:"result"`
		Replayed    bool    `json:"replayed"`
		DismissalID string  `json:"dismissal_id"`
		CommandID   *string `json:"command_id"`
	}
	res.decode(t, &result)
	if result.Result != "dismissed" || result.Replayed || !strings.HasPrefix(result.DismissalID, "dsm_") || result.CommandID == nil {
		t.Fatalf("want {result: dismissed, replayed: false, dismissal_id: dsm_…, command_id: cmd_…}: %s", res.Body)
	}
	var cmd p6Command
	r.f.do(http.MethodGet, "/v1/workers/"+c.MemberID+"/commands/"+*result.CommandID, r.owner, nil).decode(t, &cmd)
	var args map[string]any
	_ = json.Unmarshal(cmd.Args, &args)
	if cmd.Kind != "remove" || args["conversation"] != "keep" || len(args) != 1 {
		t.Errorf("`:dismiss` on a managed worker admits remove {conversation: keep} (delete_native_session ignored): %+v %s", cmd, cmd.Args)
	}
	replay := r.f.do(http.MethodPost, "/v1/members/"+c.MemberID+":dismiss", r.owner, body)
	var again struct {
		Replayed    bool   `json:"replayed"`
		DismissalID string `json:"dismissal_id"`
	}
	replay.decode(t, &again)
	if replay.Status != http.StatusOK || !again.Replayed || again.DismissalID != result.DismissalID {
		t.Errorf("a replay returns the first result with replayed: true: %d %s", replay.Status, replay.Body)
	}
	body["idempotency_key"] = "p6-c16-dismiss-2"
	expectRefusal(t, ":dismiss under a new key", r.f.do(http.MethodPost, "/v1/members/"+c.MemberID+":dismiss", r.owner, body), http.StatusConflict, "member_removed", "The worker was removed.")
	doc := r.f.do(http.MethodGet, "/v1/members/"+c.MemberID+"/dismissal", r.owner, nil)
	var fields map[string]json.RawMessage
	if doc.Status != http.StatusOK || json.Unmarshal(doc.Body, &fields) != nil {
		t.Fatalf("GET dismissal = %d %s", doc.Status, doc.Body)
	}
	want := []string{"command_id", "created_at", "delete_native_session", "dismissal_id", "kind", "member_id"}
	var got []string
	for k := range fields {
		got = append(got, k)
	}
	if strings.Join(sorted(got), ",") != strings.Join(want, ",") || string(fields["kind"]) != `"remove"` || string(fields["command_id"]) != `"`+*result.CommandID+`"` {
		t.Errorf("the Dismissal has exactly %v, kind remove and the remove's command_id: %s", want, doc.Body)
	}
}

// ---- G. command line ----------------------------------------------------------

// G7 (cli.md §1): `teamup worker hosts` prints the host block; an unknown
// worker and remove without --yes exit 2 with their texts; the removed
// commands are gone.
func TestP6G7WorkerCommandLine(t *testing.T) {
	r := newP6Room(t)
	out, _, code := r.f.run("worker", "hosts")
	if code != 0 || !strings.Contains(out, "Fixture Host ("+r.host.serviceID+")\n") || !strings.Contains(out, "  claude-stream-json: "+p6Model) {
		t.Errorf("`teamup worker hosts`: want `Fixture Host (%s)` then `  claude-stream-json: %s`, exit 0; got %d:\n%s", r.host.serviceID, p6Model, code, out)
	}
	r.create("g7-worker")
	stdout, stderr, code := r.f.run("worker", "remove", "g7-worker")
	if code != 2 || !strings.Contains(stdout+stderr, "Add --yes to remove g7-worker.") {
		t.Errorf("remove without --yes: want exit 2 and `Add --yes to remove g7-worker.`, got %d:\n%s%s", code, stdout, stderr)
	}
	stdout, stderr, code = r.f.run("worker", "stop", "g7-nobody")
	if code != 2 || !strings.Contains(stdout+stderr, "No single worker is called g7-nobody.") {
		t.Errorf("an unknown worker: want exit 2 and `No single worker is called g7-nobody.`, got %d:\n%s%s", code, stdout, stderr)
	}
	stdout, stderr, code = r.f.run("worker", "remove", "g7-worker", "--yes")
	if code != 0 || !regexp.MustCompile(`Removing g7-worker… \(cmd_[0-9a-z]{26}\)`).MatchString(stdout) {
		t.Errorf("remove --yes: want exit 0 and `Removing g7-worker… (<command_id>)`, got %d:\n%s%s", code, stdout, stderr)
	}
	for _, gone := range []string{"spawn", "enroll", "options", "show"} {
		if _, _, code := r.f.run("worker", gone); code == 0 {
			t.Errorf("`teamup worker %s` is removed (cli.md §1) but exits 0", gone)
		}
	}
}

// ---- I. wire fields -----------------------------------------------------------

// I8 (interface file): a worker report's adapter reaches the member's worker
// object with the reporting host's ID.
func TestP6I8WorkerAdapterField(t *testing.T) {
	r := newP6Room(t)
	c := r.create("i8-worker")
	rep := r.host.call(http.MethodPut, "/v1/hosts/self/workers/"+c.MemberID, map[string]any{
		"adapter": "claude-stream-json", "state": "running", "sub_state": "idle", "reason": nil, "model": p6Model, "effort": "medium",
		"context": nil, "quota": []any{}, "recovering_since": nil, "autocompact": "auto",
	})
	if rep.Status != http.StatusNoContent {
		t.Fatalf("worker report = %d %s, want 204", rep.Status, rep.Body)
	}
	var doc struct {
		Member struct {
			Worker *struct {
				Adapter string `json:"adapter"`
				HostID  string `json:"host_id"`
				State   string `json:"state"`
			} `json:"worker"`
		} `json:"member"`
		Worker *struct {
			Adapter string `json:"adapter"`
			HostID  string `json:"host_id"`
			State   string `json:"state"`
		} `json:"worker"`
	}
	res := r.f.do(http.MethodGet, "/v1/members/"+c.MemberID, r.owner, nil)
	res.decode(t, &doc)
	w := doc.Worker
	if w == nil {
		w = doc.Member.Worker
	}
	if w == nil || w.Adapter != "claude-stream-json" || w.HostID != r.host.serviceID || w.State != "running" {
		t.Errorf("the member's worker carries adapter claude-stream-json, the host's ID and the state: %s", res.Body)
	}
}

func sorted(s []string) []string {
	out := append([]string(nil), s...)
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

// C16b (R-31, interface file DismissalResult): dismissing an agent the person
// runs themselves relays nothing (command_id present and null); asking to delete its
// native session gives option_not_applied.
func TestP6C16bDismissOwnApp(t *testing.T) {
	f := newFixture(t)
	f.up()
	owner := f.operator()
	for i, del := range []bool{false, true} {
		subject := fmt.Sprintf("p6-c16b-own-%d", i)
		id := f.enroll(subject, subject)
		f.connect(subject, subject, nil)
		var member struct {
			Revision int `json:"revision"`
		}
		f.do(http.MethodGet, "/v1/members/"+id, owner, nil).decode(t, &member)
		res := f.do(http.MethodPost, "/v1/members/"+id+":dismiss", owner, map[string]any{
			"expected_revision": member.Revision, "confirm": true, "idempotency_key": "p6-c16b-" + subject, "options": map[string]any{"delete_native_session": del}})
		var result struct {
			Result    string  `json:"result"`
			CommandID *string `json:"command_id"`
		}
		res.decode(t, &result)
		want := "dismissed"
		if del {
			want = "option_not_applied"
		}
		if res.Status != http.StatusOK || result.Result != want || result.CommandID != nil || !strings.Contains(string(res.Body), `"command_id":null`) {
			t.Errorf("dismiss own app (delete_native_session %v): want result %s with command_id null, got %d %s", del, want, res.Status, res.Body)
		}
	}
}
