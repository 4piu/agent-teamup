//go:build acceptance

package followup

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// S5 cases (FUC-4 room part, FUC-10; follow-up F5 core, A7, A8, A30, A31).
// Stage: slice (the room's own routes and database, an operator stand-in; no
// launcher or page). The launcher, page, revoke and Duplicate-Tab cases are the
// browser lane's (FU4-B, W-6) and integration here.

// keepAlive heartbeats the handles every second until the returned stop is called.
func (f *fixture) keepAlive(handles ...string) (stop func()) {
	done := make(chan struct{})
	finished := make(chan struct{})
	socket := f.socket()
	go func() {
		defer close(finished)
		for {
			select {
			case <-done:
				return
			case <-time.After(time.Second):
				for _, h := range handles {
					_, _, _ = f.rawCall(socket, h, http.MethodPost, "/v1/session:heartbeat", nil)
				}
			}
		}
	}()
	var once sync.Once
	return func() { once.Do(func() { close(done) }); <-finished } // idempotent: callers both defer and stop explicitly
}

// FUC-4c: the key includes the client, so the same tab ID under two clients coexists.
func TestFUC4cSameTabDifferentClientsCoexist(t *testing.T) {
	f := newFixture(t)
	f.up()
	tab := randomHex32()
	a := f.tabBootstrap(randomHex32(), tab)
	b := f.tabBootstrap(randomHex32(), tab)
	for name, s := range map[string]tabSession{"first": a, "second": b} {
		if s.Result.Status != http.StatusCreated || s.Handle == "" {
			t.Fatalf("%s client: %d %s", name, s.Result.Status, s.Result.Body)
		}
	}
	for name, s := range map[string]tabSession{"first": a, "second": b} {
		if r := f.heartbeat(s.Handle); r.Status >= 300 {
			t.Fatalf("%s client's session was replaced by the other: heartbeat %d %s", name, r.Status, r.Body)
		}
	}
}

// FUC-4d (A7): a replaced handle answers 401 `replaced` for one
// connection_timeout_ms, then the same 401 an unknown handle gets.
func TestFUC4dReplacedHandleLifetime(t *testing.T) {
	f := newFixture(t)
	f.up()
	client, tab := randomHex32(), randomHex32()
	first := f.tabBootstrap(client, tab)
	f.setConnectionTimeout(first.Handle, 10000)
	second := f.tabBootstrap(client, tab)
	if first.Handle == "" || second.Handle == "" {
		t.Fatalf("fixture precondition: bootstraps %d %s / %d %s", first.Result.Status, first.Result.Body, second.Result.Status, second.Result.Body)
	}
	stop := f.keepAlive(second.Handle)
	defer stop()
	if r := f.heartbeat(first.Handle); r.Status != http.StatusUnauthorized || r.errorCode() != "replaced" {
		t.Fatalf("the replaced handle: want 401 replaced, got %d %s", r.Status, r.Body)
	}
	time.Sleep(5 * time.Second)
	if r := f.heartbeat(first.Handle); r.errorCode() != "replaced" {
		t.Fatalf("within one connection_timeout_ms the replaced handle must still read replaced, got %d %s", r.Status, r.Body)
	}
	time.Sleep(26 * time.Second) // beyond 2 x connection_timeout_ms + 10 s of the reaper sweep
	unknown := f.do(http.MethodPost, "/v1/session:heartbeat", "no-such-handle-"+randomHex32(), nil)
	late := f.heartbeat(first.Handle)
	if late.Status != http.StatusUnauthorized || late.errorCode() != unknown.errorCode() || late.errorCode() == "replaced" {
		t.Fatalf("after the retention window the replaced handle must read like an unknown one (%d %s), got %d %s", unknown.Status, unknown.errorCode(), late.Status, late.Body)
	}
}

