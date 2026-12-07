//go:build acceptance && managedagents

package followup

// NEXTMODEL  fixtures for the real Codex and OpenCode apps, and one
// held-turn journey on each that fails on the base (a change_model on a busy
// worker is refused there). Only inference is a stand-in: nmProvider is a
// loopback provider that answers the Responses API (Codex) and the Messages API
// (OpenCode), holds the next inference request on demand until released, and
// records the model every request names (F-MODEL's method). The apps, the
// session-manager host and the room are real; no model is called.
//
// The held request is the turn: while it is held the app is busy, and it keeps
// the model it was sent with; the next request after a change names the pair the
// worker runs on. The acceptance journey reuses nmProvider, nmCodexRoom and nmOpenCodeRoom.
//
// Run: go test -tags 'acceptance managedagents' -count=1 -timeout 30m -v -run '^TestNextmodelApp' ./acceptance/followup

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pelletier/go-toml/v2"
)

type nmRequest struct {
	AtMs  int64
	Path  string
	Model string
	Held  bool   // the request was held at the provider until the release
	Body  string // the request body, to tell a title request from a turn's own
}

type nmProvider struct {
	*httptest.Server
	mu      sync.Mutex
	reqs    []nmRequest
	armed   int
	marker  string // only a request carrying it is held
	entered chan struct{}
	release chan struct{}
}

func newNmProvider(t *testing.T) *nmProvider {
	t.Helper()
	p := &nmProvider{entered: make(chan struct{}, 16), release: make(chan struct{})}
	p.Server = httptest.NewServer(http.HandlerFunc(p.serve))
	t.Cleanup(func() { p.freeAll(); p.Close() })
	return p
}

// arm holds every inference request that carries marker until let (an app may send
// more than one for a turn, a title request for instance).
func (p *nmProvider) arm(marker string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.armed = 1
	p.marker = marker
}

func (p *nmProvider) freeAll() {
	p.mu.Lock()
	defer p.mu.Unlock()
	select {
	case <-p.release:
	default:
		close(p.release)
	}
}

// let ends the hold: the held request answers, and a later arm holds again.
func (p *nmProvider) let() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.armed = 0
	close(p.release)
	p.release = make(chan struct{})
}

func (p *nmProvider) requests() []nmRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]nmRequest(nil), p.reqs...)
}

// startedAfter are the requests that began after t. An app may send several requests
// for one held turn (OpenCode adds a title request), all before the release; a turn
// the change started would send one after it.
func (p *nmProvider) startedAfter(t time.Time) []nmRequest {
	var out []nmRequest
	for _, q := range p.requests() {
		if time.UnixMilli(q.AtMs).After(t) {
			out = append(out, q)
		}
	}
	return out
}

func (p *nmProvider) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 16<<20))
	if strings.HasSuffix(r.URL.Path, "/count_tokens") {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"input_tokens":1}`)
		return
	}
	responses, messages := strings.HasSuffix(r.URL.Path, "/responses"), strings.HasSuffix(r.URL.Path, "/messages")
	if !responses && !messages {
		http.Error(w, "unexpected request", http.StatusNotFound)
		return
	}
	var req struct {
		Model string `json:"model"`
	}
	_ = json.Unmarshal(raw, &req)
	p.mu.Lock()
	hold := p.armed > 0 && strings.Contains(string(raw), p.marker)
	p.reqs = append(p.reqs, nmRequest{AtMs: time.Now().UnixMilli(), Path: r.URL.Path, Model: req.Model, Held: hold, Body: string(raw)})
	release := p.release
	p.mu.Unlock()
	if hold {
		select {
		case p.entered <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
	}
	w.Header().Set("Content-Type", "text/event-stream")
	if responses {
		for _, event := range []string{
			`{"type":"response.created","response":{"id":"resp_nm","object":"response","status":"in_progress","output":[]}}`,
			`{"type":"response.output_item.added","output_index":0,"item":{"id":"msg_nm","type":"message","status":"in_progress","role":"assistant","content":[]}}`,
			`{"type":"response.content_part.added","item_id":"msg_nm","output_index":0,"content_index":0,"part":{"type":"output_text","text":"","annotations":[]}}`,
			`{"type":"response.output_text.delta","item_id":"msg_nm","output_index":0,"content_index":0,"delta":"OK"}`,
			`{"type":"response.output_item.done","output_index":0,"item":{"id":"msg_nm","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"OK","annotations":[]}]}}`,
			`{"type":"response.completed","response":{"id":"resp_nm","object":"response","status":"completed","output":[{"id":"msg_nm","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"OK","annotations":[]}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
		} {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", event)
		}
		return
	}
	for _, ev := range []struct{ kind, data string }{
		{"message_start", `{"type":"message_start","message":{"id":"msg_nm","type":"message","role":"assistant","model":"` + req.Model + `","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":1,"output_tokens":1}}}`},
		{"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`},
		{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"OK"}}`},
		{"content_block_stop", `{"type":"content_block_stop","index":0}`},
		{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":1}}`},
		{"message_stop", `{"type":"message_stop"}`},
	} {
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.kind, ev.data)
	}
}

