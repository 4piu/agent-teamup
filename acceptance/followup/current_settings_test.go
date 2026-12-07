//go:build acceptance && workerhost

package followup

import (
	"database/sql"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Verify removal of stored session records through a real room and database,
// using scripted agents and operator tabs.

// currentSettingsCopy is a consistent read-only VACUUM INTO copy of the room database.
func currentSettingsCopy(f *fixture) *sql.DB {
	f.t.Helper()
	ro := func(p string) string { return (&url.URL{Scheme: "file", Path: p, RawQuery: "mode=ro"}).String() }
	src, err := sql.Open("sqlite", ro(filepath.Join(f.teamup(), "data", "room.sqlite3")))
	if err != nil {
		f.t.Fatalf("CURRENT_SETTINGS_SETUP_FAILURE: open room database: %v", err)
	}
	defer src.Close()
	path := filepath.Join(f.root, fmt.Sprintf("current-settings-%d.sqlite3", time.Now().UnixNano()))
	if _, err := src.Exec("VACUUM INTO ?", path); err != nil {
		f.t.Fatalf("CURRENT_SETTINGS_SETUP_FAILURE: VACUUM INTO: %v", err)
	}
	f.t.Cleanup(func() { _ = os.Remove(path) })
	db, err := sql.Open("sqlite", ro(path))
	if err != nil {
		f.t.Fatalf("CURRENT_SETTINGS_SETUP_FAILURE: open copy: %v", err)
	}
	f.t.Cleanup(func() { _ = db.Close() })
	return db
}

func currentSettingsStrings(t *testing.T, db *sql.DB, query string, args ...any) []string {
	t.Helper()
	rows, err := db.Query(query, args...)
	if err != nil {
		t.Fatalf("CURRENT_SETTINGS_SETUP_FAILURE: %s: %v", query, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func (f *fixture) currentSettingsSend(from, to, text string) {
	f.t.Helper()
	ch := f.channelID(from)
	r := f.liveJSON("POST", "/v1/messages", from, map[string]any{"channel_id": ch, "recipient_member_ids": []string{to}, "priority": "normal",
		"content": map[string]any{"format": "text/plain", "text": text}})
	liveSetupCheck(f.t, r, 201, "")
}

func (f *fixture) currentSettingsMember(handle, id string) memberView {
	f.t.Helper()
	for _, m := range f.members(handle) {
		if m.ID == id {
			return m
		}
	}
	f.t.Fatalf("CURRENT_SETTINGS_SETUP_FAILURE: member %s is not listed", id)
	return memberView{}
}

// Nothing about a session is stored.
func TestCurrentSettingsNothingStored(t *testing.T) {
	f := newFixture(t)
	f.up()
	human := f.sender()
	a := f.liveActor("initial-agent")
	f.currentSettingsSend(human, a.id, "t1 message")
	if r := f.do(http.MethodDelete, "/v1/session", a.handle, nil); r.Status >= 300 {
		t.Fatalf("CURRENT_SETTINGS_SETUP_FAILURE: sign-out: %d %s", r.Status, r.Body)
	}
	db := currentSettingsCopy(f)
	if got := currentSettingsStrings(t, db, `SELECT name FROM sqlite_master WHERE name = 'logical_sessions' OR sql LIKE '%logical_sessions%'`); len(got) > 0 {
		t.Errorf("CURRENT_SETTINGS_PRODUCT_FAILURE: the schema still names logical_sessions: %v", got)
	}
	for _, col := range []string{"current_session_id", "sender_session_id"} {
		if got := currentSettingsStrings(t, db, `SELECT m.name || '.' || p.name FROM sqlite_master m, pragma_table_info(m.name) p WHERE m.type = 'table' AND p.name = ?`, col); len(got) > 0 {
			t.Errorf("CURRENT_SETTINGS_PRODUCT_FAILURE: column %s remains in %v", col, got)
		}
		if got := currentSettingsStrings(t, db, `SELECT name FROM sqlite_master WHERE type IN ('index', 'trigger') AND sql LIKE ?`, "%"+col+"%"); len(got) > 0 {
			t.Errorf("CURRENT_SETTINGS_PRODUCT_FAILURE: %s is still named by %v", col, got)
		}
	}
	// The only session tables left are the plugin service sessions' (plugin_service_*, unchanged by this card).
	for _, name := range currentSettingsStrings(t, db, `SELECT name FROM sqlite_master WHERE type = 'table' AND name LIKE '%session%' AND name NOT LIKE 'plugin_service_%'`) {
		t.Errorf("CURRENT_SETTINGS_PRODUCT_FAILURE: session table %s remains", name)
	}
}

// an agent signs in three times. Each new sign-in returns 201; the previous
// handle then reads 401 replaced and its stream ends with connection.closed
// Replaced; only the newest handle is accepted.
func TestCurrentSettingsNewestWinsOneCurrent(t *testing.T) {
	f := newFixture(t)
	f.up()
	human := f.sender()
	cur := f.liveActor("reconnect-agent")
	var old []string
	for i := 2; i <= 3; i++ {
		stream := f.openLedger(cur.handle, f.through(human))
		next := f.connect("reconnect-agent", "reconnect-agent", nil)
		if next.Result.Status != http.StatusCreated {
			t.Fatalf("CURRENT_SETTINGS_PRODUCT_FAILURE: sign-in %d: want 201, got %d %s", i, next.Result.Status, next.Result.Body)
		}
		f.waitFor(3*time.Second, func() bool { _, ended := stream.ended(); return ended }, fmt.Sprintf("the stream of sign-in %d closing", i-1))
		if !streamHasReplacedEvent(stream) {
			t.Errorf("CURRENT_SETTINGS_PRODUCT_FAILURE: the stream of sign-in %d did not end with connection.closed replaced:\n%s", i-1, stream.text())
		}
		old = append(old, cur.handle)
		cur.handle = next.Handle
	}
	for i, h := range old {
		if r := f.heartbeat(h); r.Status != http.StatusUnauthorized || r.errorCode() != "replaced" {
			t.Errorf("CURRENT_SETTINGS_PRODUCT_FAILURE: the handle of sign-in %d: want 401 replaced, got %d %s", i+1, r.Status, r.Body)
		}
	}
	if r := f.heartbeat(cur.handle); r.Status != http.StatusOK && r.Status != http.StatusNoContent {
		t.Errorf("CURRENT_SETTINGS_PRODUCT_FAILURE: the newest handle's heartbeat: want 200, got %d %s", r.Status, r.Body)
	}
}

// presence of a scripted agent on 100 ms samples across sign-in, the
// replacement by a second connection, and sign-out. The base's sequence is the
// oracle: offline, online, online throughout the replacement (the no-flicker
// Rule), offline.
func TestCurrentSettingsPresence(t *testing.T) {
	f := newFixture(t)
	f.up()
	obs := f.operator()
	stop := f.keepAlive(obs)
	defer stop()
	id := f.enroll("parallel-agent", "parallel-agent")
	presence := func() string { return f.currentSettingsMember(obs, id).Presence }
	if got := presence(); got != "offline" {
		t.Fatalf("an enrolled agent without a session reads offline, got %q", got)
	}
	c1 := f.connect("parallel-agent", "parallel-agent", nil)
	if got := presence(); got != "online" {
		t.Errorf("CURRENT_SETTINGS_PRODUCT_FAILURE: after sign-in: want online, got %q", got)
	}
	// Replacement: sample until the second sign-in is done and a little after.
	var mu sync.Mutex
	var seen []string
	done := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		for {
			select {
			case <-done:
				return
			case <-time.After(100 * time.Millisecond):
				mu.Lock()
				seen = append(seen, presence())
				mu.Unlock()
			}
		}
	}()
	c2 := f.connect("parallel-agent", "parallel-agent", nil)
	time.Sleep(time.Second)
	close(done)
	<-finished
	if c2.Handle == "" || c2.Handle == c1.Handle {
		t.Fatalf("the replacing sign-in: %d %s", c2.Result.Status, c2.Result.Body)
	}
	mu.Lock()
	for i, p := range seen {
		if p != "online" {
			t.Errorf("CURRENT_SETTINGS_PRODUCT_FAILURE: sample %d during the replacement reads %q, want online throughout", i, p)
		}
	}
	mu.Unlock()
	// The snapshot's presence agrees with the members list.
	var snap struct {
		Members []memberView `json:"members"`
	}
	f.do(http.MethodGet, "/v1/snapshot", obs, nil).decode(t, &snap)
	for _, m := range snap.Members {
		if m.ID == id && m.Presence != "online" {
			t.Errorf("CURRENT_SETTINGS_PRODUCT_FAILURE: the snapshot reads %q for the online agent", m.Presence)
		}
	}
	if r := f.do(http.MethodDelete, "/v1/session", c2.Handle, nil); r.Status >= 300 {
		t.Fatalf("sign-out: %d %s", r.Status, r.Body)
	}
	f.waitFor(3*time.Second, func() bool { return presence() == "offline" }, "the agent offline after sign-out")
	snap.Members = nil
	f.do(http.MethodGet, "/v1/snapshot", obs, nil).decode(t, &snap)
	for _, m := range snap.Members {
		if m.ID == id && m.Presence != "offline" {
			t.Errorf("CURRENT_SETTINGS_PRODUCT_FAILURE: the snapshot reads %q after sign-out", m.Presence)
		}
	}
}

// a person with two tabs. Closing one leaves them online with the
// last-seen unchanged; closing the other makes them offline with a last-seen no
// Earlier than the close.
func TestCurrentSettingsLastSeenAtTheEnd(t *testing.T) {
	f := newFixture(t)
	f.up()
	obs := f.operator()
	stopObs := f.keepAlive(obs)
	defer stopObs()
	client := randomHex32()
	t1 := f.tabBootstrap(client, randomHex32())
	t2 := f.tabBootstrap(client, randomHex32())
	if t1.Handle == "" || t2.Handle == "" {
		t.Fatalf("CURRENT_SETTINGS_SETUP_FAILURE: tabs: %d %s / %d %s", t1.Result.Status, t1.Result.Body, t2.Result.Status, t2.Result.Body)
	}
	stop2 := f.keepAlive(t2.Handle)
	defer stop2()
	person := f.humanID(t1.Handle)
	view := func() memberView { return f.currentSettingsMember(obs, person) }
	if got := view().Presence; got != "online" {
		t.Fatalf("a person with two tabs reads online, got %q", got)
	}
	before := view().LastOnline
	if r := f.do(http.MethodDelete, "/v1/session", t1.Handle, nil); r.Status >= 300 {
		t.Fatalf("closing the first tab: %d %s", r.Status, r.Body)
	}
	time.Sleep(2 * time.Second)
	after := view()
	if after.Presence != "online" {
		t.Errorf("CURRENT_SETTINGS_PRODUCT_FAILURE: one tab closed, the other open: want online, got %q", after.Presence)
	}
	if fmt.Sprint(deref(before)) != fmt.Sprint(deref(after.LastOnline)) {
		t.Errorf("CURRENT_SETTINGS_PRODUCT_FAILURE: last-seen changed while a tab was still open: %v then %v", deref(before), deref(after.LastOnline))
	}
	closedAt := time.Now()
	if r := f.do(http.MethodDelete, "/v1/session", t2.Handle, nil); r.Status >= 300 {
		t.Fatalf("closing the last tab: %d %s", r.Status, r.Body)
	}
	f.waitFor(5*time.Second, func() bool { return view().Presence == "offline" }, "the person offline after the last tab")
	last := view().LastOnline
	if last == nil {
		t.Fatalf("CURRENT_SETTINGS_PRODUCT_FAILURE: no last-seen after the last tab closed")
	}
	lt, err := time.Parse(time.RFC3339Nano, *last)
	if err != nil || lt.Before(closedAt.Add(-time.Second)) {
		t.Errorf("CURRENT_SETTINGS_PRODUCT_FAILURE: last-seen %v is before the last close at %v", *last, closedAt)
	}
}

func deref(s *string) string {
	if s == nil {
		return "<null>"
	}
	return *s
}

// last-seen after a crash. An agent is online for 2 minutes with
// 1 s heartbeats, the room is killed with SIGKILL and restarted 35 s later. The
// contract's oracle is the lower bound (kill time - heartbeat recommendation -
// 1 s). The base meets it too, because it writes the restart time; so this case
// also holds the upper bound ("accurate to within
// one heartbeat recommendation" of the crash): the delayed restart makes the
// Base's restart-time value fail it. Heartbeat recommendation: 30 s (default).
func TestCurrentSettingsLastSeenAfterACrash(t *testing.T) {
	f := newFixture(t)
	f.up()
	human := f.sender()
	a := f.liveActor("invalid-agent")
	stop := f.keepAlive(a.handle)
	time.Sleep(2 * time.Minute)
	stop()
	killedAt := time.Now()
	if f.killServer() == 0 {
		t.Fatalf("CURRENT_SETTINGS_SETUP_FAILURE: no room process to kill")
	}
	time.Sleep(35 * time.Second)
	f.up()
	human = f.sender()
	view := f.currentSettingsMember(human, a.id)
	if view.LastOnline == nil {
		t.Fatalf("CURRENT_SETTINGS_PRODUCT_FAILURE: no last-seen after the restart")
	}
	seen, err := time.Parse(time.RFC3339Nano, *view.LastOnline)
	if err != nil {
		t.Fatalf("last-seen %q: %v", *view.LastOnline, err)
	}
	const rec = 30 * time.Second
	if seen.Before(killedAt.Add(-rec - time.Second)) {
		t.Errorf("CURRENT_SETTINGS_PRODUCT_FAILURE: last-seen %s is earlier than kill %s - 30 s - 1 s", seen.Format(time.RFC3339Nano), killedAt.Format(time.RFC3339Nano))
	}
	if seen.After(killedAt.Add(time.Second)) {
		t.Errorf("CURRENT_SETTINGS_PRODUCT_FAILURE: last-seen %s is later than the kill at %s: the room wrote the restart time, not the last heartbeat", seen.Format(time.RFC3339Nano), killedAt.Format(time.RFC3339Nano))
	}
}

// dismissing an online agent closes its connection and refuses its
// Next request.
func TestCurrentSettingsDismissal(t *testing.T) {
	f := newFixture(t)
	f.up()
	human := f.sender()
	a := f.liveActor("removed-agent")
	stream := f.openLedger(a.handle, f.through(human))
	m := f.currentSettingsMember(human, a.id)
	r := f.liveJSON("POST", "/v1/members/"+a.id+":dismiss", f.operator(), map[string]any{"expected_revision": m.Revision, "confirm": true, "options": map[string]any{"delete_native_session": false}, "idempotency_key": "removed-dismiss"})
	if r.status != 200 && r.status != 202 {
		t.Fatalf("CURRENT_SETTINGS_SETUP_FAILURE: the dismissal: %d %s", r.status, r.body)
	}
	f.waitFor(3*time.Second, func() bool { _, ended := stream.ended(); return ended }, "the dismissed agent's stream closing")
	next := f.liveRequest(http.MethodGet, "/v1/members", a.handle, nil, "")
	// Recorded at the base (6add2d78) before the change: authentication refuses a dismissed handle before routing.
	if next.status != http.StatusUnauthorized || !strings.Contains(string(next.body), `"code":"session_unknown"`) {
		t.Errorf("CURRENT_SETTINGS_PRODUCT_FAILURE: the dismissed handle's next request: want 401 session_unknown (the base's refusal), got %d %s", next.status, next.body)
	}
}
