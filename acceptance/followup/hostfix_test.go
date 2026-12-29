//go:build acceptance && managedagents

package followup

// HOSTFIX acceptance, on a scratch room with the real
// session-manager host. Codex: the real app-server behind fake-codex-gate
// (one onboarding turn per worker is its only model call) which withholds
// the app's settings report or read-back on demand. OpenCode: the real server
// behind fake-opencode-gate and a loopback provider stub. The operation runs
// through the room API (the worker command), and the result is read there.
//
// Run: go test -tags 'acceptance managedagents' -count=1 -timeout 30m -run '^TestHostfix' -v ./acceptance/followup

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const (
	hostfixUnconfirmed = "The app didn't confirm the change."
	hostfixCodexRange  = "The auto-compact limit for Codex must be between 100000 and 1000000 tokens."
)

type gateRecord map[string]any

func gateRecords(dir string) []gateRecord {
	raw, _ := os.ReadFile(filepath.Join(dir, "gate-record.jsonl"))
	var out []gateRecord
	for _, line := range strings.Split(string(raw), "\n") {
		var rec gateRecord
		if json.Unmarshal([]byte(line), &rec) == nil {
			out = append(out, rec)
		}
	}
	return out
}

func (g gateRecord) str(key string) string { s, _ := g[key].(string); return s }