// waitEntered waits until the app's request is held at the provider.
func (p *nmProvider) waitEntered(t *testing.T) {
	t.Helper()
	select {
	case <-p.entered:
	case <-time.After(90 * time.Second):
		t.Fatalf("fixture precondition: the app's inference request reached the provider and is held")
	}
}

// nmCodexRoom is a Codex room whose app talks only to the provider (the
// onboarding turn too, so no real model is called).
func nmCodexRoom(t *testing.T) (*codexRoom, *nmProvider) {
	t.Helper()
	provider := newNmProvider(t)
	codexRoomHook = func(f *fixture, r *codexRoom, section, templates map[string]any) {
		var cfg struct {
			MCP map[string]any `toml:"mcp_servers"`
		}
		data, err := os.ReadFile(filepath.Join(r.codexHome, "config.toml"))
		if err != nil {
			t.Fatal(err)
		}
		if err = toml.Unmarshal(data, &cfg); err != nil {
			t.Fatal(err)
		}
		opts := []string{}
		for name := range cfg.MCP {
			opts = append(opts, "-c", "mcp_servers."+name+".enabled=false")
		}
		opts = append(opts, "-c", `model_provider="owned_native"`, "-c", `model_providers.owned_native={name="Owned loopback",base_url="`+provider.URL+`/v1",env_key="OWNED_NATIVE_API_KEY",wire_api="responses",requires_openai_auth=false}`, "-c", `approval_policy="never"`, "-c", `sandbox_mode="read-only"`, "-c", "projects."+fmt.Sprintf("%q", r.work)+`.trust_level="trusted"`)
		real, err := os.ReadFile(filepath.Join(r.wrapper, "real-codex"))
		if err != nil {
			t.Fatal(err)
		}
		encoded, _ := json.Marshal(opts)
		shim := filepath.Join(r.wrapper, "native-loopback")
		script := fmt.Sprintf("#!/usr/bin/python3\nimport os,sys,json\nos.environ['OWNED_NATIVE_API_KEY']='owned-loopback-only'\nreal=%q\nos.execv(real,[real]+sys.argv[1:]+json.loads(%q))\n", strings.TrimSpace(string(real)), string(encoded))
		for path, body := range map[string][]byte{shim: []byte(script), filepath.Join(r.wrapper, "real-codex"): []byte(shim), filepath.Join(r.wrapper, "gate-on"): []byte("1"), filepath.Join(r.wrapper, "observe-only"): []byte("1")} {
			mode := os.FileMode(0600)
			if path == shim {
				mode = 0700
			}
			if err = os.WriteFile(path, body, mode); err != nil {
				t.Fatal(err)
			}
		}
	}
	defer func() { codexRoomHook = nil }()
	return newManagedCodexRoom(t), provider
}

// nmOpenCodeRoom is an OpenCode room whose app talks only to the provider; the two
// listed models name different upstream models (nmOCModelA, nmOCModelB), so the
// provider sees which one a request runs on.
const (
	nmOCModelA = "claude-fixture-a"
	nmOCModelB = "claude-fixture-b"
)

