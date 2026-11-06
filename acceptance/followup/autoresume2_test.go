//go:build acceptance && p62a

package followup

// AUTORESUME2 (AT-292, implementation/2026-11-06-autoresume2-codex-opencode-limits-
// contract-claude.md §Acceptance A-1 to A-5; A-6 and A-7 are the developer's units).
// The real core and session-manager host with the real Codex app-server and the
// real OpenCode server; only inference and the two account reads are stand-ins:
//   - a loopback provider (a2Provider) answers the Responses API (Codex) and the
//     Messages API (OpenCode) and, while told to, refuses with the bodies F-LIMIT2
//     recorded: Codex's usage_limit_reached 429, OpenCode's free-limit 429 and a
//     429 with retry-after: 2; with Codex's x-codex-* headers on a free answer it
//     makes the app push account/rateLimits/updated;
//   - fake-codex-gate answers account/rateLimits/read from rate-limits-read.json
//     (or fails it: rate-limits-read-fail); fake-opencode-gate answers
//     GET /api/experimental/usage/limits from usage-limits.json (or fails it).
// No real model is called and no real account is read.
//
// Run: go test -tags 'acceptance p62a' -count=1 -timeout 40m -v -run '^TestAutoresume2' ./acceptance/followup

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

const (
	a2Note   = "Your usage limit has reset. Carry on with the work you were doing when it stopped."
	a2Reason = "Codex reached its usage limit."
)

// ---- the provider ------------------------------------------------------------

type a2Request struct {
	At      time.Time
	Path    string
	Body    string
	Refused bool
}

type a2Provider struct {
	*httptest.Server
	mu     sync.Mutex
	reqs   []a2Request
	kind   string // "", "codex", "free", "ratelimit"
	until  time.Time
	marker string            // refuse only a request carrying it ("" for every request)
	push   map[string]string // response headers on a free Responses answer
}

func newA2Provider(t *testing.T) *a2Provider {
	t.Helper()
	p := &a2Provider{}
	p.Server = httptest.NewServer(http.HandlerFunc(p.serve))
	t.Cleanup(p.Close)
	return p
}

func (p *a2Provider) refuse(kind string, until time.Time, marker string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.kind, p.until, p.marker = kind, until, marker
}

func (p *a2Provider) requests() []a2Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]a2Request(nil), p.reqs...)
}

func (p *a2Provider) setPush(h map[string]string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.push = h
}

const a2FreeBody = `{"type":"error","error":{"type":"FreeUsageLimitError","message":"Free usage limit reached. Free models work in OpenCode (https://opencode.ai); subscribe to OpenCode Go to keep going: https://opencode.ai/go"}}`

func (p *a2Provider) serve(w http.ResponseWriter, r *http.Request) {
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
	kind, until, marker, push := p.kind, p.until, p.marker, p.push
	refused := kind != "" && time.Now().Before(until) && (marker == "" || strings.Contains(string(raw), marker))
	p.reqs = append(p.reqs, a2Request{At: time.Now(), Path: r.URL.Path, Body: string(raw), Refused: refused})
	p.mu.Unlock()
	if refused {
		w.Header().Set("Content-Type", "application/json")
		switch kind {
		case "codex":
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = fmt.Fprintf(w, `{"error":{"type":"usage_limit_reached","message":"F-LIMIT2 synthetic usage refusal","plan_type":"pro","resets_at":%d,"limit_window_minutes":300}}`, until.Unix())
		case "free":
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, a2FreeBody)
		case "quota":
			w.WriteHeader(http.StatusPaymentRequired)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"billing_error","message":"F-LIMIT2 synthetic quota refusal"}}`)
		default:
			w.Header().Set("retry-after", "2")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"rate_limit_error","message":"F-LIMIT2 synthetic rate limit"}}`)
		}
		return
	}
	if responses {
		for k, v := range push {
			w.Header().Set(k, v)
		}
	}
	w.Header().Set("Content-Type", "text/event-stream")
	if responses {
		for _, event := range []string{
			`{"type":"response.created","response":{"id":"resp_a2","object":"response","status":"in_progress","output":[]}}`,
			`{"type":"response.output_item.added","output_index":0,"item":{"id":"msg_a2","type":"message","status":"in_progress","role":"assistant","content":[]}}`,
			`{"type":"response.content_part.added","item_id":"msg_a2","output_index":0,"content_index":0,"part":{"type":"output_text","text":"","annotations":[]}}`,
			`{"type":"response.output_text.delta","item_id":"msg_a2","output_index":0,"content_index":0,"delta":"OK"}`,
			`{"type":"response.output_item.done","output_index":0,"item":{"id":"msg_a2","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"OK","annotations":[]}]}}`,
			`{"type":"response.completed","response":{"id":"resp_a2","object":"response","status":"completed","output":[{"id":"msg_a2","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"OK","annotations":[]}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
		} {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", event)
		}
		return
	}
	for _, ev := range []struct{ kind, data string }{
		{"message_start", `{"type":"message_start","message":{"id":"msg_a2","type":"message","role":"assistant","model":"` + req.Model + `","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":1,"output_tokens":1}}}`},
		{"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`},
		{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"OK"}}`},
		{"content_block_stop", `{"type":"content_block_stop","index":0}`},
		{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":1}}`},
		{"message_stop", `{"type":"message_stop"}`},
	} {
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.kind, ev.data)
	}
}

