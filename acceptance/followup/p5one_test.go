//go:build acceptance && p6one

package followup

// P5-1 acceptance (dev-notes contract 2026-10-27-p5-replies-contract-claude.md
// at 85af829, interface p5.yaml): C-6 private mail isolation, C-15 services
// can't see private mail, C-16 `Teamup` is hidden, and the R-20 visibility
// table over every read path.
//
// Private mail has no sender until P5-2 (`Teamup` mail), so the room is seeded:
// the server is stopped, one private_mail channel with one message from the
// system member is written for an agent and one for the person, and the server
// is started again. The rows follow the contract's Data section (channels.kind,
// channels.private_member_id, members.kind 'system') and the room's own schema
// for messages, recipients, the cohort row and the message.accepted event
// (target_member_id = the channel's member, R-38). The system member's ID is
// read from the migrated database, never assumed (R-16: "a fixed ID that the
// migration names").
//
// TestP5ProbeControl runs the same positive probes on an ordinary room-channel
// message, so every "the member sees it" oracle is shown to be reachable on a
// plain build; it passes at the base.

import (
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const p5Alphabet = "0123456789abcdefghjkmnpqrstvwxyz"

func p5ID(prefix string) string {
	raw := make([]byte, 25)
	if _, err := rand.Read(raw); err != nil {
		panic(err)
	}
	var b strings.Builder
	b.WriteString(prefix)
	for _, c := range raw {
		b.WriteByte(p5Alphabet[int(c)%32])
	}
	b.WriteByte('0') // the 26th character carries two stray bits: always '0'
	return b.String()
}

// p5Mail is one message under test and who may read it.
type p5Mail struct {
	name      string
	messageID string
	channelID string
	token     string // unique text inside the message
	ownerID   string
}

func (m p5Mail) needles() []string { return []string{m.messageID, m.token, m.channelID} }

type p5Viewer struct {
	name string
	// get answers one request: status and body.
	get func(method, path string, body any) (int, string)
	// events returns the raw event frames this viewer's stream carries after
	// the marker message arrived (empty when the viewer has no stream).
	events func(marker string) string
	id     string // the member the viewer acts as ("" when none)
	// service marks a service session: its writes are 401 (today's status;
	// services have no room write credentials), its reads of hidden mail 404.
	service bool
}

type p5Room struct {
	t        *testing.T
	f        *fixture
	human    string // operator session attached as the person
	operator string // operator session not acting as a member
	humanID  string
	a, b     p4Actor
	host     *fakeHost
	teamup   string
	mails    map[string]p5Mail // "agent", "human"
	seedErr  string
}

func (r *p5Room) db(readOnly bool) *sql.DB {
	r.t.Helper()
	path := filepath.Join(r.f.teamup(), "data", "room.sqlite3")
	dsn := (&url.URL{Scheme: "file", Path: path, RawQuery: "_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		r.t.Fatalf("P5_SETUP_FAILURE: open room database: %v", err)
	}
	return db
}

// copyDB is a consistent standalone copy of the running room's database.
func (r *p5Room) copyDB() *sql.DB {
	r.t.Helper()
	live := r.db(true)
	defer live.Close()
	copyPath := filepath.Join(r.f.root, fmt.Sprintf("p5-copy-%d.sqlite3", time.Now().UnixNano()))
	if _, err := live.Exec("VACUUM INTO ?", copyPath); err != nil {
		r.t.Fatalf("P5_SETUP_FAILURE: VACUUM INTO: %v", err)
	}
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: copyPath, RawQuery: "mode=ro"}).String())
	if err != nil {
		r.t.Fatalf("P5_SETUP_FAILURE: open copy: %v", err)
	}
	r.t.Cleanup(func() { db.Close() })
	return db
}

