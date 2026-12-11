//go:build acceptance && workerhost

package followup

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
)

// The real session-manager host with its Claude Code
// adapter, `claude` replaced by fake-claude through the plugin section's
// claude_binary .
// No model is called.

type managedRealHost struct {
	f       *fixture
	owner   string
	hostID  string
	records string
}

func newManagedRealHost(t *testing.T) *managedRealHost {
	t.Helper()
	return newConfiguredManagedRealHost(t, nil)
}

func newConfiguredManagedRealHost(t *testing.T, sectionValues map[string]any) *managedRealHost {
	return newConfiguredManagedRealHostMode(t, sectionValues, 0o700)
}

func newConfiguredManagedRealHostMode(t *testing.T, sectionValues map[string]any, folderMode os.FileMode) *managedRealHost {
	t.Helper()
	f := newFixtureAtMode(t, "project", folderMode)
	f.installSessionManager()
	dir := filepath.Join(f.root, "fakeclaude")
	f.goBuildTagged(".", filepath.Join(dir, "claude"), "./acceptance/followup/fake-claude", "acceptance")
	values := map[string]any{"claude_binary": filepath.Join(dir, "claude")}
	for key, value := range sectionValues {
		values[key] = value
	}
	section, _ := json.Marshal(values)
	f.writeCfg("plugins/"+sessionManagerID+".json", string(section))
	tpl, _ := json.Marshal(map[string]any{"claude-worker": map[string]any{"adapter": "claude-stream-json", "model": "sonnet", "reasoning_effort": "medium"}})
	f.writeCfg("templates.json", string(tpl))
	f.up()
	f.must("plugin", "enable", sessionManagerID, "--json")
	h := &managedRealHost{f: f, owner: f.operator(), records: filepath.Join(dir, "records")}
	var hosts struct {
		Hosts []struct {
			HostID string          `json:"host_id"`
			Report json.RawMessage `json:"report"`
		} `json:"hosts"`
	}
	f.waitFor(30*time.Second, func() bool {
		res := f.do(http.MethodGet, "/v1/hosts", h.owner, nil)
		if res.Status != http.StatusOK || json.Unmarshal(res.Body, &hosts) != nil {
			return false
		}
		return len(hosts.Hosts) == 1 && string(hosts.Hosts[0].Report) != "null"
	}, "the session-manager host listed with its capability report")
	h.hostID = hosts.Hosts[0].HostID
	return h
}

func (h *managedRealHost) waitCommand(member, id string, within time.Duration) managedCommand {
	h.f.t.Helper()
	var cmd managedCommand
	h.f.waitFor(within, func() bool {
		h.f.do(http.MethodGet, "/v1/workers/"+member+"/commands/"+id, h.owner, nil).decode(h.f.t, &cmd)
		return cmd.State != "pending"
	}, "command "+id+" to finish")
	return cmd
}

type managedWorker struct {
	State  string  `json:"state"`
	Model  *string `json:"model"`
	Effort *string `json:"effort"`
	HostID string  `json:"host_id"`
}

func (h *managedRealHost) worker(member string) *managedWorker {
	h.f.t.Helper()
	var doc struct {
		Worker *managedWorker `json:"worker"`
	}
	h.f.do(http.MethodGet, "/v1/members/"+member, h.owner, nil).decode(h.f.t, &doc)
	return doc.Worker
}

func (h *managedRealHost) waitState(member, state string, within time.Duration) {
	h.f.t.Helper()
	h.f.waitFor(within, func() bool { w := h.worker(member); return w != nil && w.State == state }, "worker state "+state)
}

type managedLaunch struct {
	Args []string          `json:"args"`
	Env  map[string]string `json:"env"`
	PID  int               `json:"pid"`
}

// launches returns the managed launches (not the model-free probes), oldest first.
func (h *managedRealHost) launches() []managedLaunch {
	h.f.t.Helper()
	files, _ := filepath.Glob(filepath.Join(h.records, "launch-*.json"))
	sort.Strings(files)
	var out []managedLaunch
	for _, file := range files {
		data, _ := os.ReadFile(file)
		var l managedLaunch
		if json.Unmarshal(data, &l) == nil && l.Env["TEAMUP_MANAGED_MEMBER"] != "" {
			out = append(out, l)
		}
	}
	return out
}

func argValue(args []string, name string) (string, bool) {
	for i, a := range args {
		if a == name && i+1 < len(args) {
			return args[i+1], true
		}
	}
	return "", false
}

func (h *managedRealHost) create(name, model string, effort any) managedCreated {
	h.f.t.Helper()
	body := map[string]any{"kind": "create", "idempotency_key": "run-" + name, "args": map[string]any{
		"host": h.hostID, "template": "claude-worker", "folder": h.f.project, "model": model, "effort": effort, "display_name": name, "description": "", "autocompact": "auto"}}
	res := h.f.do(http.MethodPost, "/v1/workers", h.owner, body)
	if res.Status != http.StatusCreated {
		h.f.t.Fatalf("create = %d %s", res.Status, res.Body)
	}
	var c managedCreated
	res.decode(h.f.t, &c)
	return c
}