// ---- the rooms ---------------------------------------------------------------

// a2CodexRoom is a Codex room whose app talks only to the provider; the host's
// limit retry interval is retryMs (the setting's minimum is 60000), when above zero.
func a2CodexRoom(t *testing.T, retryMs int) (*p62Room, *a2Provider) {
	t.Helper()
	provider := newA2Provider(t)
	p62RoomHook = func(f *fixture, r *p62Room, section, templates map[string]any) {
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
		for path, body := range map[string][]byte{shim: []byte(script), filepath.Join(r.wrapper, "real-codex"): []byte(shim), filepath.Join(r.wrapper, "gate-on"): []byte("1"), filepath.Join(r.wrapper, "no-withhold"): []byte("1")} {
			mode := os.FileMode(0600)
			if path == shim {
				mode = 0700
			}
			if err = os.WriteFile(path, body, mode); err != nil {
				t.Fatal(err)
			}
		}
		if retryMs > 0 {
			section["limit_retry_interval_ms"] = retryMs
		}
	}
	defer func() { p62RoomHook = nil }()
	r := newP62Room(t)
	a2QuickMail(t, r)
	a2Beat(t, r)
	return r, provider
}

const (
	a2OCModelA = "claude-a2-a"
	a2OCModelB = "claude-a2-b"
)

// a2OpenCodeRoom is an OpenCode room whose app talks only to the provider.
func a2OpenCodeRoom(t *testing.T, retryMs int) (*hostfixOC, *a2Provider) {
	t.Helper()
	real, err := exec.LookPath("opencode")
	if err != nil {
		t.Fatalf("fixture precondition: opencode installed: %v", err)
	}
	provider := newA2Provider(t)
	model := func(name, id string) map[string]any {
		return map[string]any{"modelID": id, "name": name,
			"limit":        map[string]int{"context": 200000, "output": 1000},
			"capabilities": map[string]any{"tools": true, "input": []string{"text"}, "output": []string{"text"}}}
	}
	cfg, _ := json.Marshal(map[string]any{"providers": map[string]any{"owned-fixture": map[string]any{
		"name": "Owned loopback fixture", "package": "@ai-sdk/anthropic",
		"settings": map[string]any{"baseURL": provider.URL + "/v1", "apiKey": "owned-fake-only"},
		"models":   map[string]any{"fixture": model("Owned fixture", a2OCModelA), "fixture2": model("Owned fixture two", a2OCModelB)},
	}}})
	var wrapper string
	p62RoomHook = func(f *fixture, room *p62Room, section, templates map[string]any) {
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
		if retryMs > 0 {
			section["limit_retry_interval_ms"] = retryMs
		}
	}
	defer func() { p62RoomHook = nil }()
	base := newP62Room(t)
	a2QuickMail(t, base)
	a2Beat(t, base)
	return &hostfixOC{p62Room: base, wrapper: wrapper}, provider
}

// a2Beat renews the owner's and the sender's sessions (90 s lease) while a long wait runs.
func a2Beat(t *testing.T, r *p62Room) {
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-done:
				return
			case <-time.After(20 * time.Second):
				_ = r.f.heartbeat(r.owner)
				_ = r.f.heartbeat(r.person)
			}
		}
	}()
	t.Cleanup(func() { close(done); <-stopped })
}