// newP5Room builds a room with one person, two agents and a fake host (a
// service session), and seeds one private mail for an agent and one for the
// person. A room whose migration has no system member keeps seedErr and the
// cases fail with it.
func newP5Room(t *testing.T) *p5Room {
	t.Helper()
	f := newFixture(t)
	f.up()
	r := &p5Room{t: t, f: f, mails: map[string]p5Mail{}}
	r.humanID = f.humanID(f.sender())
	aID := f.enroll("p5-a", "p5-a")
	bID := f.enroll("p5-b", "p5-b")
	f.down()
	r.seed(aID, bID)
	f.up()
	r.human = f.sender()
	r.operator = f.operator()
	ca, cb := f.connect("p5-a", "p5-a", nil), f.connect("p5-b", "p5-b", nil)
	if ca.Handle == "" || cb.Handle == "" {
		t.Fatalf("P5_SETUP_FAILURE: agent bootstrap after restart: %d %s / %d %s", ca.Result.Status, ca.Result.Body, cb.Result.Status, cb.Result.Body)
	}
	r.a, r.b = p4Actor{aID, "p5-a", ca.Handle}, p4Actor{bID, "p5-b", cb.Handle}
	r.host = f.installFakeHost("fu.host", "Fixture Host")
	return r
}

func (r *p5Room) seed(agentID, otherID string) {
	t := r.t
	db := r.db(false)
	defer db.Close()
	if err := db.QueryRow("SELECT member_id FROM members WHERE kind = 'system'").Scan(&r.teamup); err != nil || r.teamup == "" {
		r.seedErr = "R-16: the migrated room has no member of kind 'system' (Teamup): " + fmt.Sprint(err)
		return
	}
	now := time.Now().UnixMicro()
	for _, owner := range []struct{ name, id string }{{"agent", agentID}, {"human", r.humanID}} {
		m := p5Mail{name: owner.name, messageID: p5ID("msg_"), channelID: p5ID("chn_"), token: "p5-secret-" + owner.name + "-" + p5ID("")[:12], ownerID: owner.id}
		tx, err := db.Begin()
		if err != nil {
			t.Fatalf("P5_SETUP_FAILURE: begin: %v", err)
		}
		var seq int64
		steps := []struct {
			what string
			sql  string
			args []any
		}{
			{"channel", `INSERT INTO channels(channel_id, name, is_global, status, revision, created_at_us, updated_at_us, kind, private_member_id) VALUES (?, ?, 0, 'active', 1, ?, ?, 'private_mail', ?)`,
				[]any{m.channelID, "private-" + owner.name, now, now, owner.id}},
			{"cohort row", `INSERT INTO channel_cohort_members(channel_id, member_id, added_at_us) VALUES (?, ?, ?)`, []any{m.channelID, owner.id, now}},
		}
		for _, s := range steps {
			if _, err := tx.Exec(s.sql, s.args...); err != nil {
				_ = tx.Rollback()
				r.seedErr = fmt.Sprintf("seeding the %s of the private_mail channel for the %s: %v", s.what, owner.name, err)
				return
			}
		}
		if err := tx.QueryRow("SELECT next FROM project_sequence WHERE singleton = 1").Scan(&seq); err != nil {
			t.Fatalf("P5_SETUP_FAILURE: project_sequence: %v", err)
		}
		more := []struct {
			what string
			sql  string
			args []any
		}{
			{"sequence", `UPDATE project_sequence SET next = next + 1 WHERE singleton = 1`, nil},
			{"event", `INSERT INTO durable_events(sequence, event_id, event_type, schema_version, committed_at_us, actor_role, actor_member_id, affected_entity_type, affected_entity_id, operation, payload_json, target_member_id)
				VALUES (?, ?, 'message.accepted', 1, ?, 'system', NULL, 'message', ?, 'message.create', ?, ?)`,
				[]any{seq, p5ID("evt_"), now, m.messageID, `{"recipient_member_ids":["` + owner.id + `"]}`, owner.id}},
			{"message", `INSERT INTO messages(message_id, accepted_sequence, sender_member_id, channel_id, content_format, content_text, priority, created_at_us) VALUES (?, ?, ?, ?, 'text/plain', ?, 'normal', ?)`,
				[]any{m.messageID, seq, r.teamup, m.channelID, "Reply owed: " + m.token, now}},
			{"recipient", `INSERT INTO message_recipients(message_id, recipient_member_id, accepted_sequence) VALUES (?, ?, ?)`, []any{m.messageID, owner.id, seq}},
		}
		for _, s := range more {
			if _, err := tx.Exec(s.sql, s.args...); err != nil {
				_ = tx.Rollback()
				r.seedErr = fmt.Sprintf("seeding the %s of the private mail for the %s: %v", s.what, owner.name, err)
				return
			}
		}
		if err := tx.Commit(); err != nil {
			t.Fatalf("P5_SETUP_FAILURE: commit: %v", err)
		}
		r.mails[owner.name] = m
	}
}

