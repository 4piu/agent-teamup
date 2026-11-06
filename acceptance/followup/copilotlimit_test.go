//go:build acceptance && p62a

package followup

// COPILOTLIMIT (AT-293, implementation/2026-11-06-copilotlimit-copilot-usage-limit-
// contract-claude.md §Acceptance A-1 to A-3; A-4 is the developer's unit).
// The real core and session-manager host with the real Copilot CLI (the owner's
// installed copilot, through the recording wrapper) on F-LIMIT3's offline
// custom-provider route: COPILOT_OFFLINE=true and COPILOT_PROVIDER_BASE_URL at a
// loopback fake that speaks the OpenAI chat-completions API and, while told to,
// refuses with the bodies F-LIMIT3 recorded (HTTP 429 with retry-after: 1, HTTP
// 400). No real model is called and no account is read. The core hands a service
// plugin an allowlisted environment, so the route's variables are set by the
// wrapper's real.sh, not by the host. The host's retry interval is 60 s, the
// setting's minimum.
//
// Run: go test -tags 'acceptance p62a' -count=1 -timeout 30m -v -run '^TestCopilotlimit' ./acceptance/followup

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

const clNote = "Your usage limit has reset. Carry on with the work you were doing when it stopped."

// ---- the provider ------------------------------------------------------------

type clRequest struct {
	At      time.Time
	Body    string
	Refused bool
}

type clProvider struct {
	*httptest.Server
	mu     sync.Mutex
	reqs   []clRequest
	kind   string // "", "rate" (429, retry-after: 1), "invalid" (400)
	marker string // refuse only a request carrying it ("" for every request)
}

func newCLProvider(t *testing.T) *clProvider {
	t.Helper()
	p := &clProvider{}
	p.Server = httptest.NewServer(http.HandlerFunc(p.serve))
	t.Cleanup(p.Close)
	return p
}

func (p *clProvider) refuse(kind, marker string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.kind, p.marker = kind, marker
}

func (p *clProvider) requests() []clRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]clRequest(nil), p.reqs...)
}

func (p *clProvider) refusedCount() int {
	n := 0
	for _, q := range p.requests() {
		if q.Refused {
			n++
		}
	}
	return n
}