// a2QuickMail sets the normal mail delay short, as the other real-app cases do.
func a2QuickMail(t *testing.T, r *p62Room) {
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

// ---- reading the worker ------------------------------------------------------

type a2Window struct {
	BucketID      string  `json:"bucket_id"`
	BucketLabel   *string `json:"bucket_label"`
	Slot          string  `json:"slot"`
	Kind          string  `json:"kind"`
	WindowMinutes int     `json:"window_minutes"`
	UsedPercent   float64 `json:"used_percent"`
	ResetsAt      *string `json:"resets_at"`
	Source        string  `json:"source"`
}

type a2Worker struct {
	State     string     `json:"state"`
	SubState  *string    `json:"sub_state"`
	Reason    *string    `json:"reason"`
	ResumesAt *string    `json:"resumes_at"`
	Limits    []a2Window `json:"limits"`
}

func (w a2Worker) resumes() time.Time {
	if w.ResumesAt == nil {
		return time.Time{}
	}
	at, _ := time.Parse(time.RFC3339Nano, *w.ResumesAt)
	return at
}

func (r *p62Room) a2Worker(member string) a2Worker {
	r.f.t.Helper()
	var doc struct {
		Worker *a2Worker `json:"worker"`
	}
	r.f.do(http.MethodGet, "/v1/members/"+member, r.owner, nil).decode(r.f.t, &doc)
	if doc.Worker == nil {
		return a2Worker{}
	}
	return *doc.Worker
}

func (r *p62Room) a2Mail(member, text string) string {
	r.f.t.Helper()
	return r.f.post(r.person, r.channel, member, text, nil).ID
}

// a2Watch records every state the worker shows until stop is called.
func (r *p62Room) a2Watch(member string) (stop func() []string) {
	var mu sync.Mutex
	var seen []string
	done, finished := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(finished)
		for {
			var doc struct {
				Worker *a2Worker `json:"worker"`
			}
			res := r.f.do(http.MethodGet, "/v1/members/"+member, r.owner, nil)
			if res.Status == http.StatusOK && json.Unmarshal(res.Body, &doc) == nil && doc.Worker != nil {
				key := doc.Worker.State
				if doc.Worker.SubState != nil {
					key += "/" + *doc.Worker.SubState
				}
				mu.Lock()
				if len(seen) == 0 || seen[len(seen)-1] != key {
					seen = append(seen, key)
				}
				mu.Unlock()
			}
			select {
			case <-done:
				return
			case <-time.After(150 * time.Millisecond):
			}
		}
	}()
	var once sync.Once
	halt := func() { once.Do(func() { close(done); <-finished }) }
	r.f.t.Cleanup(halt)
	return func() []string {
		halt()
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}

// a2Notifications are the server notifications of a method the Codex gate recorded.
func (r *p62Room) a2Notifications(method string) []string {
	var out []string
	for _, rec := range gateRecords(r.wrapper) {
		if rec.str("event") == "server_notification" && rec.str("method") == method {
			out = append(out, rec.str("frame"))
		}
	}
	return out
}

// a2WaitLimited waits for the limited state and returns the record and the time it was first seen.
func (r *p62Room) a2WaitLimited(member string, within time.Duration) (a2Worker, time.Time) {
	r.f.t.Helper()
	var w a2Worker
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		w = r.a2Worker(member)
		if w.State == "limited" {
			return w, time.Now()
		}
		time.Sleep(100 * time.Millisecond)
	}
	sub, reason := "-", "-"
	if w.SubState != nil {
		sub = *w.SubState
	}
	if w.Reason != nil {
		reason = *w.Reason
	}
	r.f.t.Fatalf("AUTORESUME2_PRODUCT_FAILURE: the room does not show the worker limited within %s of the refusal; it shows %s · %s (reason %s)", within, w.State, sub, reason)
	return w, time.Time{}
}

func (r *p62Room) a2Write(dir, name string, v any) {
	r.f.t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		r.f.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), raw, 0o600); err != nil {
		r.f.t.Fatal(err)
	}
}

// a2CodexRead is the answer of account/rateLimits/read with one primary window.
func a2CodexRead(usedPercent int, resetsAt int64) map[string]any {
	limit := map[string]any{"limitId": "codex", "limitName": nil, "normalModelSlug": nil,
		"primary":   map[string]any{"usedPercent": usedPercent, "windowDurationMins": 300, "resetsAt": resetsAt},
		"secondary": nil, "credits": nil, "individualLimit": nil, "spendControlReached": false, "planType": "prolite", "rateLimitReachedType": nil}
	return map[string]any{"ordinaryUsageAllowed": usedPercent < 100, "rateLimits": limit, "rateLimitsByLimitId": map[string]any{"codex": limit}}
}