// require stops a case at the seed when the build has no private mail yet.
func (r *p5Room) require() {
	r.t.Helper()
	if r.seedErr != "" {
		r.t.Fatalf("P5_PRODUCT_FAILURE: %s", r.seedErr)
	}
}

// --- viewers -----------------------------------------------------------------

func (r *p5Room) session(name, handle, id string) p5Viewer {
	v := p5Viewer{name: name, id: id}
	v.get = func(method, path string, body any) (int, string) {
		res := r.f.do(method, path, handle, body)
		return res.Status, string(res.Body)
	}
	v.events = func(marker string) string {
		l := r.f.openLedger(handle, 0)
		r.f.waitFor(actionTimeout, func() bool { return strings.Contains(l.text(), marker) }, name+"'s stream to deliver the marker message")
		time.Sleep(300 * time.Millisecond)
		out := l.text()
		l.stop()
		return out
	}
	return v
}

func (r *p5Room) serviceViewer() p5Viewer {
	v := p5Viewer{name: "service (room.read)", service: true}
	v.get = func(method, path string, body any) (int, string) {
		rep := r.host.call(method, path, body)
		return rep.Status, rep.Body
	}
	v.events = func(marker string) string {
		h := r.host
		h.n++
		name := fmt.Sprintf("p5-ev-%d-%d", time.Now().UnixNano(), h.n)
		enc, _ := json.Marshal(map[string]any{"name": name, "kind": "events", "count": 3000})
		tmp := filepath.Join(h.dir, "cmd", name+".tmp")
		if err := os.WriteFile(tmp, enc, 0o600); err != nil {
			r.t.Fatal(err)
		}
		if err := os.Rename(tmp, filepath.Join(h.dir, "cmd", name+".json")); err != nil {
			r.t.Fatal(err)
		}
		out := filepath.Join(h.dir, "out", name+".json")
		var reply struct {
			Frames string `json:"frames"`
		}
		r.f.waitFor(actionTimeout+10*time.Second, func() bool {
			data, err := os.ReadFile(out)
			return err == nil && json.Unmarshal(data, &reply) == nil
		}, "the fake host's event frames")
		return reply.Frames
	}
	return v
}

func (r *p5Room) anonymous() p5Viewer {
	return p5Viewer{name: "no session", get: func(method, path string, body any) (int, string) {
		res := r.f.do(method, path, "", body)
		return res.Status, string(res.Body)
	}}
}

func errCode(body string) (code, message string) {
	var e struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal([]byte(body), &e)
	return e.Error.Code, e.Error.Message
}

// --- probes ------------------------------------------------------------------

func leaks(body string, m p5Mail) []string {
	var found []string
	for _, n := range m.needles() {
		if strings.Contains(body, n) {
			found = append(found, n)
		}
	}
	return found
}