// FUC-4e: one tab lost, the other keeps the member online; when the last tab
// stops, the member goes offline no sooner than connection_timeout_ms. An agent
// observer watches the person's presence (a third tab would itself keep it online).
func TestFUC4eOneTabLostOtherLives(t *testing.T) {
	f := newFixture(t)
	f.up()
	client := randomHex32()
	a := f.tabBootstrap(client, randomHex32())
	b := f.tabBootstrap(client, randomHex32())
	f.setConnectionTimeout(a.Handle, 10000)
	human := f.humanID(a.Handle)
	f.enroll("fuc4e-observer", "FUC4e Observer")
	observer := f.connect("fuc4e-observer", "FUC4e Observer", nil)
	if observer.Handle == "" {
		t.Fatalf("fixture precondition: the observer cannot connect: %d %s", observer.Result.Status, observer.Result.Body)
	}
	stopObserver := f.keepAlive(observer.Handle)
	defer stopObserver()
	stopB := f.keepAlive(b.Handle) // only B heartbeats from now on; A is lost
	defer stopB()
	deadline := time.Now().Add(25 * time.Second)
	for time.Now().Before(deadline) {
		if got := f.member(observer.Handle, human).Presence; got != "online" {
			t.Fatalf("presence read %q while tab B was alive", got)
		}
		time.Sleep(time.Second)
	}
	stopB()
	last := time.Now()
	var offlineAfter time.Duration
	for time.Since(last) < 30*time.Second {
		if f.member(observer.Handle, human).Presence == "offline" {
			offlineAfter = time.Since(last)
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if offlineAfter < 9*time.Second || offlineAfter > 16*time.Second {
		t.Fatalf("the person read offline %s after the last tab's last heartbeat, want about connection_timeout_ms (10 s)", offlineAfter)
	}
}

// FUC-4j (F4): a connection_id is stored in no client record or log.
func TestFUC4jConnectionIDIsStoredNowhere(t *testing.T) {
	f := newFixture(t)
	f.up()
	client := randomHex32()
	var ids []string
	tab := randomHex32()
	for i := 0; i < 3; i++ {
		s := f.tabBootstrap(client, tab) // the same tab three times: two replacements
		if s.ConnectionID == "" {
			t.Fatalf("the bootstrap carries no connection_id: %d %s", s.Result.Status, s.Result.Body)
		}
		ids = append(ids, s.ConnectionID)
	}
	other := f.tabBootstrap(client, randomHex32())
	ids = append(ids, other.ConnectionID)
	f.down() // flush the database and logs
	var haystack strings.Builder
	_ = filepath.WalkDir(f.teamup(), func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.Contains(path, "programs") || strings.Contains(path, "/bin/") {
			return nil
		}
		if data, err := os.ReadFile(path); err == nil {
			haystack.Write(data)
		}
		return nil
	})
	for _, id := range ids {
		if strings.Contains(haystack.String(), id) {
			t.Fatalf("connection_id %s is stored in the project's files (database or logs)", id)
		}
	}
}

// FUC-4l (A31 Q2): client and tab are an optional pair. Both absent is an
// unkeyed operator session that is never replaced; only one present is 400.
func TestFUC4lClientAndTabArePairedOrAbsent(t *testing.T) {
	f := newFixture(t)
	f.up()
	post := func(extra map[string]any) apiResult {
		body := protocolField(map[string]any{"attach_human": true})
		for k, v := range extra {
			body[k] = v
		}
		return f.do(http.MethodPost, "/v1/sessions/operator", "", body)
	}
	first, second := post(nil), post(nil)
	for name, r := range map[string]apiResult{"first": first, "second": second} {
		if r.Status != http.StatusCreated {
			t.Fatalf("an unkeyed operator bootstrap (%s): want 201, got %d %s", name, r.Status, r.Body)
		}
	}
	var h1, h2 struct {
		Handle string `json:"session_handle"`
	}
	first.decode(t, &h1)
	second.decode(t, &h2)
	for name, h := range map[string]string{"first": h1.Handle, "second": h2.Handle} {
		if r := f.heartbeat(h); r.Status >= 300 {
			t.Fatalf("the %s unkeyed session was replaced or lost: heartbeat %d %s", name, r.Status, r.Body)
		}
	}
	for name, extra := range map[string]map[string]any{
		"tab without client": {"tab": randomHex32()},
		"client without tab": {"client": randomHex32()},
	} {
		if r := post(extra); r.Status != http.StatusBadRequest || r.errorCode() != "invalid_request" {
			t.Errorf("%s: want 400 invalid_request, got %d %s", name, r.Status, r.Body)
		}
	}
}

// FUC-10 (A7, A8): tab churn is bounded. Open 50 tabs one after another, close
// 47; after 2 x connection_timeout_ms + 10 s the room holds only the 3 open
// tabs' operator sessions, and a closed tab's handle reads like an unknown one.
func TestFUC10TabChurnIsBounded(t *testing.T) {
	f := newFixture(t)
	f.up()
	client := randomHex32()
	var handles []string
	for i := 0; i < 50; i++ {
		s := f.tabBootstrap(client, randomHex32())
		if s.Handle == "" {
			t.Fatalf("tab %d: %d %s", i, s.Result.Status, s.Result.Body)
		}
		if i == 0 {
			f.setConnectionTimeout(s.Handle, 10000)
		}
		handles = append(handles, s.Handle)
	}
	open := handles[47:]
	for _, h := range handles[:47] {
		if r := f.do(http.MethodDelete, "/v1/session", h, nil); r.Status >= 300 {
			t.Fatalf("closing a tab: %d %s", r.Status, r.Body)
		}
	}
	stop := f.keepAlive(open...)
	defer stop()
	// AT-222: no stored rows to count. The room holds only the 3 open tabs'
	// sessions when each open tab's handle is accepted and every closed tab's
	// handle reads 401.
	f.waitFor(40*time.Second, func() bool {
		for _, h := range handles[:47] {
			if r := f.heartbeat(h); r.Status != http.StatusUnauthorized {
				return false
			}
		}
		return true
	}, "every closed tab's handle to read 401")
	for i, h := range open {
		if r := f.heartbeat(h); r.Status >= 300 {
			t.Fatalf("open tab %d's handle was not accepted: %d %s", i, r.Status, r.Body)
		}
	}
	unknown := f.do(http.MethodPost, "/v1/session:heartbeat", "no-such-handle-"+randomHex32(), nil)
	if r := f.heartbeat(handles[0]); r.Status != http.StatusUnauthorized || r.errorCode() != unknown.errorCode() {
		t.Fatalf("a closed tab's handle after the window must read like an unknown handle (%s), got %d %s", unknown.errorCode(), r.Status, r.Body)
	}
}

// FUC-10, crash residue (A8; AT-221 timing): sessions a killed room left behind
// are not kept: the first reaper sweep after the restart removes them.
func TestFUC10CrashResidueIsSweptAfterRestart(t *testing.T) {
	f := newFixture(t)
	f.up()
	client := randomHex32()
	var handles []string
	for i := 0; i < 5; i++ {
		s := f.tabBootstrap(client, randomHex32())
		if i == 0 {
			f.setConnectionTimeout(s.Handle, 10000)
		}
		handles = append(handles, s.Handle)
	}
	if out, errOut, code := f.run("server", "down", "--force"); code != 0 {
		t.Fatalf("fixture precondition: stop the room: %d %s%s", code, out, errOut)
	}
	f.up()
	// AT-222: sessions are memory only. The restarted room keeps none of the
	// stopped room's sessions, so each of their handles reads 401.
	f.waitFor(40*time.Second, func() bool {
		for _, h := range handles {
			if r := f.heartbeat(h); r.Status != http.StatusUnauthorized {
				return false
			}
		}
		return true
	}, "every handle of the stopped room's sessions to read 401")
}