func (p *a2Provider) after(t time.Time) []a2Request {
	var out []a2Request
	for _, q := range p.requests() {
		if !q.At.Before(t) {
			out = append(out, q)
		}
	}
	return out
}

// firstRefused is the time of the first refused request.
func (p *a2Provider) firstRefused() time.Time {
	for _, q := range p.requests() {
		if q.Refused {
			return q.At
		}
	}
	return time.Time{}
}

func (p *a2Provider) lastRefused() time.Time {
	var at time.Time
	for _, q := range p.requests() {
		if q.Refused {
			at = q.At
		}
	}
	return at
}

// a2CheckNoteAndMail checks the turns from the reset on: the note first, then the mails
// in one batch after it, each taken once, and nothing else (AUTORESUME L-3, L-4).
func a2CheckNoteAndMail(t *testing.T, p *a2Provider, reset time.Time, marks ...string) {
	t.Helper()
	post := p.after(reset.Add(-500 * time.Millisecond))
	if len(post) != 2 {
		t.Errorf("AUTORESUME2_PRODUCT_FAILURE: %d turns reached the app from the reset on, want 2 (the note, then the three mails in one batch)", len(post))
		return
	}
	if !strings.Contains(post[0].Body, a2Note) {
		t.Errorf("AUTORESUME2_PRODUCT_FAILURE: the first turn after the reset does not carry the note %q", a2Note)
		return
	}
	for _, mk := range marks {
		if strings.Contains(post[0].Body, mk) {
			t.Errorf("AUTORESUME2_PRODUCT_FAILURE: the mail %s is in the note's turn, want it in the batch after", mk)
		}
	}
	body := post[1].Body
	note := strings.LastIndex(body, a2Note)
	for _, mk := range marks {
		i := strings.LastIndex(body, mk)
		if i < 0 {
			t.Errorf("AUTORESUME2_PRODUCT_FAILURE: the mail %s is not in the batch after the note", mk)
		} else if i < note {
			t.Errorf("AUTORESUME2_PRODUCT_FAILURE: the mail %s comes before the note", mk)
		}
		if n := strings.Count(body, mk); n != 1 {
			t.Errorf("AUTORESUME2_PRODUCT_FAILURE: the mail %s appears %d times, want once", mk, n)
		}
	}
	if n := strings.Count(body, a2Note); n != 1 {
		t.Errorf("AUTORESUME2_PRODUCT_FAILURE: the note appears %d times in the batch's turn, want once (taken once)", n)
	}
}

// A-1 (X-1, X-2; journey, Codex): a turn is refused (usageLimitExceeded), the
// account read reporting a window at 100% that resets in 90 s; three mails during
// the wait; the app is free from the reset on.
func TestAutoresume2A1CodexLimitWaitAndResume(t *testing.T) {
	r, provider := a2CodexRoom(t, 0)
	m := r.createCodex("a2-a1", "auto")
	reset := time.Now().Add(100 * time.Second).Truncate(time.Second)
	r.a2Write(r.wrapper, "rate-limits-read.json", a2CodexRead(100, reset.Unix()))
	provider.refuse("codex", reset, "")
	stop := r.a2Watch(m)
	r.a2Mail(m, "a2-a1 the trigger mail")
	r.f.waitFor(60*time.Second, func() bool { return !provider.firstRefused().IsZero() }, "the app refusing the trigger turn")
	refused := provider.firstRefused()
	r.f.waitFor(20*time.Second, func() bool {
		for _, f := range r.a2Notifications("turn/completed") {
			if strings.Contains(f, "usageLimitExceeded") {
				return true
			}
		}
		return false
	}, "fixture precondition: the app reporting the refused turn as usageLimitExceeded")
	w, shownAt := r.a2WaitLimited(m, 30*time.Second)
	if d := shownAt.Sub(refused); d > 1250*time.Millisecond {
		t.Errorf("AUTORESUME2_PRODUCT_FAILURE: the room showed the worker limited %s after the app refused the turn, want within 1 s", d)
	}
	if w.SubState != nil || w.ResumesAt == nil || w.Reason == nil || *w.Reason != a2Reason {
		t.Errorf("AUTORESUME2_PRODUCT_FAILURE: limited worker record: %+v (reason %v), want sub_state null, resumes_at set, reason %q", w, w.Reason, a2Reason)
	}
	if d := w.resumes().Sub(reset); d < -time.Second || d > time.Second {
		t.Errorf("AUTORESUME2_PRODUCT_FAILURE: resumes_at %v is %s from the account read's reset %v, want within 1 s", w.ResumesAt, d, reset)
	}
	during := len(provider.requests())
	for i := 1; i <= 3; i++ {
		_ = r.a2Mail(m, fmt.Sprintf("a2-a1 (MAIL%d) held while limited", i))
	}
	time.Sleep(20 * time.Second) // well past the 5 s mail delay
	if n := len(provider.requests()); n != during {
		t.Errorf("AUTORESUME2_PRODUCT_FAILURE: %d inference requests during the wait, want none", n-during)
	}
	if got := r.a2Worker(m); got.State != "limited" {
		t.Errorf("AUTORESUME2_PRODUCT_FAILURE: the worker is %q during the wait, want limited", got.State)
	}
	r.f.waitFor(time.Until(reset)+60*time.Second, func() bool { return len(provider.after(reset.Add(-500*time.Millisecond))) > 0 }, "the note and the mails reaching the app after the reset")
	r.waitIdle(m, 60*time.Second)
	time.Sleep(3 * time.Second)
	a2CheckNoteAndMail(t, provider, reset, "(MAIL1)", "(MAIL2)", "(MAIL3)")
	for _, s := range stop() {
		if s == "needs_you" {
			t.Errorf("AUTORESUME2_PRODUCT_FAILURE: the worker showed needs_you")
		}
	}
}