// ownerSees is the member's side of the table: the paths a member reads its own
// message through all show it. channelListed covers the channel list and the
// channel itself (R-19: a private channel appears for its member only).
func (r *p5Room) ownerSees(owner p5Viewer, m p5Mail, wantKind string) {
	t := r.t
	t.Helper()
	status, body := owner.get(http.MethodGet, "/v1/messages/"+m.messageID, nil)
	if status != http.StatusOK || !strings.Contains(body, m.token) {
		t.Errorf("R-20 %s reads its own message by ID: want 200 with the text, got %d %s", owner.name, status, body)
	}
	for _, q := range []string{"", "?channel_id=" + m.channelID, "?q=" + url.QueryEscape(m.token), "?recipient_member_id=" + m.ownerID} {
		status, body = owner.get(http.MethodGet, "/v1/messages"+q, nil)
		if status != http.StatusOK || !strings.Contains(body, m.messageID) {
			t.Errorf("R-20 %s lists its own message (GET /v1/messages%s): want 200 listing it, got %d %.300s", owner.name, q, status, body)
		}
	}
	status, body = owner.get(http.MethodGet, "/v1/channels", nil)
	if status != http.StatusOK || !strings.Contains(body, m.channelID) {
		t.Errorf("R-19 %s's channel list shows its own channel %s: got %d %.300s", owner.name, m.channelID, status, body)
	}
	status, body = owner.get(http.MethodGet, "/v1/channels/"+m.channelID, nil)
	if status != http.StatusOK {
		t.Errorf("R-19 %s reads its own channel: want 200, got %d %s", owner.name, status, body)
	} else {
		var ch map[string]any
		_ = json.Unmarshal([]byte(body), &ch)
		if wantKind != "" && ch["kind"] != wantKind {
			t.Errorf("R-33 the channel's kind is %q for its member: %s", wantKind, body)
		}
	}
	status, body = owner.get(http.MethodGet, "/v1/messages/"+m.messageID+"/reactions", nil)
	if status != http.StatusOK {
		t.Errorf("R-20 %s lists reactions of its own message: want 200, got %d %s", owner.name, status, body)
	}
}

// hiddenFrom is every other viewer's side: no read path shows the message, its
// text or its channel, and a read by ID is 404 not_found `resource was not
// found` on every path (never 403: existence isn't revealed).
func (r *p5Room) hiddenFrom(v p5Viewer, m p5Mail) {
	t := r.t
	t.Helper()
	exact := func(what, method, path string, body any) {
		t.Helper()
		status, got := v.get(method, path, body)
		code, message := errCode(got)
		if status != http.StatusNotFound || code != "not_found" || message != "resource was not found" {
			t.Errorf("R-20 %s: %s %s (%s): want 404 not_found `resource was not found`, got %d %.300s", v.name, method, path, what, status, got)
		}
		if l := leaks(got, m); len(l) > 0 {
			t.Errorf("R-20 %s: %s %s leaks %v: %.300s", v.name, method, path, l, got)
		}
	}
	exact("message by ID", http.MethodGet, "/v1/messages/"+m.messageID, nil)
	exact("channel by ID", http.MethodGet, "/v1/channels/"+m.channelID, nil)
	exact("channel cohort", http.MethodGet, "/v1/channels/"+m.channelID+"/cohort", nil)
	exact("channel instructions", http.MethodGet, "/v1/channels/"+m.channelID+"/instructions", nil)
	exact("reactions of the message", http.MethodGet, "/v1/messages/"+m.messageID+"/reactions", nil)
	noLeak := func(what, path string) {
		t.Helper()
		status, got := v.get(http.MethodGet, path, nil)
		if status >= 500 {
			t.Errorf("R-20 %s: GET %s (%s) failed: %d %.300s", v.name, path, what, status, got)
		}
		if l := leaks(got, m); len(l) > 0 {
			t.Errorf("R-20 %s: GET %s (%s) leaks %v: %d %.400s", v.name, path, what, l, status, got)
		}
	}
	noLeak("message list", "/v1/messages")
	noLeak("list by channel", "/v1/messages?channel_id="+m.channelID)
	noLeak("search by text", "/v1/messages?q="+url.QueryEscape(m.token))
	noLeak("list by recipient", "/v1/messages?recipient_member_id="+m.ownerID)
	noLeak("list by sender", "/v1/messages?sender_member_id="+r.teamup)
	noLeak("list involving the member", "/v1/messages?involving_member_id="+m.ownerID)
	noLeak("channel list", "/v1/channels")
	noLeak("snapshot", "/v1/snapshot")
	noLeak("attachments", "/v1/attachments")
	noLeak("the member's own messages", "/v1/members/"+m.ownerID+"/messages")
	noLeak("the member's message summary", "/v1/members/"+m.ownerID+"/messages:summary")
	noLeak("the member's question batches", "/v1/members/"+m.ownerID+"/question-batches")
	// Write paths answer the same 404 (interface p5.yaml, errors.hidden).
	// A service has no room write credentials: authentication comes first and
	// is unchanged, so its writes are 401 (Alice, dev-notes d66a04f).
	write := exact
	if v.service {
		write = func(what, method, path string, body any) {
			t.Helper()
			status, got := v.get(method, path, body)
			if status != http.StatusUnauthorized || len(leaks(got, m)) > 0 {
				t.Errorf("R-20 %s: %s %s (%s): want 401 and no content, got %d %.300s", v.name, method, path, what, status, got)
			}
		}
	}
	write("add a reaction", http.MethodPost, "/v1/messages/"+m.messageID+"/reactions", map[string]any{"emoji": "👍"})
	write("post into the channel", http.MethodPost, "/v1/messages", map[string]any{
		"channel_id": m.channelID, "recipient_member_ids": []string{m.ownerID}, "priority": "normal",
		"content": map[string]any{"format": "text/plain", "text": "p5 intruder"}})
}