func touch(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func hostfixCodexRoom(t *testing.T) *codexRoom {
	t.Helper()
	codexRoomHook = func(f *fixture, room *codexRoom, section, templates map[string]any) {
		// The onboarding turn is the one real model call per worker (owner standing
		// permission, AGENTS 7; Alice and Dave, option 1): the real app refuses to read
		// a thread that has had no turn. The gate's `no-model` mode stays unused and `no-withhold` lets the turn complete.
		for _, name := range []string{"gate-on", "no-withhold", "record-methods"} {
			touch(t, room.wrapper, name)
		}
	}
	defer func() { codexRoomHook = nil }()
	return newManagedCodexRoom(t)
}

// otherPair is a listed model and effort other than the current pair, the same
// model's other effort when it has one.
func (r *codexRoom) otherPair(adapterID, model, effort string) (string, string) {
	r.f.t.Helper()
	models := r.adapters()[adapterID].Models
	for _, m := range models {
		if m.Model != model {
			continue
		}
		for _, e := range m.Efforts {
			if e != effort {
				return m.Model, e
			}
		}
	}
	for _, m := range models {
		if m.Model != model {
			e := ""
			if len(m.Efforts) > 0 {
				e = m.Efforts[0]
			}
			return m.Model, e
		}
	}
	r.f.t.Fatalf("fixture precondition: %s lists a second pair: %+v", adapterID, models)
	return "", ""
}

// pair is the model and effort the worker row shows.
func (r *codexRoom) pair(member string) (string, string) {
	r.f.t.Helper()
	_, _, w := r.worker(member)
	var model, effort string
	_ = json.Unmarshal(w["model"], &model)
	_ = json.Unmarshal(w["effort"], &effort)
	return model, effort
}

// hostPIDs are the room's session-manager processes.
func (r *codexRoom) hostPIDs() []int {
	var out []int
	for _, h := range codexProcesses(r.f.root, "teamup-session-manager") {
		pid, _, _ := strings.Cut(h, " ")
		if n, err := strconv.Atoi(pid); err == nil {
			out = append(out, n)
		}
	}
	return out
}

func (r *codexRoom) killHost() {
	r.f.t.Helper()
	pids := r.hostPIDs()
	if len(pids) == 0 {
		r.f.t.Fatalf("fixture precondition: a session-manager process under %s", r.f.root)
	}
	for _, pid := range pids {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
}

// startChange sends change_model and returns the command without waiting.
func (r *codexRoom) startChange(member, model, effort string) codexCmd {
	r.f.t.Helper()
	var effortValue any
	if effort != "" {
		effortValue = effort
	}
	res := r.f.do(http.MethodPost, "/v1/workers/"+member+"/commands", r.owner, map[string]any{"kind": "change_model", "args": map[string]any{"model": model, "effort": effortValue}, "idempotency_key": "hf-" + randomHex32()[:10]})
	var cmd codexCmd
	res.decode(r.f.t, &cmd)
	if res.Status != http.StatusCreated {
		r.f.t.Fatalf("change_model = %d %s", res.Status, res.Body)
	}
	return cmd
}

// waitSettled waits until the command is neither pending nor unknown: the room
// reports "unknown" while the host is away, and the restarted host settles it.
func (r *codexRoom) waitSettled(member, id string, within time.Duration) codexCmd {
	r.f.t.Helper()
	var cmd codexCmd
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		cmd = r.command(member, id)
		if cmd.State != "pending" && cmd.State != "unknown" {
			return cmd
		}
		time.Sleep(time.Second)
	}
	return cmd
}

func (r *codexRoom) command(member, id string) codexCmd {
	var cmd codexCmd
	r.f.do(http.MethodGet, "/v1/workers/"+member+"/commands/"+id, r.owner, nil).decode(r.f.t, &cmd)
	return cmd
}

func hostfixSettings(recs []gateRecord) (updates []gateRecord) {
	for _, rec := range recs {
		if rec.str("event") == "native_method" && rec.str("method") == "thread/settings/update" {
			updates = append(updates, rec)
		}
	}
	return updates
}

// (rule 22.4), Codex: the app never reports the new pair.
func TestHostfixCodexUnconfirmedChangeIsUndone(t *testing.T) {
	r := hostfixCodexRoom(t)
	m := r.createCodex("hf-a1", "auto")
	model, effort := r.cheapModel()
	nextModel, nextEffort := r.otherPair("codex-app-server", model, effort)
	rowModel, rowEffort := r.pair(m)
	touch(t, r.wrapper, "drop-settings")
	c := r.run(m, "change_model", map[string]any{"model": nextModel, "effort": nextEffort}, 120*time.Second)
	if c.State != "failed" || c.text() != hostfixUnconfirmed {
		t.Errorf("HOSTFIX_PRODUCT_FAILURE: change_model with an unreported pair ends failed with %q, got %+v", hostfixUnconfirmed, c)
	}
	if gotModel, gotEffort := r.pair(m); gotModel != rowModel || gotEffort != rowEffort {
		t.Errorf("HOSTFIX_PRODUCT_FAILURE: the worker row is unchanged: %s/%s then %s/%s", rowModel, rowEffort, gotModel, gotEffort)
	}
	withheld := false
	for _, rec := range gateRecords(r.wrapper) {
		withheld = withheld || rec.str("event") == "withheld_settings_notification"
	}
	if !withheld {
		t.Fatalf("fixture precondition: the app's settings notification was withheld from the host")
	}
	// The undo: after the unconfirmed update the host sets the previous pair again.
	updates := hostfixSettings(gateRecords(r.wrapper))
	if len(updates) < 2 {
		t.Fatalf("HOSTFIX_PRODUCT_FAILURE: the host sets the previous pair again after the failure: settings updates seen %v", updates)
	}
	last := updates[len(updates)-1]
	if last.str("model") != rowModel || last.str("effort") != rowEffort {
		t.Errorf("HOSTFIX_PRODUCT_FAILURE: the last settings update carries the previous pair %s/%s, got %s/%s", rowModel, rowEffort, last.str("model"), last.str("effort"))
	}
	// The app's own read-back: a host restart reads the model of the joined worker.
	mark := len(gateRecords(r.wrapper))
	r.killHost()
	r.f.waitFor(180*time.Second, func() bool {
		s, b, _ := r.worker(m)
		if s != "running" || b != "idle" || len(r.hostPIDs()) == 0 {
			return false
		}
		for _, rec := range gateRecords(r.wrapper)[mark:] {
			if rec.str("event") == "thread_read_result" {
				return true
			}
		}
		return false
	}, "the worker back running with the app's model read after the host restarted")
	var frame string
	for _, rec := range gateRecords(r.wrapper)[mark:] {
		if rec.str("event") == "thread_read_result" {
			frame = rec.str("frame")
		}
	}
	if !strings.Contains(frame, `"`+rowModel+`"`) || (rowEffort != "" && !strings.Contains(frame, `"`+rowEffort+`"`)) {
		t.Errorf("HOSTFIX_PRODUCT_FAILURE: the app's model read back is the previous pair %s/%s: %s", rowModel, rowEffort, frame)
	}
}

// (rule 4), Codex: the host dies after the update, before the read-back.
func TestHostfixCodexRestartSettlesModelChange(t *testing.T) {
	r := hostfixCodexRoom(t)
	m := r.createCodex("hf-a2", "auto")
	model, effort := r.cheapModel()
	nextModel, nextEffort := r.otherPair("codex-app-server", model, effort)
	rowModel, rowEffort := r.pair(m)
	touch(t, r.wrapper, "hold-read")
	mark := len(gateRecords(r.wrapper))
	cmd := r.startChange(m, nextModel, nextEffort)
	r.f.waitFor(60*time.Second, func() bool {
		for _, rec := range gateRecords(r.wrapper)[mark:] {
			if rec.str("event") == "withheld_thread_read" {
				return true
			}
		}
		return false
	}, "the host waiting at the read-back")
	if now := r.command(m, cmd.CommandID); now.State != "pending" {
		t.Fatalf("fixture precondition: the change is pending at the held read-back: %+v", now)
	}
	r.killHost()
	if err := os.Remove(filepath.Join(r.wrapper, "hold-read")); err != nil {
		t.Fatal(err)
	}
	settled := r.waitSettled(m, cmd.CommandID, 240*time.Second)
	switch settled.State {
	case "done":
		if gotModel, gotEffort := r.pair(m); gotModel != nextModel || gotEffort != nextEffort {
			t.Errorf("HOSTFIX_PRODUCT_FAILURE: the change ended done, so the row shows %s/%s, got %s/%s", nextModel, nextEffort, gotModel, gotEffort)
		}
	case "failed":
		if gotModel, gotEffort := r.pair(m); gotModel != rowModel || gotEffort != rowEffort {
			t.Errorf("HOSTFIX_PRODUCT_FAILURE: the change ended failed, so the row keeps %s/%s, got %s/%s", rowModel, rowEffort, gotModel, gotEffort)
		}
	default:
		t.Errorf("HOSTFIX_PRODUCT_FAILURE: after the restart the change ends done or failed, got %+v", settled)
	}
	r.waitIdle(m, 120*time.Second)
}

// (rule 22), Codex: change_autocompact is answered from the last report
// With no native call, even though a capability read would fail.
func TestHostfixAutocompactNeedsNoNativeCall(t *testing.T) {
	r := hostfixCodexRoom(t)
	m := r.createCodex("hf-a3", 151337)
	// A capability read starts a fresh codex through the stand-in; with the real
	// Codex path gone it cannot succeed.
	if err := os.Remove(filepath.Join(r.wrapper, "real-codex")); err != nil {
		t.Fatal(err)
	}
	mark := len(gateRecords(r.wrapper))
	pidsBefore := codexProcesses(r.f.root, "codexwrap")
	c := r.run(m, "change_autocompact", map[string]any{"autocompact": 203337}, 60*time.Second)
	if c.State != "done" || c.text() != codexApplies {
		t.Errorf("HOSTFIX_PRODUCT_FAILURE: change_autocompact is done with %q while a capability read would fail: %+v", codexApplies, c)
	}
	for _, bad := range []any{99999, 1000001} {
		c := r.run(m, "change_autocompact", map[string]any{"autocompact": bad}, 60*time.Second)
		if c.State != "refused" || c.text() != hostfixCodexRange {
			t.Errorf("HOSTFIX_PRODUCT_FAILURE: autocompact %v is refused with the range text: %+v", bad, c)
		}
	}
	for _, rec := range gateRecords(r.wrapper)[mark:] {
		if rec.str("event") == "native_method" {
			t.Errorf("HOSTFIX_PRODUCT_FAILURE: no native call for change_autocompact, saw %v", rec)
		}
	}
	if after := codexProcesses(r.f.root, "codexwrap"); len(after) > len(pidsBefore) {
		t.Errorf("HOSTFIX_PRODUCT_FAILURE: no new app process for change_autocompact: before %v after %v", pidsBefore, after)
	}
	if s, b, _ := r.worker(m); s != "running" || b != "idle" {
		t.Errorf("the worker is still running · idle, got %s · %s", s, b)
	}
}

// ---- OpenCode ---------------------------------------------------------------

// hostfixOCInput is the loopback provider's reported input_tokens (JSON number text).
var hostfixOCInput = "1"

// The loopback provider records the body of every model request it gets, and
// calls hostfixOCBlock (when set) before answering one, so a case can keep a
// turn open.
var (
	hostfixOCMu     sync.Mutex
	hostfixOCBodies []string
	hostfixOCBlock  func()
)

func hostfixOCRequests() []string {
	hostfixOCMu.Lock()
	defer hostfixOCMu.Unlock()
	return append([]string(nil), hostfixOCBodies...)
}

type hostfixOC struct {
	*codexRoom
	wrapper string
}

func hostfixOpenCodeRoom(t *testing.T) *hostfixOC {
	t.Helper()
	real, err := exec.LookPath("opencode")
	if err != nil {
		t.Fatalf("fixture precondition: opencode installed: %v", err)
	}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/count_tokens") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"input_tokens":1}`)
			return
		}
		body, _ := io.ReadAll(r.Body)
		hostfixOCMu.Lock()
		hostfixOCBodies = append(hostfixOCBodies, string(body))
		block := hostfixOCBlock
		hostfixOCMu.Unlock()
		if block != nil {
			block()
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, ev := range []struct{ kind, data string }{
			{"message_start", `{"type":"message_start","message":{"id":"msg_hostfix","type":"message","role":"assistant","model":"claude-haiku-4-5-20251001","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":` + hostfixOCInput + `,"output_tokens":1}}}`},
			{"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`},
			{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"OK"}}`},
			{"content_block_stop", `{"type":"content_block_stop","index":0}`},
			{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":1}}`},
			{"message_stop", `{"type":"message_stop"}`},
		} {
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.kind, ev.data)
		}
	}))
	t.Cleanup(provider.Close)
	model := func(name string) map[string]any {
		return map[string]any{"modelID": "claude-haiku-4-5-20251001", "name": name,
			"limit":        map[string]int{"context": 200000, "output": 1000},
			"capabilities": map[string]any{"tools": true, "input": []string{"text"}, "output": []string{"text"}}}
	}
	cfg, _ := json.Marshal(map[string]any{"providers": map[string]any{"owned-fixture": map[string]any{
		"name": "Owned loopback fixture", "package": "@ai-sdk/anthropic",
		"settings": map[string]any{"baseURL": provider.URL + "/v1", "apiKey": "owned-fake-only"},
		"models":   map[string]any{"fixture": model("Owned fixture"), "fixture2": model("Owned fixture two")},
	}}})
	var wrapper string
	codexRoomHook = func(f *fixture, room *codexRoom, section, templates map[string]any) {
		wrapper = filepath.Join(f.root, "ocwrap")
		if err := os.MkdirAll(wrapper, 0o700); err != nil {
			t.Fatal(err)
		}
		f.goBuildTagged(".", filepath.Join(wrapper, "opencode"), "./acceptance/followup/fake-opencode-gate", "acceptance")
		if err := os.WriteFile(filepath.Join(wrapper, "real-opencode"), []byte(real), 0o600); err != nil {
			t.Fatal(err)
		}
		// The host launches OpenCode with its own OPENCODE_CONFIG_CONTENT, so the
		// loopback provider goes in the global config file of the fixture's home.
		config := ""
		for _, kv := range f.env {
			if v, ok := strings.CutPrefix(kv, "XDG_CONFIG_HOME="); ok {
				config = v
			}
		}
		if config == "" {
			t.Fatalf("fixture precondition: the fixture's XDG_CONFIG_HOME")
		}
		if err := os.MkdirAll(filepath.Join(config, "opencode"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(config, "opencode", "opencode.json"), cfg, 0o600); err != nil {
			t.Fatal(err)
		}
		section["opencode_binary"] = filepath.Join(wrapper, "opencode")
		templates["opencode-worker"] = map[string]any{"adapter": "opencode-service", "sandbox": "danger-full-access"}
	}
	defer func() { codexRoomHook = nil }()
	base := newManagedCodexRoom(t)
	return &hostfixOC{codexRoom: base, wrapper: wrapper}
}