// a create on the
// real host starts Claude Code with §9's exact argv and §8's environment; its
// Managed connector attaches (the member is online) and the worker runs.
func TestWorkerHostHostCreateStartsManagedClaude(t *testing.T) {
	h := newManagedRealHost(t)
	c := h.create("hc-worker", "sonnet", "medium")
	if cmd := h.waitCommand(c.MemberID, c.Command.CommandID, 40*time.Second); cmd.State != "done" {
		t.Fatalf("the create ends done: %+v", cmd)
	}
	h.waitState(c.MemberID, "running", 30*time.Second)
	launches := h.launches()
	if len(launches) != 1 {
		t.Fatalf("one managed launch, got %d", len(launches))
	}
	l := launches[0]
	for _, want := range []string{"--print", "--verbose"} {
		found := false
		for _, a := range l.Args {
			found = found || a == want
		}
		if !found {
			t.Errorf("Start's argv carries %s: %q", want, l.Args)
		}
	}
	for _, a := range l.Args {
		if a == "--strict-mcp-config" {
			t.Errorf("Start's argv has no --strict-mcp-config: %q", l.Args)
		}
	}
	for flag, want := range map[string]string{"--input-format": "stream-json", "--output-format": "stream-json", "--model": "sonnet", "--effort": "medium"} {
		if got, _ := argValue(l.Args, flag); got != want {
			t.Errorf("Start's %s is %q, want %q: %q", flag, got, want, l.Args)
		}
	}
	core := filepath.Join(h.f.project, ".teamup", "programs", "core", "teamup-core")
	wantMCP := `{"mcpServers":{"teamup":{"command":"` + core + `","args":["connector","claude","mcp","--managed","--project","` + h.f.project + `"]}}}`
	if got, _ := argValue(l.Args, "--mcp-config"); got != wantMCP {
		t.Errorf("--mcp-config is exactly %s, got %s", wantMCP, got)
	}
	if got, _ := argValue(l.Args, "--allowedTools"); !strings.Contains(got, "mcp__teamup__*") {
		t.Errorf("--allowedTools includes mcp__teamup__*: %q", got)
	}
	session, ok := argValue(l.Args, "--session-id")
	if !ok || !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(session) {
		t.Errorf("a new conversation starts with --session-id <UUID v4>: %q", l.Args)
	}
	if l.Env["TEAMUP_MANAGED_MEMBER"] != c.MemberID || l.Env["TEAMUP_MANAGED_SUBJECT"] != "claude-code-session-v1:"+session ||
		!regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(l.Env["TEAMUP_MANAGED_NONCE"]) || !filepath.IsAbs(l.Env["TEAMUP_MANAGED_LINK"]) {
		t.Errorf("§8's four variables: %v", l.Env)
	}
	online := false
	for _, m := range h.f.members(h.owner) {
		online = online || (m.ID == c.MemberID && m.Presence == "online")
	}
	if !online {
		t.Errorf("the managed connector attached: the member is online")
	}
}

// Stop ends the app and the worker is stopped; Start
// Launches again and resumes the same conversation.
func TestWorkerHostHostStopStartResumes(t *testing.T) {
	h := newManagedRealHost(t)
	c := h.create("hs-worker", "sonnet", "medium")
	h.waitCommand(c.MemberID, c.Command.CommandID, 40*time.Second)
	h.waitState(c.MemberID, "running", 30*time.Second)
	first := h.launches()[0]
	session, _ := argValue(first.Args, "--session-id")
	cmd := func(kind string) managedCommand {
		res := h.f.do(http.MethodPost, "/v1/workers/"+c.MemberID+"/commands", h.owner, map[string]any{"kind": kind, "args": map[string]any{}, "idempotency_key": "run-" + kind})
		var admitted managedCommand
		res.decode(t, &admitted)
		return h.waitCommand(c.MemberID, admitted.CommandID, 40*time.Second)
	}
	if got := cmd("stop"); got.State != "done" {
		t.Fatalf("stop ends done: %+v", got)
	}
	h.waitState(c.MemberID, "stopped", 30*time.Second)
	if _, err := os.Stat(filepath.Join("/proc", itoa(first.PID))); err == nil {
		t.Errorf("Stop ends the app process (pid %d still exists)", first.PID)
	}
	if got := cmd("start"); got.State != "done" {
		t.Fatalf("start ends done: %+v", got)
	}
	h.waitState(c.MemberID, "running", 30*time.Second)
	all := h.launches()
	if len(all) != 2 {
		t.Fatalf("two managed launches, got %d", len(all))
	}
	if got, _ := argValue(all[1].Args, "--resume"); got != session {
		t.Errorf("the second Start resumes the same conversation (--resume %s): %q", session, all[1].Args)
	}
}