// marker sends a message every agent and the person can see and returns its ID,
// so a stream that has replayed from sequence 0 is known to be complete when
// the ID shows up.
func (r *p5Room) marker() string {
	r.t.Helper()
	ch := r.f.channelID(r.human)
	return r.f.p4Send(r.human, ch, []string{r.a.id, r.b.id}, "p5 marker", "normal")
}

// --- cases -------------------------------------------------------------------

// R-20 table, every viewer class but services: for each read path the owner
// sees the private mail and nobody else does. C-6.
func TestP5C6PrivateMailIsolation(t *testing.T) {
	r := newP5Room(t)
	r.require()
	agentMail, humanMail := r.mails["agent"], r.mails["human"]
	agentOwner := r.session("agent member", r.a.handle, r.a.id)
	humanOwner := r.session("person (operator session acting as the member)", r.human, r.humanID)
	otherAgent := r.session("another agent", r.b.handle, r.b.id)
	operator := r.session("operator session not acting as a member", r.operator, "")

	// The owner reads it, and its sender label is Teamup (R-16).
	r.ownerSees(agentOwner, agentMail, "private_mail")
	r.ownerSees(humanOwner, humanMail, "private_mail")
	for _, c := range []struct {
		v p5Viewer
		m p5Mail
	}{{agentOwner, agentMail}, {humanOwner, humanMail}} {
		_, body := c.v.get(http.MethodGet, "/v1/messages/"+c.m.messageID, nil)
		if !strings.Contains(body, `"sender_label":"Teamup"`) && !strings.Contains(body, `"sender_label": "Teamup"`) {
			t.Errorf("R-16 the private mail carries sender_label `Teamup` for %s: %.400s", c.v.name, body)
		}
	}
	// Nobody else does: an agent never reads another's mail, nor the person's;
	// the person never reads an agent's mail, neither as a member nor as a raw
	// operator session; an operator not acting as a member reads neither.
	for _, c := range []struct {
		v p5Viewer
		m p5Mail
	}{
		{otherAgent, agentMail}, {otherAgent, humanMail},
		{humanOwner, agentMail},
		{agentOwner, humanMail},
		{operator, agentMail}, {operator, humanMail},
	} {
		r.hiddenFrom(c.v, c.m)
	}
	// No session: 401 on the read by ID, never a body.
	anon := r.anonymous()
	for _, m := range []p5Mail{agentMail, humanMail} {
		status, body := anon.get(http.MethodGet, "/v1/messages/"+m.messageID, nil)
		if status != http.StatusUnauthorized || len(leaks(body, m)) > 0 {
			t.Errorf("R-20 no session reads a private mail: want 401 and no content, got %d %.200s", status, body)
		}
	}
	// Events (R-21): only the member's own stream carries its mail.
	marker := r.marker()
	for _, c := range []struct {
		v       p5Viewer
		hidden  []p5Mail
		visible *p5Mail
	}{
		{agentOwner, []p5Mail{humanMail}, &agentMail},
		{humanOwner, []p5Mail{agentMail}, &humanMail},
		{otherAgent, []p5Mail{agentMail, humanMail}, nil},
		{operator, []p5Mail{agentMail, humanMail}, nil},
	} {
		frames := c.v.events(marker)
		for _, m := range c.hidden {
			if l := leaks(frames, m); len(l) > 0 {
				t.Errorf("R-21 %s's stream carries %v of the %s's private mail:\n%.1500s", c.v.name, l, m.name, frames)
			}
		}
		if c.visible != nil && !strings.Contains(frames, c.visible.messageID) {
			t.Errorf("R-21 %s's own stream carries message.accepted for its private mail %s:\n%.1500s", c.v.name, c.visible.messageID, frames)
		}
	}
}

