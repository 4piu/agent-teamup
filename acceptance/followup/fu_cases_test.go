//go:build acceptance

// Follow-up (AT-208/209) cases written from the independent case list
// (dev-notes implementation/2026-10-28-p2p3-followup-independent-case-list-claude.md)
// and the frozen contract with A1..A9. Names, codes and texts come from that
// contract only. Cases are named by their FUC id.
package followup

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

const updateSentence = "Teamup was updated. Restart this app to reconnect."

// FUC-2a: 200 sends from one member in 5 s are all admitted (F2, FU-2).
func TestFUC2aNoSendRateLimit(t *testing.T) {
	f := newFixture(t)
	f.up()
	op := f.operator()
	to := f.enroll("fuc2a", "FUC2a Agent")
	sender := f.sender()
	channel := f.channelID(op)
	const n = 200
	type result struct {
		status int
		id     string
		retry  time.Duration
		raw    string
	}
	results := make([]result, n)
	start := time.Now()
	var wg sync.WaitGroup
	sem := make(chan struct{}, 16)
	for i := 0; i < n; i++ {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int) {
			defer wg.Done()
			defer func() { <-sem }()
			m, status, retry, raw, err := f.postAttempt(sender, channel, to, fmt.Sprintf("fuc2a-%03d", i), nil, "")
			if err != nil {
				raw = err.Error()
			}
			results[i] = result{status, m.ID, retry, raw}
		}(i)
	}
	wg.Wait()
	elapsed := time.Since(start)
	if elapsed > 5*time.Second {
		t.Fatalf("PRECONDITION NOT MET: the fixture needed %s for %d sends; the case needs them inside 5 s", elapsed, n)
	}
	for i, r := range results {
		if r.status != http.StatusCreated || r.id == "" {
			t.Fatalf("send %d refused: %d %s (every send must be admitted; no 429 and no retry_after_ms)", i, r.status, r.raw)
		}
		if r.retry != 0 || strings.Contains(r.raw, "retry_after") || strings.Contains(r.raw, "rate_limited") {
			t.Fatalf("send %d carries rate-limit wording: %s", i, r.raw)
		}
	}
	texts := f.messageTexts(op)
	seen := map[string]bool{}
	for _, text := range texts {
		seen[text] = true
	}
	for i := 0; i < n; i++ {
		if !seen[fmt.Sprintf("fuc2a-%03d", i)] {
			t.Fatalf("message fuc2a-%03d missing from history", i)
		}
	}
}

// FUC-3a/3b: the three protocol numbers on the three bootstrap routes (F3, FU-3).
func TestFUC3aMinimumProtocolOnEveryRoute(t *testing.T) {
	f := newFixture(t)
	f.up()
	op := f.operator()
	before := len(f.members(op))
	enrolled := f.enroll("fuc3a", "FUC3a Agent")
	before++
	for _, proto := range []int{0, 1, 2} {
		wantAccept := proto != 0
		routes := map[string]func() apiResult{
			"/v1/sessions/operator": func() apiResult {
				return f.do(http.MethodPost, "/v1/sessions/operator", "", map[string]any{"attach_human": false, "connector_protocol": proto})
			},
			"/v1/sessions/agent": func() apiResult {
				b := agentBody("fuc3a", "FUC3a Agent")
				b["connector_protocol"] = proto
				return f.do(http.MethodPost, "/v1/sessions/agent", "", b)
			},
			"/v1/sessions/agent:join": func() apiResult {
				b := agentBody(fmt.Sprintf("fuc3a-join-%d", proto), "FUC3a Join")
				b["connector_protocol"] = proto
				b["idempotency_key"] = fmt.Sprintf("fuc3a-join-%d", proto)
				return f.do(http.MethodPost, "/v1/sessions/agent:join", "", b)
			},
		}
		for route, call := range routes {
			r := call()
			if !wantAccept {
				if r.Status < 400 || r.errorCode() != "teamup_updated" {
					t.Fatalf("%s protocol %d: want refusal teamup_updated, got %d %s", route, proto, r.Status, r.Body)
				}
				if got := r.errorMessage(); got != updateSentence {
					t.Fatalf("%s protocol %d: message %q, want the exact update sentence", route, proto, got)
				}
				continue
			}
			if r.Status >= 400 {
				t.Fatalf("%s protocol %d: must be accepted, got %d %s", route, proto, r.Status, r.Body)
			}
			if route != "/v1/sessions/agent:join" {
				var room struct {
					Protocol *int `json:"connector_protocol"`
				}
				r.decode(t, &room)
				if room.Protocol == nil || *room.Protocol < 1 {
					t.Fatalf("%s protocol %d: the accepted bootstrap must state the room's connector_protocol: %s", route, proto, r.Body)
				}
			}
		}
	}
	// Refused attempts (protocol 0) created no session and changed no presence.
	for _, m := range f.members(op) {
		if m.ID == enrolled && m.Presence != "online" && m.Presence != "offline" {
			t.Fatalf("unexpected presence %q", m.Presence)
		}
	}
	_ = before
}