// A-2 (X-2; failure): the account read fails. resumes_at = refusal + the retry interval
// (60 s, the setting's minimum); the host trace carries a note about the failed read.
func TestAutoresume2A2CodexReadFails(t *testing.T) {
	r, provider := a2CodexRoom(t, 60000)
	m := r.createCodex("a2-a2", "auto")
	touch(t, r.wrapper, "rate-limits-read-fail")
	provider.refuse("codex", time.Now().Add(50*time.Second), "")
	r.a2Mail(m, "a2-a2 the trigger mail")
	r.f.waitFor(60*time.Second, func() bool { return !provider.firstRefused().IsZero() }, "the app refusing the trigger turn")
	refused := provider.firstRefused()
	w, _ := r.a2WaitLimited(m, 30*time.Second)
	if d := w.resumes().Sub(refused) - 60*time.Second; d < -3*time.Second || d > 3*time.Second {
		t.Errorf("AUTORESUME2_PRODUCT_FAILURE: resumes_at %v is %s from the refusal plus 60 s, want within 3 s", w.ResumesAt, d)
	}
	trace := filepath.Join(r.f.teamup(), "logs", "plugins", "teamup.session-manager.trace")
	var notes, limitedTurns []string
	if raw, err := os.ReadFile(trace); err == nil {
		for _, l := range strings.Split(string(raw), "\n") {
			switch {
			case strings.Contains(l, " "+m+" turn_note "):
				notes = append(notes, l)
			case strings.Contains(l, " "+m+" limited_turn "):
				limitedTurns = append(limitedTurns, l)
			}
		}
	}
	// The oracle is identity (Alice): a turn_note line for this worker and this turn's
	// request ID, mentioning the read. The turn's request ID is the one on its limited_turn lines.
	found := false
	for _, l := range notes {
		_, doc, _ := strings.Cut(l, " turn_note ")
		var n struct {
			Request string `json:"request_id"`
			Note    string `json:"note"`
		}
		if json.Unmarshal([]byte(doc), &n) != nil || n.Request == "" || !strings.Contains(strings.ToLower(n.Note), "read") {
			continue
		}
		for _, lt := range limitedTurns {
			found = found || strings.Contains(lt, `"request_id":"`+n.Request+`"`)
		}
	}
	if !found {
		t.Errorf("AUTORESUME2_PRODUCT_FAILURE: the host trace carries no turn_note for %s and this turn's request ID that mentions the failed read: notes %v, limited turns %d", m, notes, len(limitedTurns))
	}
}