// C-15: a service holding room.read reads no private mail through any read
// path, nor its event stream.
func TestP5C15ServicesCannotSeePrivateMail(t *testing.T) {
	r := newP5Room(t)
	r.require()
	svc := r.serviceViewer()
	for _, m := range []p5Mail{r.mails["agent"], r.mails["human"]} {
		r.hiddenFrom(svc, m)
	}
	marker := r.marker()
	frames := svc.events(marker)
	if !strings.Contains(frames, "event:") {
		t.Fatalf("P5_SETUP_FAILURE: the service's stream delivered no frames at all, so a hidden private mail proves nothing:\n%.500s", frames)
	}
	for _, m := range []p5Mail{r.mails["agent"], r.mails["human"]} {
		if l := leaks(frames, m); len(l) > 0 {
			t.Errorf("R-21 the service's event stream carries %v of the %s's private mail:\n%.1500s", l, m.name, frames)
		}
	}
}

// R-19: a private channel can't be changed, joined or written to by anyone
// else; the owner's own post is refused too (the only content is Teamup mail).
func TestP5R19PrivateChannelCannotBeChangedOrPostedTo(t *testing.T) {
	r := newP5Room(t)
	r.require()
	m := r.mails["agent"]
	agentOwner := r.session("agent member", r.a.handle, r.a.id)
	// The owner posting into its own private channel: 409 teamup_mail.
	status, body := agentOwner.get(http.MethodPost, "/v1/messages", map[string]any{
		"channel_id": m.channelID, "recipient_member_ids": []string{r.a.id}, "priority": "normal",
		"content": map[string]any{"format": "text/plain", "text": "p5 owner post"}})
	code, message := errCode(body)
	if status != http.StatusConflict || code != "teamup_mail" || message != "Messages from Teamup can't be answered." {
		t.Errorf("R-19 the owner posts into its private channel: want 409 teamup_mail `Messages from Teamup can't be answered.`, got %d %s", status, body)
	}
	// Anyone else changing it: 404 not_found, and the rows are unchanged.
	for _, v := range []p5Viewer{r.session("another agent", r.b.handle, r.b.id), r.session("person", r.human, r.humanID), r.session("operator session not acting as a member", r.operator, ""), r.serviceViewer()} {
		for _, c := range []struct {
			what, method, path string
			body               any
		}{
			{"rename", http.MethodPatch, "/v1/channels/" + m.channelID, map[string]any{"expected_revision": 1, "name": "p5-renamed"}},
			{"archive", http.MethodPost, "/v1/channels/" + m.channelID + ":archive", map[string]any{"expected_revision": 1}},
			{"set the cohort", http.MethodPut, "/v1/channels/" + m.channelID + "/cohort", map[string]any{"expected_revision": 1, "member_ids": []string{r.b.id}}},
			{"set instructions", http.MethodPut, "/v1/channels/" + m.channelID + "/instructions", map[string]any{"expected_revision": 0, "text": "p5"}},
		} {
			status, body := v.get(c.method, c.path, c.body)
			code, message := errCode(body)
			if v.service {
				if status != http.StatusUnauthorized {
					t.Errorf("R-19 %s: %s a private channel: a service has no room write credentials, want 401, got %d %.300s", v.name, c.what, status, body)
				}
			} else if status != http.StatusNotFound || code != "not_found" || message != "resource was not found" {
				t.Errorf("R-19 %s: %s a private channel: want 404 not_found `resource was not found`, got %d %.300s", v.name, c.what, status, body)
			}
		}
	}
	db := r.copyDB()
	var name, status2 string
	var cohort int
	if err := db.QueryRow("SELECT name, status FROM channels WHERE channel_id = ?", m.channelID).Scan(&name, &status2); err != nil || name != "private-agent" || status2 != "active" {
		t.Errorf("R-19 the private channel is unchanged: name=%q status=%q err=%v", name, status2, err)
	}
	if err := db.QueryRow("SELECT count(*) FROM channel_cohort_members WHERE channel_id = ?", m.channelID).Scan(&cohort); err != nil || cohort != 1 {
		t.Errorf("R-19 the private channel holds exactly its member: %d cohort rows, err=%v", cohort, err)
	}
	// Nobody makes one by hand.
	var before, after int
	_ = db.QueryRow("SELECT count(*) FROM channels WHERE kind = 'private_mail'").Scan(&before)
	human := r.session("person", r.human, r.humanID)
	if status, body := human.get(http.MethodPost, "/v1/channels", map[string]any{"name": "p5-by-hand", "kind": "private_mail", "private_member_id": r.b.id}); status < 400 || status >= 500 {
		t.Errorf("R-19 creating a private_mail channel by hand is refused (4xx), got %d %s", status, body)
	}
	db2 := r.copyDB()
	_ = db2.QueryRow("SELECT count(*) FROM channels WHERE kind = 'private_mail'").Scan(&after)
	if before != 2 || after != before {
		t.Errorf("R-19 private_mail channels: want 2 before and after the attempt, got %d and %d", before, after)
	}
	// At most one per member (the unique index on private_member_id).
	rw := r.db(false)
	defer rw.Close()
	now := time.Now().UnixMicro()
	if _, err := rw.Exec(`INSERT INTO channels(channel_id, name, is_global, status, revision, created_at_us, updated_at_us, kind, private_member_id) VALUES (?, 'private-second', 0, 'active', 1, ?, ?, 'private_mail', ?)`, p5ID("chn_"), now, now, r.a.id); err == nil {
		t.Errorf("R-19 a second private_mail channel for the same member is refused by the schema, but the insert succeeded")
	}
}