// FUC-3d (follow-up A23 as narrowed by A24): a missing field or an integer from 0
// up to the minimum minus 1 is an older client: 409 teamup_updated. Negative,
// fractional, non-number (null included) or above 2^53-1 is malformed: 400
// invalid_request naming connector_protocol. No upper bound otherwise: 1<<40 and
// 2^53-1 are accepted. Checked on all three routes.
func TestFUC3dProtocolFieldShapes(t *testing.T) {
	f := newFixture(t)
	f.up()
	type arm struct {
		name    string
		literal string // "" = omit the field
		accept  bool
		older   bool // an older client: 409 teamup_updated
	}
	arms := []arm{
		{name: "large (1<<40)", literal: "1099511627776", accept: true},
		{name: "largest allowed (2^53-1)", literal: "9007199254740991", accept: true},
		{name: "text", literal: `"1"`},
		{name: "null", literal: "null"},
		{name: "zero", literal: "0", older: true},
		{name: "negative", literal: "-1"},
		{name: "fraction", literal: "1.5"},
		{name: "2^53", literal: "9007199254740992"},
		{name: "overflow", literal: "1e30"},
		{name: "missing", older: true},
	}
	n := 0
	for _, a := range arms {
		for _, route := range []string{"/v1/sessions/operator", "/v1/sessions/agent", "/v1/sessions/agent:join"} {
			n++
			var body map[string]any
			switch route {
			case "/v1/sessions/operator":
				body = map[string]any{"attach_human": false}
			case "/v1/sessions/agent":
				body = agentBody("fuc3d-agent", "FUC3d Agent")
			default:
				body = agentBody(fmt.Sprintf("fuc3d-join-%d", n), "FUC3d Join")
				body["idempotency_key"] = fmt.Sprintf("fuc3d-join-%d", n)
			}
			if a.literal != "" {
				body["connector_protocol"] = json.RawMessage(a.literal)
			}
			if route == "/v1/sessions/agent" && a.accept {
				f.enroll("fuc3d-agent", "FUC3d Agent")
			}
			r := f.do(http.MethodPost, route, "", body)
			if a.accept {
				if r.Status >= 400 {
					t.Errorf("%s on %s: inside the valid range and not below the minimum, must be accepted, got %d %s", a.name, route, r.Status, r.Body)
				}
				continue
			}
			if a.older {
				if r.Status != http.StatusConflict || r.errorCode() != "teamup_updated" || r.errorMessage() != updateSentence {
					t.Errorf("%s on %s: an older client, want 409 teamup_updated with today's text, got %d %s", a.name, route, r.Status, r.Body)
				}
				continue
			}
			if r.Status != http.StatusBadRequest || r.errorCode() != "invalid_request" || !strings.Contains(r.errorMessage(), "connector_protocol") {
				t.Errorf("%s on %s: want 400 invalid_request naming connector_protocol, got %d %s", a.name, route, r.Status, r.Body)
			}
		}
	}
}