func (r *hostfixOC) create(name string) string {
	r.f.t.Helper()
	var models []string
	r.f.waitFor(60*time.Second, func() bool {
		models = nil
		for _, m := range r.adapters()["opencode-service"].Models {
			if strings.HasPrefix(m.Model, "owned-fixture/") {
				models = append(models, m.Model)
			}
		}
		return len(models) >= 2
	}, "the capability report lists the two loopback OpenCode models")
	res := r.f.do(http.MethodPost, "/v1/workers", r.owner, map[string]any{"kind": "create", "idempotency_key": "hf-c-" + name, "args": map[string]any{
		"host": r.hostID, "template": "opencode-worker", "folder": r.work, "model": models[0], "effort": r.effort(models[0]),
		"display_name": name, "description": "", "autocompact": "auto"}})
	if res.Status != http.StatusCreated {
		r.f.t.Fatalf("create %s = %d %s, want 201", name, res.Status, res.Body)
	}
	var c struct {
		MemberID string `json:"member_id"`
		Command  codexCmd `json:"command"`
	}
	res.decode(r.f.t, &c)
	if cmd := r.waitCmd(c.MemberID, c.Command.CommandID, 120*time.Second); cmd.State != "done" {
		r.f.t.Fatalf("create %s ends done: %+v", name, cmd)
	}
	r.waitIdle(c.MemberID, 90*time.Second)
	return c.MemberID
}