// C-16 and the R-16 migration shape: Teamup exists once, as kind system, and no
// reader, picker, mention, cohort or recipient list shows it.
func TestP5C16TeamupIsHidden(t *testing.T) {
	r := newP5Room(t)
	r.require()
	db := r.copyDB()
	var n int
	var name, status string
	if err := db.QueryRow("SELECT count(*) FROM members WHERE kind = 'system'").Scan(&n); err != nil || n != 1 {
		t.Fatalf("R-16 the migration creates the system member once: %d rows, err=%v", n, err)
	}
	if err := db.QueryRow("SELECT display_name, status FROM members WHERE member_id = ?", r.teamup).Scan(&name, &status); err != nil || name != "Teamup" || status != "active" {
		t.Errorf("R-16 the system member is named `Teamup` and active: name=%q status=%q err=%v", name, status, err)
	}
	rows, err := db.Query("PRAGMA foreign_key_check")
	if err != nil {
		t.Fatal(err)
	}
	if rows.Next() {
		t.Errorf("R-16 foreign_key_check is empty after the members rebuild")
	}
	rows.Close()
	var agents, humans int
	_ = db.QueryRow("SELECT count(*) FROM members WHERE kind = 'agent'").Scan(&agents)
	_ = db.QueryRow("SELECT count(*) FROM members WHERE kind = 'human'").Scan(&humans)
	if agents != 2 || humans != 1 {
		t.Errorf("the members rebuild keeps the other members: %d agents and %d humans, want 2 and 1", agents, humans)
	}

	viewers := []p5Viewer{
		r.session("person", r.human, r.humanID),
		r.session("operator session not acting as a member", r.operator, ""),
		r.session("agent", r.a.handle, r.a.id),
		r.serviceViewer(),
	}
	global := r.f.channelID(r.human)
	for _, v := range viewers {
		for _, path := range []string{"/v1/members", "/v1/snapshot", "/v1/channels/" + global + "/cohort"} {
			status, body := v.get(http.MethodGet, path, nil)
			if status >= 500 || strings.Contains(body, r.teamup) || strings.Contains(body, `"Teamup"`) || strings.Contains(body, `"system"`) {
				t.Errorf("R-16 %s: GET %s must not show Teamup (id, name or kind system): %d %.400s", v.name, path, status, body)
			}
		}
		if status, body := v.get(http.MethodGet, "/v1/members", nil); status == http.StatusOK {
			var list struct {
				Members []memberView `json:"members"`
			}
			if json.Unmarshal([]byte(body), &list) == nil && len(list.Members) != 3 {
				t.Errorf("R-16 %s: the member list holds the person and two agents only (presence counts): got %d members", v.name, len(list.Members))
			}
		}
		status, body := v.get(http.MethodGet, "/v1/members/"+r.teamup, nil)
		if status != http.StatusNotFound {
			t.Errorf("R-16 %s: GET /v1/members/<Teamup> is 404, got %d %.200s", v.name, status, body)
		}
	}
	// It can't be messaged, mentioned or added to a channel; nothing is written.
	human := r.session("person", r.human, r.humanID)
	if status, body := human.get(http.MethodPost, "/v1/messages", map[string]any{
		"channel_id": global, "recipient_member_ids": []string{r.teamup}, "priority": "normal",
		"content": map[string]any{"format": "text/plain", "text": "p5 to Teamup"}}); status < 400 || status >= 500 {
		t.Errorf("R-16 a message to Teamup is refused (4xx), got %d %s", status, body)
	}
	if status, body := human.get(http.MethodPost, "/v1/messages", map[string]any{
		"channel_id": global, "recipient_member_ids": []string{r.a.id}, "priority": "normal",
		"content":  map[string]any{"format": "text/plain", "text": "p5 mentions Teamup"},
		"mentions": []any{map[string]any{"member_id": r.teamup}}}); status < 400 || status >= 500 {
		t.Errorf("R-16 a mention of Teamup is refused (4xx), got %d %s", status, body)
	}
	_, chBody := human.get(http.MethodGet, "/v1/channels/"+global, nil)
	var ch struct {
		Revision int `json:"revision"`
	}
	_ = json.Unmarshal([]byte(chBody), &ch)
	if status, body := human.get(http.MethodPut, "/v1/channels/"+global+"/cohort", map[string]any{"expected_revision": ch.Revision, "member_ids": []string{r.teamup}}); status < 400 || status >= 500 {
		t.Errorf("R-16 adding Teamup to a channel's cohort is refused (4xx), got %d %s", status, body)
	}
	db2 := r.copyDB()
	var written int
	_ = db2.QueryRow("SELECT (SELECT count(*) FROM message_recipients WHERE recipient_member_id = ?) + (SELECT count(*) FROM channel_cohort_members WHERE member_id = ? AND channel_id = ?) + (SELECT count(*) FROM message_mentions WHERE mentioned_member_id = ?)", r.teamup, r.teamup, global, r.teamup).Scan(&written)
	if written != 0 {
		t.Errorf("R-16 the refused attempts wrote %d rows naming Teamup", written)
	}
}