func (p *clProvider) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 16<<20))
	if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/chat/completions") {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{}`)
		return
	}
	var req struct {
		Stream bool `json:"stream"`
	}
	_ = json.Unmarshal(raw, &req)
	p.mu.Lock()
	kind, marker := p.kind, p.marker
	refused := kind != "" && (marker == "" || strings.Contains(string(raw), marker))
	p.reqs = append(p.reqs, clRequest{At: time.Now(), Body: string(raw), Refused: refused})
	p.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if refused {
		switch kind {
		case "invalid":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error": {"type": "invalid_request_error", "code": "invalid_request_error", "message": "F-LIMIT3 synthetic invalid request"}}`)
		default:
			w.Header().Set("retry-after", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error": {"type": "rate_limit_error", "code": "rate_limit_error", "message": "F-LIMIT3 synthetic rate refusal"}}`)
		}
		return
	}
	if !req.Stream {
		_, _ = io.WriteString(w, `{"id":"cl1","object":"chat.completion","created":1,"model":"gpt-4.1","choices":[{"index":0,"message":{"role":"assistant","content":"OK"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	for _, chunk := range []string{
		`{"id":"cl1","object":"chat.completion.chunk","created":1,"model":"gpt-4.1","choices":[{"index":0,"delta":{"role":"assistant","content":"OK"},"finish_reason":null}]}`,
		`{"id":"cl1","object":"chat.completion.chunk","created":1,"model":"gpt-4.1","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`,
		`[DONE]`,
	} {
		_, _ = fmt.Fprintf(w, "data: %s\n\n", chunk)
	}
}

// ---- the room ----------------------------------------------------------------

// clRetryRoom is the P6-2b room (the recording wrapper as the host's copilot_binary,
// the owner's HOME so the room reads the Copilot home the host itself reads) with
// limit_retry_interval_ms = 60000 in the host's section, and the offline route set
// in the wrapper's real.sh. The section is read when the host starts, so it is
// written through p62bSectionHook before the room's server is up.
func clRetryRoom(t *testing.T) (*p62bRoom, *clProvider) {
	t.Helper()
	provider := newCLProvider(t)
	p62bSectionHook = func(section map[string]any) { section["limit_retry_interval_ms"] = 60000 }
	defer func() { p62bSectionHook = nil }()
	r := newP62bRoom(t)
	script := fmt.Sprintf(`#!/bin/bash
export COPILOT_OFFLINE=true COPILOT_PROVIDER_BASE_URL=%s/v1 COPILOT_PROVIDER_TYPE=openai COPILOT_PROVIDER_WIRE_API=completions COPILOT_PROVIDER_TRANSPORT=http COPILOT_MODEL=gpt-4.1 COPILOT_PROVIDER_API_KEY=COPILOTLIMIT-fake-only
unset COPILOT_HOME
exec %s "$@"
`, provider.URL, r.copilot)
	if err := os.WriteFile(filepath.Join(r.wrapDir, "real.sh"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	a2Beat(t, r.p62Room)
	return r, provider
}

// ---- reading the turns ---------------------------------------------------------

// clPrompt is the one prompt of session whose text holds marker, once it has ended.
func (r *p62bRoom) clEnded(session, marker string) p62bPrompt {
	r.f.t.Helper()
	got := r.waitPrompt(session, marker, true, 120*time.Second)
	if len(got) != 1 {
		r.f.t.Fatalf("COPILOTLIMIT_SETUP_FAILURE: %d prompts hold %s, want 1", len(got), marker)
	}
	return got[0]
}

const clTrace = "plugins/teamup.session-manager.trace"

// clTraceLines are the session-manager trace lines of member whose record holds kind.
func (r *p62bRoom) clTraceLines(member, kind string) []string {
	return r.traceLines(clTrace, regexp.MustCompile(` `+regexp.QuoteMeta(member)+` `+regexp.QuoteMeta(kind)+` `))
}

// A-1 (G-1, G-2, G-3, G-5; journey): the fake refuses a turn with HTTP 429; the
// worker shows limited within 1 s of the turn's end, resumes_at = the turn's end +
// 60 s; three messages arrive during the wait and nothing lands; at resumes_at the
// note, then the three messages in one batch, each taken once; running · idle at the end.
func TestCopilotlimitA1RefusedTurnWaitsAndResumes(t *testing.T) {
	r, provider := clRetryRoom(t)
	m, id := r.createCP("cl-a1")
	stop := r.a2Watch(m)
	provider.refuse("rate", "")
	r.post(m, "(CL-A1-TRIGGER) the trigger message")
	trigger := r.clEnded(id, "(CL-A1-TRIGGER)")
	if provider.refusedCount() == 0 {
		t.Fatalf("COPILOTLIMIT_SETUP_FAILURE: the fake refused no request of the trigger turn")
	}
	w, shownAt := r.a2WaitLimited(m, 30*time.Second)
	if d := shownAt.Sub(trigger.Done); d > 1250*time.Millisecond {
		t.Errorf("COPILOTLIMIT_PRODUCT_FAILURE: the room showed the worker limited %s after the refused turn's end, want within 1 s", d)
	}
	if w.SubState != nil || w.ResumesAt == nil || w.Reason == nil || !strings.Contains(*w.Reason, "Copilot") || !strings.Contains(*w.Reason, "usage limit") {
		t.Errorf("COPILOTLIMIT_PRODUCT_FAILURE: limited worker record: %+v (reason %v), want sub_state null, resumes_at set, a reason naming Copilot's usage limit", w, w.Reason)
	}
	if d := w.resumes().Sub(trigger.Done) - 60*time.Second; d < -3*time.Second || d > 3*time.Second {
		t.Errorf("COPILOTLIMIT_PRODUCT_FAILURE: resumes_at %v is %s from the turn's end plus the 60 s retry interval, want within 3 s", w.ResumesAt, d)
	}
	if len(w.Limits) != 0 {
		t.Errorf("COPILOTLIMIT_PRODUCT_FAILURE: the card reports limits %+v, want none (Limits · not reported by Copilot)", w.Limits)
	}
	resumeAt := w.resumes()
	// The refused turn's log lines are in the host trace under its request ID.
	lines := r.clTraceLines(m, "limited_turn")
	if len(lines) == 0 {
		t.Errorf("COPILOTLIMIT_PRODUCT_FAILURE: the host trace carries no limited_turn lines for %s", m)
	}
	requests := map[string]bool{}
	var sawError, sawUser bool
	for _, l := range lines {
		_, doc, _ := strings.Cut(l, " limited_turn ")
		var rec struct {
			Request string `json:"request_id"`
			Frame   string `json:"frame"`
		}
		if json.Unmarshal([]byte(doc), &rec) != nil || rec.Request == "" {
			t.Errorf("COPILOTLIMIT_PRODUCT_FAILURE: a limited_turn line is not {request_id, frame}: %s", l)
			continue
		}
		requests[rec.Request] = true
		var frame struct {
			Type string `json:"type"`
			Data struct {
				ErrorType string `json:"errorType"`
			} `json:"data"`
		}
		if json.Unmarshal([]byte(rec.Frame), &frame) != nil {
			t.Errorf("COPILOTLIMIT_PRODUCT_FAILURE: a limited_turn frame is not a log line as written: %s", rec.Frame)
			continue
		}
		sawUser = sawUser || frame.Type == "user.message"
		sawError = sawError || (frame.Type == "session.error" && frame.Data.ErrorType == "rate_limit")
	}
	if len(requests) != 1 || !sawUser || !sawError {
		t.Errorf("COPILOTLIMIT_PRODUCT_FAILURE: the limited_turn lines name %d request IDs (want 1) and hold user.message=%v, session.error rate_limit=%v (want both)", len(requests), sawUser, sawError)
	}
	// Three messages during the wait; the fake answers normally from here on, so any
	// landing before resumes_at is the host's.
	provider.refuse("", "")
	during := len(provider.requests())
	prompts := len(r.prompts())
	for i := 1; i <= 3; i++ {
		r.post(m, fmt.Sprintf("(CL-A1-MAIL%d) held while limited", i))
	}
	time.Sleep(20 * time.Second) // well past the 5 s mail delay of a normal message
	if n := len(provider.requests()) - during; n != 0 || len(r.prompts()) != prompts {
		t.Errorf("COPILOTLIMIT_PRODUCT_FAILURE: %d inference requests and %d prompts during the wait, want none", n, len(r.prompts())-prompts)
	}
	if got := r.a2Worker(m); got.State != "limited" {
		t.Errorf("COPILOTLIMIT_PRODUCT_FAILURE: the worker is %q during the wait, want limited", got.State)
	}
	r.f.waitFor(time.Until(resumeAt)+90*time.Second, func() bool {
		for _, p := range r.prompts()[prompts:] {
			if strings.Contains(p.Text, "(CL-A1-MAIL3)") {
				return true
			}
		}
		return false
	}, "the note and the three messages reaching Copilot after resumes_at")
	r.waitIdle(m, 60*time.Second)
	time.Sleep(3 * time.Second)
	after := r.prompts()[prompts:]
	if len(after) != 2 {
		t.Fatalf("COPILOTLIMIT_PRODUCT_FAILURE: %d prompts reached Copilot from resumes_at on, want 2 (the note, then the three messages in one batch)", len(after))
	}
	if d := after[0].Sent.Sub(resumeAt); d < -2*time.Second || d > 5*time.Second {
		t.Errorf("COPILOTLIMIT_PRODUCT_FAILURE: the note was sent %s from resumes_at, want within a few seconds after", d)
	}
	if !strings.Contains(after[0].Text, clNote) {
		t.Errorf("COPILOTLIMIT_PRODUCT_FAILURE: the first prompt after resumes_at does not carry the note %q: %q", clNote, after[0].Text)
	}
	for i := 1; i <= 3; i++ {
		mk := fmt.Sprintf("(CL-A1-MAIL%d)", i)
		if strings.Contains(after[0].Text, mk) {
			t.Errorf("COPILOTLIMIT_PRODUCT_FAILURE: the message %s is in the note's prompt, want it in the batch after", mk)
		}
		if n := strings.Count(after[1].Text, mk); n != 1 {
			t.Errorf("COPILOTLIMIT_PRODUCT_FAILURE: the message %s appears %d times in the batch's prompt, want once", mk, n)
		}
	}
	if n := strings.Count(after[0].Text, clNote) + strings.Count(after[1].Text, clNote); n != 1 {
		t.Errorf("COPILOTLIMIT_PRODUCT_FAILURE: the note appears %d times after the reset, want once", n)
	}
	for _, s := range stop() {
		if s == "needs_you" {
			t.Errorf("COPILOTLIMIT_PRODUCT_FAILURE: the worker showed needs_you")
		}
	}
	if got := r.a2Worker(m); got.State != "running" || got.SubState == nil || *got.SubState != "idle" {
		t.Errorf("COPILOTLIMIT_PRODUCT_FAILURE: the worker ends %+v, want running · idle", got)
	}
}

// A-2 (G-2, G-4; failure): the fake answers HTTP 400. The worker stays running (idle
// after the turn), never limited; the next message lands at once; the host trace
// carries "Copilot reported an error: query · HTTP 400".
func TestCopilotlimitA2OtherErrorIsNotALimit(t *testing.T) {
	r, provider := clRetryRoom(t)
	m, id := r.createCP("cl-a2")
	stop := r.a2Watch(m)
	provider.refuse("invalid", "")
	r.post(m, "(CL-A2-TRIGGER) the trigger message")
	r.clEnded(id, "(CL-A2-TRIGGER)")
	if provider.refusedCount() == 0 {
		t.Fatalf("COPILOTLIMIT_SETUP_FAILURE: the fake refused no request of the trigger turn")
	}
	r.waitIdle(m, 60*time.Second)
	provider.refuse("", "")
	next := time.Now()
	r.post(m, "(CL-A2-NEXT) the next message")
	sent := r.waitPrompt(id, "(CL-A2-NEXT)", true, 60*time.Second)
	if d := sent[0].Sent.Sub(next); d > 5*time.Second {
		t.Errorf("COPILOTLIMIT_PRODUCT_FAILURE: the next message reached Copilot %s after it was sent, want at once", d)
	}
	r.waitIdle(m, 60*time.Second)
	want := "Copilot reported an error: query · HTTP 400"
	found := false
	for _, l := range r.clTraceLines(m, "turn_note") {
		_, doc, _ := strings.Cut(l, " turn_note ")
		var n struct {
			Note string `json:"note"`
		}
		if json.Unmarshal([]byte(doc), &n) == nil && n.Note == want {
			found = true
		}
	}
	if !found {
		t.Errorf("COPILOTLIMIT_PRODUCT_FAILURE: the host trace carries no turn_note %q for %s", want, m)
	}
	if lines := r.clTraceLines(m, "limited_turn"); len(lines) != 0 {
		t.Errorf("COPILOTLIMIT_PRODUCT_FAILURE: the host trace carries limited_turn lines for an HTTP 400: %v", lines)
	}
	for _, s := range stop() {
		if s == "limited" || s == "needs_you" {
			t.Errorf("COPILOTLIMIT_PRODUCT_FAILURE: the worker showed %s", s)
		}
	}
}

// A-3 (L-7 for Copilot; seam): two Copilot workers on one host, one limited; the other
// ends a turn the fake answers normally, and the limited one's note lands within 1 s.
func TestCopilotlimitA3OtherWorkersIdleResumes(t *testing.T) {
	r, provider := clRetryRoom(t)
	limited, limitedID := r.createCP("cl-a3-limited")
	other, otherID := r.createCP("cl-a3-other")
	provider.refuse("rate", "(CL-A3-TRIGGER)")
	r.post(limited, "(CL-A3-TRIGGER) the trigger message")
	r.clEnded(limitedID, "(CL-A3-TRIGGER)")
	r.a2WaitLimited(limited, 30*time.Second)
	provider.refuse("", "")
	prompts := len(r.promptsOf(limitedID))
	r.post(other, "(CL-A3-OTHER) a turn on the other worker")
	ended := r.clEnded(otherID, "(CL-A3-OTHER)")
	r.f.waitFor(30*time.Second, func() bool { return len(r.promptsOf(limitedID)) > prompts }, "the limited worker's note reaching Copilot")
	note := r.promptsOf(limitedID)[prompts]
	if !strings.Contains(note.Text, clNote) {
		t.Errorf("COPILOTLIMIT_PRODUCT_FAILURE: the limited worker's next prompt is not the note: %q", note.Text)
	}
	if d := note.Sent.Sub(ended.Done); d > 1250*time.Millisecond {
		t.Errorf("COPILOTLIMIT_PRODUCT_FAILURE: the note landed %s after the other worker's turn ended, want within 1 s", d)
	}
	r.waitIdle(limited, 60*time.Second)
}

// promptsOf lists the prompts of one session.
func (r *p62bRoom) promptsOf(session string) []p62bPrompt {
	var out []p62bPrompt
	for _, p := range r.prompts() {
		if p.Session == session {
			out = append(out, p)
		}
	}
	return out
}