func nmOpenCodeRoom(t *testing.T) (*hostfixOC, *nmProvider) {
	t.Helper()
	real, err := exec.LookPath("opencode")
	if err != nil {
		t.Fatalf("fixture precondition: opencode installed: %v", err)
	}
	provider := newNmProvider(t)
	model := func(name, id string) map[string]any {
		return map[string]any{"modelID": id, "name": name,
			"limit":        map[string]int{"context": 200000, "output": 1000},
			"capabilities": map[string]any{"tools": true, "input": []string{"text"}, "output": []string{"text"}}}
	}
	cfg, _ := json.Marshal(map[string]any{"providers": map[string]any{"owned-fixture": map[string]any{
		"name": "Owned loopback fixture", "package": "@ai-sdk/anthropic",
		"settings": map[string]any{"baseURL": provider.URL + "/v1", "apiKey": "owned-fake-only"},
		"models":   map[string]any{"fixture": model("Owned fixture", nmOCModelA), "fixture2": model("Owned fixture two", nmOCModelB)},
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
	return &hostfixOC{codexRoom: base, wrapper: wrapper}, provider
}

// nmQuickMail sets the normal mail delay short, as the other real-app cases do.
func nmQuickMail(t *testing.T, r *codexRoom) {
	t.Helper()
	var current struct {
		Revision string `json:"revision"`
	}
	r.f.do("GET", "/v1/config", r.owner, nil).decode(t, &current)
	settings := map[string]any{"normal_delay_ms": 5000, "max_message_bytes": 262144, "max_tool_result_bytes": 1048576, "land_message_count": 10}
	if v := r.f.do("PUT", "/v1/config/settings", r.owner, map[string]any{"expected_revision": current.Revision, "values": settings}); v.Status != 200 {
		t.Fatalf("fixture precondition: mail settings %d %s", v.Status, v.Body)
	}
}

// nmHeldJourney is the journey on a real app: a held turn, a change to the pair
// `next` while busy (pending, the worker still busy, nothing written), the turn
// released (the change done, the worker idle, the held request on the old model),
// and one message whose request names the new model.
func nmHeldJourney(t *testing.T, r *codexRoom, provider *nmProvider, member, next string, nextEffort any, oldModel, newModel string) {
	t.Helper()
	nmQuickMail(t, r)
	provider.arm("nextmodel hold")
	before := len(provider.requests())
	r.f.post(r.person, r.channel, member, "nextmodel hold", nil)
	provider.waitEntered(t)
	r.waitSub(member, "running", "busy", 60*time.Second)
	held := provider.requests()[before:]
	if len(held) == 0 || held[0].Model != oldModel {
		t.Fatalf("fixture precondition: the held request runs on %q: %+v", oldModel, held)
	}
	res := r.f.do(http.MethodPost, "/v1/workers/"+member+"/commands", r.owner, map[string]any{"kind": "change_model", "args": map[string]any{"model": next, "effort": nextEffort}, "idempotency_key": "nm-app-" + randomHex32()[:10]})
	var c codexCmd
	res.decode(t, &c)
	if res.Status != http.StatusCreated || c.State != "pending" {
		t.Fatalf("NEXTMODEL_PRODUCT_FAILURE: change_model on a busy worker is admitted and stays pending, got %d %+v", res.Status, c)
	}
	time.Sleep(3 * time.Second)
	if s, b, _ := r.worker(member); s != "running" || b != "busy" {
		t.Errorf("NEXTMODEL_PRODUCT_FAILURE: the worker stays running · busy while the turn is open, got %s · %s", s, b)
	}
	if got := r.command(member, c.CommandID); got.State != "pending" {
		t.Fatalf("NEXTMODEL_PRODUCT_FAILURE: the change stays pending while the turn is open, got %+v", got)
	}
	letAt := time.Now()
	provider.let()
	if got := r.waitCmd(member, c.CommandID, 90*time.Second); got.State != "done" {
		t.Fatalf("NEXTMODEL_PRODUCT_FAILURE: the change ends done after the turn's end, got %+v", got)
	}
	r.waitIdle(member, 60*time.Second)
	// An app may send more than one request for the held turn (OpenCode adds a title
	// request); all of them begin before the release. A turn the change started would
	// send a request after it.
	var late []nmRequest
	for _, q := range provider.requests()[before:] {
		if time.UnixMilli(q.AtMs).After(letAt) {
			late = append(late, q)
		}
	}
	if len(late) != 0 {
		t.Errorf("NEXTMODEL_PRODUCT_FAILURE: the change started a turn of its own: requests after the release: %+v", late)
	}
	after := len(provider.requests())
	r.f.post(r.person, r.channel, member, "nextmodel plain", nil)
	r.f.waitFor(90*time.Second, func() bool { return len(provider.requests()) > after }, "the next message's inference request")
	if got := provider.requests()[after].Model; got != newModel {
		t.Errorf("NEXTMODEL_PRODUCT_FAILURE: the next message runs on %q, got %q", newModel, got)
	}
	r.waitIdle(member, 60*time.Second)
}

// Fixture proof, Codex: a change while the turn is held applies at its end.
func TestNextmodelAppCodexHeldTurn(t *testing.T) {
	r, provider := nmCodexRoom(t)
	m := r.createCodex("nm-codex", "auto")
	model, effort := r.cheapModel()
	next, nextEffort := r.otherPair("codex-app-server", model, effort)
	for _, mm := range r.adapters()["codex-app-server"].Models {
		if mm.Model != model && len(mm.Efforts) > 0 {
			next, nextEffort = mm.Model, mm.Efforts[0]
			break
		}
	}
	nmHeldJourney(t, r, provider, m, next, nextEffort, model, next)
}

// Fixture proof, OpenCode.
func TestNextmodelAppOpenCodeHeldTurn(t *testing.T) {
	r, provider := nmOpenCodeRoom(t)
	m := r.create("nm-oc")
	current, _ := r.pair(m)
	next := r.other(current)
	upstream := func(model string) string {
		if strings.HasSuffix(model, "/fixture2") {
			return nmOCModelB
		}
		return nmOCModelA
	}
	nmHeldJourney(t, r.codexRoom, provider, m, next, r.effort(next), upstream(current), upstream(next))
}

// nmControl (passes on the base) proves the fixture on a real app: a held turn makes
// the worker busy and ends on release; an idle change applies; the next request
// names the new model.
func nmControl(t *testing.T, r *codexRoom, provider *nmProvider, member, next string, nextEffort any, oldModel, newModel string) {
	t.Helper()
	nmQuickMail(t, r)
	provider.arm("nextmodel hold")
	r.f.post(r.person, r.channel, member, "nextmodel hold", nil)
	provider.waitEntered(t)
	r.waitSub(member, "running", "busy", 60*time.Second)
	provider.let()
	r.waitIdle(member, 60*time.Second)
	c := r.run(member, "change_model", map[string]any{"model": next, "effort": nextEffort}, 90*time.Second)
	if c.State != "done" {
		t.Fatalf("fixture control: an idle change ends done: %+v", c)
	}
	after := len(provider.requests())
	r.f.post(r.person, r.channel, member, "nextmodel plain", nil)
	r.f.waitFor(90*time.Second, func() bool { return len(provider.requests()) > after }, "the next message's inference request")
	if got := provider.requests()[after].Model; got != newModel {
		t.Errorf("fixture control: the next request names %q, got %q (old %q)", newModel, got, oldModel)
	}
}

func TestNextmodelAppCodexControl(t *testing.T) {
	r, provider := nmCodexRoom(t)
	m := r.createCodex("nm-codex-ctl", "auto")
	model, effort := r.cheapModel()
	next, nextEffort := r.otherPair("codex-app-server", model, effort)
	for _, mm := range r.adapters()["codex-app-server"].Models {
		if mm.Model != model && len(mm.Efforts) > 0 {
			next, nextEffort = mm.Model, mm.Efforts[0]
			break
		}
	}
	nmControl(t, r, provider, m, next, nextEffort, model, next)
}

func TestNextmodelAppOpenCodeControl(t *testing.T) {
	r, provider := nmOpenCodeRoom(t)
	m := r.create("nm-oc-ctl")
	current, _ := r.pair(m)
	next := r.other(current)
	nmControl(t, r.codexRoom, provider, m, next, r.effort(next), nmOCModelA, nmOCModelB)
}