// A-3 (X-4; seam): a free turn whose answer carries the x-codex-* headers makes the app
// push both windows; the card's limits show them; a later free turn without headers
// (the app pushes both windows null) changes nothing.
func TestAutoresume2A3CodexPushedWindows(t *testing.T) {
	r, provider := a2CodexRoom(t, 0)
	m := r.createCodex("a2-a3", "auto")
	resetFive, resetWeek := time.Now().Add(3*time.Hour).Unix(), time.Now().Add(100*time.Hour).Unix()
	provider.setPush(map[string]string{
		"x-codex-primary-used-percent": "42.0", "x-codex-primary-window-minutes": "300", "x-codex-primary-reset-at": fmt.Sprint(resetFive),
		"x-codex-secondary-used-percent": "24.0", "x-codex-secondary-window-minutes": "10080", "x-codex-secondary-reset-at": fmt.Sprint(resetWeek),
	})
	before := len(provider.requests())
	r.a2Mail(m, "a2-a3 a free turn with the windows")
	r.f.waitFor(60*time.Second, func() bool { return len(provider.requests()) > before }, "the free turn")
	r.f.waitFor(30*time.Second, func() bool {
		for _, f := range r.a2Notifications("account/rateLimits/updated") {
			if strings.Contains(f, `"usedPercent":42`) && strings.Contains(f, `"usedPercent":24`) {
				return true
			}
		}
		return false
	}, "fixture precondition: the app pushing both windows (account/rateLimits/updated)")
	var w a2Worker
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) && len(w.Limits) != 2 {
		time.Sleep(200 * time.Millisecond)
		w = r.a2Worker(m)
	}
	if len(w.Limits) != 2 {
		t.Fatalf("AUTORESUME2_PRODUCT_FAILURE: the card's limits show %d windows within 30 s of the app's push, want 2: %+v", len(w.Limits), w.Limits)
	}
	want := map[string]struct {
		kind    string
		minutes int
		used    float64
		reset   int64
	}{"primary": {"five_hour", 300, 42, resetFive}, "secondary": {"weekly", 10080, 24, resetWeek}}
	for _, l := range w.Limits {
		exp, ok := want[l.Slot]
		if !ok || l.Kind != exp.kind || l.WindowMinutes != exp.minutes || l.UsedPercent != exp.used || l.BucketID != "codex" || l.Source != "codex.app_server" {
			t.Errorf("AUTORESUME2_PRODUCT_FAILURE: window %+v, want slot %s %+v with bucket codex and source codex.app_server", l, l.Slot, exp)
			continue
		}
		if l.ResetsAt == nil {
			t.Errorf("AUTORESUME2_PRODUCT_FAILURE: window %s has no resets_at", l.Slot)
		} else if at, _ := time.Parse(time.RFC3339Nano, *l.ResetsAt); at.Unix() != exp.reset {
			t.Errorf("AUTORESUME2_PRODUCT_FAILURE: window %s resets_at %s, want epoch %d", l.Slot, *l.ResetsAt, exp.reset)
		}
	}
	r.waitIdle(m, 60*time.Second)
	provider.setPush(nil)
	before = len(provider.requests())
	r.a2Mail(m, "a2-a3 a free turn with no windows")
	r.f.waitFor(60*time.Second, func() bool { return len(provider.requests()) > before }, "the second free turn")
	r.waitIdle(m, 60*time.Second)
	time.Sleep(3 * time.Second)
	after := r.a2Worker(m)
	if len(after.Limits) != len(w.Limits) {
		t.Fatalf("AUTORESUME2_PRODUCT_FAILURE: the null push changed the card's limits: %+v then %+v", w.Limits, after.Limits)
	}
	for i := range w.Limits {
		if w.Limits[i].UsedPercent != after.Limits[i].UsedPercent || w.Limits[i].Slot != after.Limits[i].Slot {
			t.Errorf("AUTORESUME2_PRODUCT_FAILURE: the null push changed window %d: %+v then %+v", i, w.Limits[i], after.Limits[i])
		}
	}
}