// R-33: Channel gains `kind`; an ordinary channel reports `room`.
func TestP5R33RoomChannelReportsKind(t *testing.T) {
	f, h := p4Room(t)
	global := f.channelID(h)
	res := f.do(http.MethodGet, "/v1/channels/"+global, h, nil)
	var ch map[string]any
	res.decode(t, &ch)
	if res.Status != http.StatusOK || ch["kind"] != "room" {
		t.Errorf("R-33 an ordinary channel reports kind `room`: %d %s", res.Status, res.Body)
	}
}

// Control: the member-side probes on an ordinary message. This passes on a
// build with no private mail, so each "the member sees it" oracle above is
// reachable; it asserts nothing about P5.
func TestP5ProbeControl(t *testing.T) {
	f := newFixture(t)
	f.up()
	r := &p5Room{t: t, f: f, mails: map[string]p5Mail{}}
	r.human = f.sender()
	r.humanID = f.humanID(r.human)
	r.a = f.p4Actor("p5-a")
	global := f.channelID(r.human)
	token := "p5-control-" + p5ID("")[:10]
	id := f.p4Send(r.human, global, []string{r.a.id}, token, "normal")
	m := p5Mail{name: "control", messageID: id, channelID: global, token: token, ownerID: r.a.id}
	owner := r.session("agent member", r.a.handle, r.a.id)
	r.ownerSees(owner, m, "")
	// The stream carries the message to its recipient.
	frames := owner.events(id)
	if !strings.Contains(frames, id) {
		t.Errorf("control: the recipient's stream carries the message:\n%.800s", frames)
	}
}