// effort is the first effort the report lists for the model, nil for none.
func (r *hostfixOC) effort(model string) any {
	for _, m := range r.adapters()["opencode-service"].Models {
		if m.Model == model && len(m.Efforts) > 0 {
			return m.Efforts[0]
		}
	}
	return nil
}

func (r *hostfixOC) other(current string) string {
	for _, m := range r.adapters()["opencode-service"].Models {
		if strings.HasPrefix(m.Model, "owned-fixture/") && m.Model != current {
			return m.Model
		}
	}
	r.f.t.Fatalf("fixture precondition: a second loopback model")
	return ""
}

func ocSwitches(recs []gateRecord) (out []string) {
	for _, rec := range recs {
		if rec.str("event") == "switch_model" {
			raw, _ := json.Marshal(rec["body"])
			out = append(out, string(raw))
		}
	}
	return out
}

// (rule 22.4), OpenCode: the app's answer to the read-back never comes.
func TestHostfixOpenCodeUnconfirmedChangeIsUndone(t *testing.T) {
	r := hostfixOpenCodeRoom(t)
	m := r.create("can-adopt-oc")
	rowModel, _ := r.pair(m)
	next := r.other(rowModel)
	touch(t, r.wrapper, "hold-get-once")
	mark := len(gateRecords(r.wrapper))
	c := r.run(m, "change_model", map[string]any{"model": next, "effort": r.effort(next)}, 120*time.Second)
	if c.State != "failed" || c.text() != hostfixUnconfirmed {
		t.Errorf("HOSTFIX_PRODUCT_FAILURE: change_model with an unconfirmed read-back ends failed with %q, got %+v", hostfixUnconfirmed, c)
	}
	if gotModel, _ := r.pair(m); gotModel != rowModel {
		t.Errorf("HOSTFIX_PRODUCT_FAILURE: the worker row is unchanged: %s then %s", rowModel, gotModel)
	}
	switches := ocSwitches(gateRecords(r.wrapper)[mark:])
	if len(switches) < 2 || !strings.Contains(switches[len(switches)-1], strings.TrimPrefix(rowModel, "owned-fixture/")) {
		t.Errorf("HOSTFIX_PRODUCT_FAILURE: the host sets the previous model %s again after the failure: switches %v", rowModel, switches)
	}
}