// A-4 (O-1, O-2; journey, failure): OpenCode refusals of each type.
func a2OpenCodeRefusal(t *testing.T, kind string) {
	// The retry interval is 60 s (the setting's minimum) only where the case is about it:
	// L-1 caps a later reset at the interval, so the quota meter (90 s) needs the default.
	retryMs := 0
	if kind == "free-limit" {
		retryMs = 60000
	}
	r, provider := a2OpenCodeRoom(t, retryMs)
	m := r.create("a2-a4-" + kind)
	var resetMeter time.Time
	wantReset := func(refused time.Time) time.Time { return refused.Add(60 * time.Second) } // the retry interval
	switch kind {
	case "quota":
		resetMeter = time.Now().Add(90 * time.Second).Truncate(time.Second)
		r.a2Write(r.wrapper, "usage-limits.json", map[string]any{"location": map[string]any{"directory": r.work}, "data": map[string]any{
			"workspace": map[string]any{"id": "wrk_a2", "name": "Default", "usageURL": "https://opencode.ai/console/wrk_a2/activity/overview"},
			"go": map[string]any{
				"rolling": map[string]any{"percent": 0, "limited": false, "resetsAt": resetMeter.Add(-time.Hour).UnixMilli()},
				"weekly":  map[string]any{"percent": 100, "limited": true, "resetsAt": resetMeter.UnixMilli()},
				"monthly": map[string]any{"percent": 65, "limited": false, "resetsAt": resetMeter.Add(100 * time.Hour).UnixMilli()}},
			"budgets": []any{}}})
		wantReset = func(time.Time) time.Time { return resetMeter }
	case "rate-limit":
		wantReset = func(refused time.Time) time.Time { return refused.Add(2 * time.Second) }
	}
	providerKind := map[string]string{"free-limit": "free", "quota": "quota", "rate-limit": "ratelimit"}[kind]
	refuseUntil := time.Now().Add(45 * time.Second) // free again before the 60 s retry
	if kind == "quota" {
		refuseUntil = resetMeter
	}
	if kind == "rate-limit" {
		refuseUntil = time.Now().Add(15 * time.Minute) // OpenCode retries ten times first; freed below
	}
	provider.refuse(providerKind, refuseUntil, "")
	stop := r.a2Watch(m)
	r.a2Mail(m, "a2-a4 the trigger mail")
	r.f.waitFor(60*time.Second, func() bool { return !provider.firstRefused().IsZero() }, "the app refusing the trigger turn")
	// The refusal must reach the adapter as session.execution.failed with the type the
	// case is named for (Alice: if 2.2.5 reports another type, the frame goes to her).
	var failed struct {
		Created int64 `json:"created"`
		Data    struct {
			Error struct {
				Type         string `json:"type"`
				RetryAfterMs int64  `json:"retryAfterMs"`
			} `json:"error"`
		} `json:"data"`
	}
	var frame string
	r.f.waitFor(4*time.Minute, func() bool {
		for _, rec := range gateRecords(r.wrapper) {
			if rec.str("event") == "sse_frame" && strings.Contains(rec.str("frame"), `"type":"session.execution.failed"`) {
				frame = rec.str("frame")
				return json.Unmarshal([]byte(frame), &failed) == nil
			}
		}
		return false
	}, "fixture precondition: OpenCode reporting session.execution.failed")
	if failed.Data.Error.Type != "provider."+kind {
		t.Fatalf("fixture precondition: OpenCode 2.2.5 reports error.type %q for the %s refusal, want provider.%s; verbatim frame for Alice: %s", failed.Data.Error.Type, kind, kind, frame)
	}
	failedAt := time.UnixMilli(failed.Created)
	if kind == "rate-limit" {
		provider.refuse("", time.Time{}, "") // free from now on
		wantReset = func(time.Time) time.Time {
			return failedAt.Add(time.Duration(failed.Data.Error.RetryAfterMs) * time.Millisecond)
		}
	}
	w, _ := r.a2WaitLimited(m, 30*time.Second)
	refused := provider.lastRefused()
	if w.State != "limited" || w.ResumesAt == nil {
		t.Fatalf("AUTORESUME2_PRODUCT_FAILURE: OpenCode %s: worker record %+v, want limited with resumes_at", kind, w)
	}
	tolerance := 3 * time.Second
	if kind == "rate-limit" {
		tolerance = time.Second // zero would land at the 60 s interval (Alice)
	}
	if d := w.resumes().Sub(wantReset(refused)); d < -tolerance || d > tolerance {
		t.Errorf("AUTORESUME2_PRODUCT_FAILURE: OpenCode %s: resumes_at %v is %s from the expected %v, want within %s", kind, w.ResumesAt, d, wantReset(refused), tolerance)
	}
	seen := stop()
	for _, s := range seen {
		if s == "needs_you" {
			t.Errorf("AUTORESUME2_PRODUCT_FAILURE: OpenCode %s: the worker showed needs_you: %v", kind, seen)
		}
	}
	mark := fmt.Sprintf("(A4MAIL-%s)", kind)
	r.a2Mail(m, "a2-a4 "+mark+" held while limited")
	resumeAt := w.resumes()
	r.f.waitFor(time.Until(resumeAt)+90*time.Second, func() bool {
		for _, q := range provider.after(resumeAt.Add(-time.Second)) {
			if !q.Refused && strings.Contains(q.Body, a2Note) {
				return true
			}
		}
		return false
	}, "the note reaching the app after the reset")
	// The mail follows the note in the same turn or the next one (the worker may show idle between).
	r.f.waitFor(90*time.Second, func() bool {
		for _, q := range provider.after(resumeAt.Add(-time.Second)) {
			if !q.Refused && strings.Contains(q.Body, mark) {
				return true
			}
		}
		return false
	}, "the held mail reaching the app after the note")
	r.waitIdle(m, 90*time.Second)
	// The note first; the held mail follows it, in that turn or a later one.
	var noteAt, mailAt = -1, -1
	for i, q := range provider.after(resumeAt.Add(-time.Second)) {
		if q.Refused {
			continue
		}
		if noteAt < 0 && strings.Contains(q.Body, a2Note) {
			noteAt = i
		}
		if mailAt < 0 && strings.Contains(q.Body, mark) {
			mailAt = i
			if strings.LastIndex(q.Body, mark) < strings.LastIndex(q.Body, a2Note) {
				t.Errorf("AUTORESUME2_PRODUCT_FAILURE: OpenCode %s: the held mail comes before the note", kind)
			}
		}
	}
	if noteAt < 0 || mailAt < noteAt {
		t.Errorf("AUTORESUME2_PRODUCT_FAILURE: OpenCode %s: the note and then the held mail reach the app: note at request %d, mail at %d", kind, noteAt, mailAt)
	}
}

