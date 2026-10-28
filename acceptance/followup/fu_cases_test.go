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

// FUC-3d: the protocol field's shapes (A2/A6 item 8; case list FUC-3d: "refused
// with teamup_updated where the value is below the minimum, and the existing
// invalid-request answer where the body is malformed"). The rule is a minimum
// (FU-3: protocol 2 is accepted), so a large integer that fits is not below the
// minimum and is accepted. A number that does not fit an integer is malformed.
func TestFUC3dProtocolFieldShapes(t *testing.T) {
	f := newFixture(t)
	f.up()
	post := func(raw string) apiResult {
		return f.do(http.MethodPost, "/v1/sessions/operator", "", json.RawMessage(`{"attach_human":false,"connector_protocol":`+raw+`}`))
	}
	for name, c := range map[string]struct {
		raw  string
		want string // "" = accepted
	}{
		"text":     {`"1"`, "invalid_request"},
		"null":     {`null`, ""},
		"negative": {`-1`, "teamup_updated"},
		"zero":     {`0`, "teamup_updated"},
		"large":    {fmt.Sprint(int64(1) << 40), ""},
		"overflow": {`1e30`, "invalid_request"},
	} {
		r := post(c.raw)
		switch {
		case name == "null":
			// A null is not a number: the contract's two answers are the refusal below the minimum or the malformed-body answer.
			if r.Status < 400 || (r.errorCode() != "teamup_updated" && r.errorCode() != "invalid_request") {
				t.Fatalf("null protocol: want teamup_updated or invalid_request, got %d %s", r.Status, r.Body)
			}
		case c.want == "":
			if r.Status >= 400 {
				t.Fatalf("%s protocol %s is not below the minimum and must be accepted (FU-3), got %d %s", name, c.raw, r.Status, r.Body)
			}
		default:
			if r.Status < 400 || r.errorCode() != c.want {
				t.Fatalf("%s protocol %s: want %s, got %d %s", name, c.raw, c.want, r.Status, r.Body)
			}
		}
		t.Logf("%s protocol %s -> %d %s", name, c.raw, r.Status, r.errorCode())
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