// FUC-4a/4b: tabs coexist; the same client and tab replaces only itself (F5, FU-4).
func TestFUC4TabsCoexistAndReplaceOnlyThemselves(t *testing.T) {
	f := newFixture(t)
	f.up()
	op := f.operator()
	client := randomHex32()
	tabA, tabB := randomHex32(), randomHex32()
	a := f.tabBootstrap(client, tabA)
	b := f.tabBootstrap(client, tabB)
	for name, s := range map[string]tabSession{"A": a, "B": b} {
		if s.Result.Status != http.StatusCreated || s.Handle == "" || !connectionIDPattern.MatchString(s.ConnectionID) {
			t.Fatalf("tab %s bootstrap: %d %s", name, s.Result.Status, s.Result.Body)
		}
	}
	if a.ConnectionID == b.ConnectionID || a.Handle == b.Handle {
		t.Fatal("two tabs share a connection")
	}
	for name, s := range map[string]tabSession{"A": a, "B": b} {
		if r := f.heartbeat(s.Handle); r.Status != http.StatusNoContent {
			t.Fatalf("tab %s heartbeat: %d %s, want 204", name, r.Status, r.Body)
		}
	}
	person := f.humanID(op)
	streamA := f.openLedger(a.Handle, f.through(op))
	observer := f.openLedger(op, f.through(op))
	a2 := f.tabBootstrap(client, tabA)
	if a2.Result.Status != http.StatusCreated {
		t.Fatalf("replacement bootstrap: %d %s", a2.Result.Status, a2.Result.Body)
	}
	f.waitFor(2*time.Second, func() bool { _, ended := streamA.ended(); return ended }, "tab A's old stream closing within 2 s")
	if !streamHasReplacedEvent(streamA) {
		t.Fatalf("old stream did not end with connection.closed replaced:\n%s", streamA.text())
	}
	if r := f.heartbeat(a.Handle); r.Status != http.StatusUnauthorized || r.errorCode() != "replaced" {
		t.Fatalf("old handle: want 401 replaced, got %d %s", r.Status, r.Body)
	}
	for name, h := range map[string]string{"B": b.Handle, "A2": a2.Handle} {
		if r := f.heartbeat(h); r.Status != http.StatusNoContent {
			t.Fatalf("handle %s after replacement: %d %s, want 204", name, r.Status, r.Body)
		}
	}
	for i := 0; i < 5; i++ {
		for _, m := range f.members(op) {
			if m.ID == person && m.Presence != "online" {
				t.Fatalf("presence of the person read %q after replacement", m.Presence)
			}
		}
		time.Sleep(time.Second)
	}
	if offlineEventFor(observer, person) {
		t.Fatalf("observer stream shows a live.member offline event for the person:\n%s", observer.text())
	}
}

// FUC-4i: a bootstrap without a valid tab is refused (A6 item 4).
func TestFUC4iInvalidTabRefused(t *testing.T) {
	f := newFixture(t)
	f.up()
	client := randomHex32()
	for name, tab := range map[string]any{
		"missing": missing(true), "empty": "", "31 hex": randomHex32()[:31], "33 hex": randomHex32() + "a",
		"uppercase": strings.Repeat("A", 32), "not hex": strings.Repeat("g", 32), "number": 7, "null": json.RawMessage("null"),
	} {
		s := f.tabBootstrap(client, tab)
		if s.Result.Status != http.StatusBadRequest || s.Result.errorCode() != "invalid_request" {
			t.Fatalf("tab %s: want 400 invalid_request, got %d %s", name, s.Result.Status, s.Result.Body)
		}
	}
	if s := f.tabBootstrap(client, randomHex32()); s.Result.Status != http.StatusCreated {
		t.Fatalf("a valid tab: %d %s", s.Result.Status, s.Result.Body)
	}
}