// (rule 4), OpenCode: the host dies after the switch, before the read-back.
func TestHostfixOpenCodeRestartSettlesModelChange(t *testing.T) {
	r := hostfixOpenCodeRoom(t)
	m := r.create("can-resume-oc")
	rowModel, _ := r.pair(m)
	next := r.other(rowModel)
	touch(t, r.wrapper, "hold-get")
	mark := len(gateRecords(r.wrapper))
	cmd := r.startChange(m, next, fmt.Sprint(r.effort(next)))
	r.f.waitFor(60*time.Second, func() bool {
		for _, rec := range gateRecords(r.wrapper)[mark:] {
			if rec.str("event") == "withheld_session_read" {
				return true
			}
		}
		return false
	}, "the host waiting at the read-back")
	if now := r.command(m, cmd.CommandID); now.State != "pending" {
		t.Fatalf("fixture precondition: the change is pending at the held read-back: %+v", now)
	}
	r.killHost()
	if err := os.Remove(filepath.Join(r.wrapper, "hold-get")); err != nil {
		t.Fatal(err)
	}
	settled := r.waitSettled(m, cmd.CommandID, 240*time.Second)
	switch settled.State {
	case "done":
		if got, _ := r.pair(m); got != next {
			t.Errorf("HOSTFIX_PRODUCT_FAILURE: the change ended done, so the row shows %s, got %s", next, got)
		}
	case "failed":
		if got, _ := r.pair(m); got != rowModel {
			t.Errorf("HOSTFIX_PRODUCT_FAILURE: the change ended failed, so the row keeps %s, got %s", rowModel, got)
		}
	default:
		t.Errorf("HOSTFIX_PRODUCT_FAILURE: after the restart the change ends done or failed, got %+v", settled)
	}
	r.waitIdle(m, 120*time.Second)
}