func TestAutoresume2A4OpenCodeFreeLimit(t *testing.T) { a2OpenCodeRefusal(t, "free-limit") }
func TestAutoresume2A4OpenCodeQuota(t *testing.T)     { a2OpenCodeRefusal(t, "quota") }
func TestAutoresume2A4OpenCodeRateLimit(t *testing.T) { a2OpenCodeRefusal(t, "rate-limit") }

// A-5 (X-1; seam, L-7 for Codex): two managed Codex workers on one host; one is
// limited (reset an hour away); the account is free again and the other ends a free
// turn: the limited one's note lands within 1 s of that turn's end.
func TestAutoresume2A5CodexAccountFreeNote(t *testing.T) {
	r, provider := a2CodexRoom(t, 0)
	a := r.createCodex("a2-a5-limited", "auto")
	b := r.createCodex("a2-a5-free", "auto")
	reset := time.Now().Add(time.Hour).Truncate(time.Second)
	r.a2Write(r.wrapper, "rate-limits-read.json", a2CodexRead(100, reset.Unix()))
	provider.refuse("codex", reset, "a2-a5-limited-trigger")
	r.a2Mail(a, "a2-a5-limited-trigger")
	r.f.waitFor(60*time.Second, func() bool { return !provider.firstRefused().IsZero() }, "the app refusing the trigger turn")
	r.a2WaitLimited(a, 30*time.Second)
	provider.refuse("", time.Time{}, "") // the account is free
	before := len(provider.requests())
	r.a2Mail(b, "a2-a5-free-turn")
	r.f.waitFor(60*time.Second, func() bool { return len(provider.requests()) > before }, "the other worker's free turn")
	freeAt := time.Time{}
	r.f.waitFor(60*time.Second, func() bool {
		for _, q := range provider.requests()[before:] {
			if strings.Contains(q.Body, "a2-a5-free-turn") {
				freeAt = q.At
				return true
			}
		}
		return false
	}, "the free turn's inference request")
	var note a2Request
	r.f.waitFor(30*time.Second, func() bool {
		for _, q := range provider.requests()[before:] {
			if strings.Contains(q.Body, a2Note) && strings.Contains(q.Body, "a2-a5-limited-trigger") {
				note = q
				return true
			}
		}
		return false
	}, "the limited worker's note reaching the app")
	// The free turn's answer is sent at once; its end follows within milliseconds.
	if d := note.At.Sub(freeAt); d > 1500*time.Millisecond {
		t.Errorf("AUTORESUME2_PRODUCT_FAILURE: the limited worker's note reached the app %s after the other worker's free turn began, want within 1 s of its end", d)
	}
	r.waitIdle(a, 60*time.Second)
}