// the mail half:
// mail sent to a stopped managed Claude worker doesn't start it and isn't
// Seen; after Start it lands: the member's read_state gets seen_at after the
// Start, not before.
func TestWorkerHostHostMailLandsAfterStart(t *testing.T) {
	h := newManagedRealHost(t)
	h.f.writeCfg("settings.json", settingsJSON("normal_delay_ms", "1000", "fetch_interval_ms", "2000"))
	if out, code := h.f.reload(); code != 0 {
		t.Fatalf("fixture precondition: reload settings.json: %d\n%s", code, out)
	}
	c := h.create("hm-worker", "sonnet", "medium")
	h.waitCommand(c.MemberID, c.Command.CommandID, 40*time.Second)
	h.waitState(c.MemberID, "running", 30*time.Second)
	cmd := func(kind string) managedCommand {
		res := h.f.do(http.MethodPost, "/v1/workers/"+c.MemberID+"/commands", h.owner, map[string]any{"kind": kind, "args": map[string]any{}, "idempotency_key": "wake-" + kind})
		var admitted managedCommand
		res.decode(t, &admitted)
		return h.waitCommand(c.MemberID, admitted.CommandID, 40*time.Second)
	}
	if got := cmd("stop"); got.State != "done" {
		t.Fatalf("fixture precondition: stop ends done: %+v", got)
	}
	h.waitState(c.MemberID, "stopped", 30*time.Second)
	person := h.f.sender()
	mail := h.f.post(person, h.f.channelID(person), c.MemberID, "wake-mail", nil)
	seenAt := func() (time.Time, bool) {
		var doc struct {
			ReadState []struct {
				MemberID string  `json:"member_id"`
				SeenAt   *string `json:"seen_at"`
			} `json:"read_state"`
		}
		h.f.do(http.MethodGet, "/v1/messages/"+mail.ID, h.owner, nil).decode(t, &doc)
		for _, rs := range doc.ReadState {
			if rs.MemberID == c.MemberID && rs.SeenAt != nil {
				at, err := time.Parse(time.RFC3339Nano, *rs.SeenAt)
				if err != nil {
					t.Fatalf("seen_at is RFC 3339: %q", *rs.SeenAt)
				}
				return at, true
			}
		}
		return time.Time{}, false
	}
	time.Sleep(6 * time.Second) // several normal delays and fetch intervals
	if w := h.worker(c.MemberID); w == nil || w.State != "stopped" {
		t.Errorf("mail doesn't start a stopped worker: %+v", w)
	}
	if at, ok := seenAt(); ok {
		t.Fatalf("mail to a stopped worker isn't Seen before Start (seen_at %s)", at)
	}
	startedAt := time.Now()
	if got := cmd("start"); got.State != "done" {
		t.Fatalf("start ends done: %+v", got)
	}
	h.waitState(c.MemberID, "running", 30*time.Second)
	var at time.Time
	h.f.waitFor(60*time.Second, func() bool {
		var ok bool
		at, ok = seenAt()
		return ok
	}, "after Start the mail lands: the worker's read_state gets seen_at")
	if at.Before(startedAt) {
		t.Errorf("seen_at %s is after the Start (%s), not before", at, startedAt)
	}
}

// The capability report lists list_models'
// choices; a change to another offered model is done and read back; a model
// Not offered is refused with its text.
func TestWorkerHostHostModelChoices(t *testing.T) {
	h := newManagedRealHost(t)
	// 2a: the host's first report can list no adapters while Codex's model
	// list is still being read; the case reads the report once it lists the
	// adapters.
	var res apiResult
	h.f.waitFor(60*time.Second, func() bool {
		res = h.f.do(http.MethodGet, "/v1/hosts", h.owner, nil)
		return strings.Contains(string(res.Body), `"adapter":"claude-stream-json"`)
	}, "the capability report to list the adapters")
	if !strings.Contains(string(res.Body), `{"model":"sonnet","efforts":["low","medium","high"]}`) || !strings.Contains(string(res.Body), `{"model":"haiku","efforts":[]}`) {
		t.Errorf("the capability report lists the app's models and levels from list_models: %s", res.Body)
	}
	c := h.create("hm-worker", "sonnet", "medium")
	h.waitCommand(c.MemberID, c.Command.CommandID, 40*time.Second)
	h.waitState(c.MemberID, "running", 30*time.Second)
	change := func(model string, effort any) managedCommand {
		res := h.f.do(http.MethodPost, "/v1/workers/"+c.MemberID+"/commands", h.owner, map[string]any{"kind": "change_model", "args": map[string]any{"model": model, "effort": effort}, "idempotency_key": "managed-claude-" + model})
		var admitted managedCommand
		res.decode(t, &admitted)
		return h.waitCommand(c.MemberID, admitted.CommandID, 40*time.Second)
	}
	if got := change("haiku", nil); got.State != "done" {
		t.Errorf("a change to an offered model ends done: %+v", got)
	}
	if w := h.worker(c.MemberID); w == nil || w.Model == nil || *w.Model != "haiku" || w.Effort != nil {
		t.Errorf("the card shows the read-back pair haiku / no effort: %+v", w)
	}
	got := change("nope", nil)
	if got.State != "refused" || got.ResultText == nil || !regexp.MustCompile(`^.+ doesn't offer the model nope\. Choose one of the models it lists\.$`).MatchString(*got.ResultText) {
		t.Errorf("a model not offered is refused `<App> doesn't offer the model nope. Choose one of the models it lists.`: %+v %v", got, got.ResultText)
	}
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
