//go:build acceptance && workerhost

package followup

// Verify that only the intended caller can read private mail, that service
// callers cannot see it, and that the Teamup sender stays hidden.
//
// The fixture seeds private mail directly:
// the server is stopped, one private_mail channel with one message from the
// system member is written for an agent and one for the person, and the server
// is started again. The rows follow the contract's Data section (channels.kind,
// channels.private_member_id, members.kind 'system') and the room's own schema
// for messages, recipients, the cohort row and the message.accepted event
// (target_member_id = the channel's member). The system member's ID is
// read from the migrated database, so the fixture uses the ID seeded by the migration.
//
// TestPrivateMailProbeControl runs the same positive probes on an ordinary room-channel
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

const privateMailAlphabet = "0123456789abcdefghjkmnpqrstvwxyz"

func privateMailID(prefix string) string {
	raw := make([]byte, 25)
	if _, err := rand.Read(raw); err != nil {
		panic(err)
	}
	var b strings.Builder
	b.WriteString(prefix)
	for _, c := range raw {
		b.WriteByte(privateMailAlphabet[int(c)%32])
	}
	b.WriteByte('0') // the 26th character carries two stray bits: always '0'
	return b.String()
}

// privateMailMail is one message under test and who may read it.
type privateMailMail struct {
	name      string
	messageID string
	channelID string
	token     string // unique text inside the message
	ownerID   string
}

func (m privateMailMail) needles() []string { return []string{m.messageID, m.token, m.channelID} }

type privateMailViewer struct {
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

type privateMailRoom struct {
	t        *testing.T
	f        *fixture
	human    string // operator session attached as the person
	operator string // operator session not acting as a member
	humanID  string
	a, b     liveActor
	host     *fakeHost
	teamup   string
	mails    map[string]privateMailMail // "agent", "human"
	seedErr  string
}

func (r *privateMailRoom) db(readOnly bool) *sql.DB {
	r.t.Helper()
	path := filepath.Join(r.f.teamup(), "data", "room.sqlite3")
	dsn := (&url.URL{Scheme: "file", Path: path, RawQuery: "_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		r.t.Fatalf("SETUP_FAILURE: open room database: %v", err)
	}
	return db
}

// copyDB is a consistent standalone copy of the running room's database.
func (r *privateMailRoom) copyDB() *sql.DB {
	r.t.Helper()
	live := r.db(true)
	defer live.Close()
	copyPath := filepath.Join(r.f.root, fmt.Sprintf("copy-private-mail-%d.sqlite3", time.Now().UnixNano()))
	if _, err := live.Exec("VACUUM INTO ?", copyPath); err != nil {
		r.t.Fatalf("SETUP_FAILURE: VACUUM INTO: %v", err)
	}
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: copyPath, RawQuery: "mode=ro"}).String())
	if err != nil {
		r.t.Fatalf("SETUP_FAILURE: open copy: %v", err)
	}
	r.t.Cleanup(func() { db.Close() })
	return db
}

// newPrivateMailRoom builds a room with one person, two agents and a fake host (a
// service session), and seeds one private mail for an agent and one for the
// person. A room whose migration has no system member keeps seedErr and the
// cases fail with it.
func newPrivateMailRoom(t *testing.T) *privateMailRoom {
	t.Helper()
	f := newFixture(t)
	f.up()
	r := &privateMailRoom{t: t, f: f, mails: map[string]privateMailMail{}}
	r.humanID = f.humanID(f.sender())
	aID := f.enroll("mail-sender", "mail-sender")
	bID := f.enroll("mail-recipient", "mail-recipient")
	f.down()
	r.seed(aID, bID)
	f.up()
	r.human = f.sender()
	r.operator = f.operator()
	ca, cb := f.connect("mail-sender", "mail-sender", nil), f.connect("mail-recipient", "mail-recipient", nil)
	if ca.Handle == "" || cb.Handle == "" {
		t.Fatalf("SETUP_FAILURE: agent bootstrap after restart: %d %s / %d %s", ca.Result.Status, ca.Result.Body, cb.Result.Status, cb.Result.Body)
	}
	r.a, r.b = liveActor{aID, "mail-sender", ca.Handle}, liveActor{bID, "mail-recipient", cb.Handle}
	r.host = f.installFakeHost("fu.host", "Fixture Host")
	return r
}

func (r *privateMailRoom) seed(agentID, otherID string) {
	t := r.t
	db := r.db(false)
	defer db.Close()
	if err := db.QueryRow("SELECT member_id FROM members WHERE kind = 'system'").Scan(&r.teamup); err != nil || r.teamup == "" {
		r.seedErr = "the migrated room has no member of kind 'system' (Teamup): " + fmt.Sprint(err)
		return
	}
	now := time.Now().UnixMicro()
	for _, owner := range []struct{ name, id string }{{"agent", agentID}, {"human", r.humanID}} {
		m := privateMailMail{name: owner.name, messageID: privateMailID("msg_"), channelID: privateMailID("chn_"), token: "private-mail-" + owner.name + "-" + privateMailID("")[:12], ownerID: owner.id}
		tx, err := db.Begin()
		if err != nil {
			t.Fatalf("SETUP_FAILURE: begin: %v", err)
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
			t.Fatalf("SETUP_FAILURE: project_sequence: %v", err)
		}
		more := []struct {
			what string
			sql  string
			args []any
		}{
			{"sequence", `UPDATE project_sequence SET next = next + 1 WHERE singleton = 1`, nil},
			{"event", `INSERT INTO durable_events(sequence, event_id, event_type, schema_version, committed_at_us, actor_role, actor_member_id, affected_entity_type, affected_entity_id, operation, payload_json, target_member_id)
				VALUES (?, ?, 'message.accepted', 1, ?, 'system', NULL, 'message', ?, 'message.create', ?, ?)`,
				[]any{seq, privateMailID("evt_"), now, m.messageID, `{"recipient_member_ids":["` + owner.id + `"]}`, owner.id}},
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
			t.Fatalf("SETUP_FAILURE: commit: %v", err)
		}
		r.mails[owner.name] = m
	}
}

// require stops a case at the seed when the build has no private mail yet.
func (r *privateMailRoom) require() {
	r.t.Helper()
	if r.seedErr != "" {
		r.t.Fatalf("PRODUCT_FAILURE: %s", r.seedErr)
	}
}

// --- viewers -----------------------------------------------------------------

func (r *privateMailRoom) session(name, handle, id string) privateMailViewer {
	v := privateMailViewer{name: name, id: id}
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

func (r *privateMailRoom) serviceViewer() privateMailViewer {
	v := privateMailViewer{name: "service (room.read)", service: true}
	v.get = func(method, path string, body any) (int, string) {
		rep := r.host.call(method, path, body)
		return rep.Status, rep.Body
	}
	v.events = func(marker string) string {
		h := r.host
		h.n++
		name := fmt.Sprintf("private-event-%d-%d", time.Now().UnixNano(), h.n)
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

func (r *privateMailRoom) anonymous() privateMailViewer {
	return privateMailViewer{name: "no session", get: func(method, path string, body any) (int, string) {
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

func leaks(body string, m privateMailMail) []string {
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
// channel itself.
func (r *privateMailRoom) ownerSees(owner privateMailViewer, m privateMailMail, wantKind string) {
	t := r.t
	t.Helper()
	status, body := owner.get(http.MethodGet, "/v1/messages/"+m.messageID, nil)
	if status != http.StatusOK || !strings.Contains(body, m.token) {
		t.Errorf("%s reads its own message by ID: want 200 with the text, got %d %s", owner.name, status, body)
	}
	for _, q := range []string{"", "?channel_id=" + m.channelID, "?q=" + url.QueryEscape(m.token), "?recipient_member_id=" + m.ownerID} {
		status, body = owner.get(http.MethodGet, "/v1/messages"+q, nil)
		if status != http.StatusOK || !strings.Contains(body, m.messageID) {
			t.Errorf("%s lists its own message (GET /v1/messages%s): want 200 listing it, got %d %.300s", owner.name, q, status, body)
		}
	}
	status, body = owner.get(http.MethodGet, "/v1/channels", nil)
	if status != http.StatusOK || !strings.Contains(body, m.channelID) {
		t.Errorf("%s's channel list shows its own channel %s: got %d %.300s", owner.name, m.channelID, status, body)
	}
	status, body = owner.get(http.MethodGet, "/v1/channels/"+m.channelID, nil)
	if status != http.StatusOK {
		t.Errorf("%s reads its own channel: want 200, got %d %s", owner.name, status, body)
	} else {
		var ch map[string]any
		_ = json.Unmarshal([]byte(body), &ch)
		if wantKind != "" && ch["kind"] != wantKind {
			t.Errorf("the channel's kind is %q for its member: %s", wantKind, body)
		}
	}
	status, body = owner.get(http.MethodGet, "/v1/messages/"+m.messageID+"/reactions", nil)
	if status != http.StatusOK {
		t.Errorf("%s lists reactions of its own message: want 200, got %d %s", owner.name, status, body)
	}
}

// hiddenFrom is every other viewer's side: no read path shows the message, its
// text or its channel, and a read by ID is 404 not_found `resource was not
// found` on every path (never 403: existence isn't revealed).
func (r *privateMailRoom) hiddenFrom(v privateMailViewer, m privateMailMail) {
	t := r.t
	t.Helper()
	exact := func(what, method, path string, body any) {
		t.Helper()
		status, got := v.get(method, path, body)
		code, message := errCode(got)
		if status != http.StatusNotFound || code != "not_found" || message != "resource was not found" {
			t.Errorf("%s: %s %s (%s): want 404 not_found `resource was not found`, got %d %.300s", v.name, method, path, what, status, got)
		}
		if l := leaks(got, m); len(l) > 0 {
			t.Errorf("%s: %s %s leaks %v: %.300s", v.name, method, path, l, got)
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
			t.Errorf("%s: GET %s (%s) failed: %d %.300s", v.name, path, what, status, got)
		}
		if l := leaks(got, m); len(l) > 0 {
			t.Errorf("%s: GET %s (%s) leaks %v: %d %.400s", v.name, path, what, l, status, got)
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
	// Write paths answer the same 404 with the hidden error.
	// A service has no room write credentials: authentication comes first and
	// is unchanged, so its writes are refused with 401.
	write := exact
	if v.service {
		write = func(what, method, path string, body any) {
			t.Helper()
			status, got := v.get(method, path, body)
			if status != http.StatusUnauthorized || len(leaks(got, m)) > 0 {
				t.Errorf("%s: %s %s (%s): want 401 and no content, got %d %.300s", v.name, method, path, what, status, got)
			}
		}
	}
	write("add a reaction", http.MethodPost, "/v1/messages/"+m.messageID+"/reactions", map[string]any{"emoji": "👍"})
	write("post into the channel", http.MethodPost, "/v1/messages", map[string]any{
		"channel_id": m.channelID, "recipient_member_ids": []string{m.ownerID}, "priority": "normal",
		"content": map[string]any{"format": "text/plain", "text": "intruder"}})
}

// marker sends a message every agent and the person can see and returns its ID,
// so a stream that has replayed from sequence 0 is known to be complete when
// the ID shows up.
func (r *privateMailRoom) marker() string {
	r.t.Helper()
	ch := r.f.channelID(r.human)
	return r.f.liveSend(r.human, ch, []string{r.a.id, r.b.id}, "marker", "normal")
}

// --- cases -------------------------------------------------------------------

// table, every viewer class but services: for each read path the owner
// Sees the private mail and nobody else does..
func TestPrivateMailIsolation(t *testing.T) {
	r := newPrivateMailRoom(t)
	r.require()
	agentMail, humanMail := r.mails["agent"], r.mails["human"]
	agentOwner := r.session("agent member", r.a.handle, r.a.id)
	humanOwner := r.session("person (operator session acting as the member)", r.human, r.humanID)
	otherAgent := r.session("another agent", r.b.handle, r.b.id)
	operator := r.session("operator session not acting as a member", r.operator, "")

	// The owner reads it, and its sender label is Teamup.
	r.ownerSees(agentOwner, agentMail, "private_mail")
	r.ownerSees(humanOwner, humanMail, "private_mail")
	for _, c := range []struct {
		v privateMailViewer
		m privateMailMail
	}{{agentOwner, agentMail}, {humanOwner, humanMail}} {
		_, body := c.v.get(http.MethodGet, "/v1/messages/"+c.m.messageID, nil)
		if !strings.Contains(body, `"sender_label":"Teamup"`) && !strings.Contains(body, `"sender_label": "Teamup"`) {
			t.Errorf("the private mail carries sender_label `Teamup` for %s: %.400s", c.v.name, body)
		}
	}
	// Nobody else does: an agent never reads another's mail, nor the person's;
	// the person never reads an agent's mail, neither as a member nor as a raw
	// operator session; an operator not acting as a member reads neither.
	for _, c := range []struct {
		v privateMailViewer
		m privateMailMail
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
	for _, m := range []privateMailMail{agentMail, humanMail} {
		status, body := anon.get(http.MethodGet, "/v1/messages/"+m.messageID, nil)
		if status != http.StatusUnauthorized || len(leaks(body, m)) > 0 {
			t.Errorf("no session reads a private mail: want 401 and no content, got %d %.200s", status, body)
		}
	}
	// Events: only the member's own stream carries its mail.
	marker := r.marker()
	for _, c := range []struct {
		v       privateMailViewer
		hidden  []privateMailMail
		visible *privateMailMail
	}{
		{agentOwner, []privateMailMail{humanMail}, &agentMail},
		{humanOwner, []privateMailMail{agentMail}, &humanMail},
		{otherAgent, []privateMailMail{agentMail, humanMail}, nil},
		{operator, []privateMailMail{agentMail, humanMail}, nil},
	} {
		frames := c.v.events(marker)
		for _, m := range c.hidden {
			if l := leaks(frames, m); len(l) > 0 {
				t.Errorf("%s's stream carries %v of the %s's private mail:\n%.1500s", c.v.name, l, m.name, frames)
			}
		}
		if c.visible != nil && !strings.Contains(frames, c.visible.messageID) {
			t.Errorf("%s's own stream carries message.accepted for its private mail %s:\n%.1500s", c.v.name, c.visible.messageID, frames)
		}
	}
}

// a service holding room.read reads no private mail through any read
// Path, nor its event stream.
func TestServicesCannotSeePrivateMail(t *testing.T) {
	r := newPrivateMailRoom(t)
	r.require()
	svc := r.serviceViewer()
	for _, m := range []privateMailMail{r.mails["agent"], r.mails["human"]} {
		r.hiddenFrom(svc, m)
	}
	marker := r.marker()
	frames := svc.events(marker)
	if !strings.Contains(frames, "event:") {
		t.Fatalf("SETUP_FAILURE: the service's stream delivered no frames at all, so a hidden private mail proves nothing:\n%.500s", frames)
	}
	for _, m := range []privateMailMail{r.mails["agent"], r.mails["human"]} {
		if l := leaks(frames, m); len(l) > 0 {
			t.Errorf("the service's event stream carries %v of the %s's private mail:\n%.1500s", l, m.name, frames)
		}
	}
}

// a private channel can't be changed, joined or written to by anyone
// Else; the owner's own post is refused too (the only content is Teamup mail).
func TestPrivateMailPrivateChannelCannotBeChangedOrPostedTo(t *testing.T) {
	r := newPrivateMailRoom(t)
	r.require()
	m := r.mails["agent"]
	agentOwner := r.session("agent member", r.a.handle, r.a.id)
	// The owner posting into its own private channel: 409 teamup_mail.
	status, body := agentOwner.get(http.MethodPost, "/v1/messages", map[string]any{
		"channel_id": m.channelID, "recipient_member_ids": []string{r.a.id}, "priority": "normal",
		"content": map[string]any{"format": "text/plain", "text": "owner post"}})
	code, message := errCode(body)
	if status != http.StatusConflict || code != "teamup_mail" || message != "Messages from Teamup can't be answered." {
		t.Errorf("the owner posts into its private channel: want 409 teamup_mail `Messages from Teamup can't be answered.`, got %d %s", status, body)
	}
	// Anyone else changing it: 404 not_found, and the rows are unchanged.
	for _, v := range []privateMailViewer{r.session("another agent", r.b.handle, r.b.id), r.session("person", r.human, r.humanID), r.session("operator session not acting as a member", r.operator, ""), r.serviceViewer()} {
		for _, c := range []struct {
			what, method, path string
			body               any
		}{
			{"rename", http.MethodPatch, "/v1/channels/" + m.channelID, map[string]any{"expected_revision": 1, "name": "renamed-private-channel"}},
			{"archive", http.MethodPost, "/v1/channels/" + m.channelID + ":archive", map[string]any{"expected_revision": 1}},
			{"set the cohort", http.MethodPut, "/v1/channels/" + m.channelID + "/cohort", map[string]any{"expected_revision": 1, "member_ids": []string{r.b.id}}},
			{"set instructions", http.MethodPut, "/v1/channels/" + m.channelID + "/instructions", map[string]any{"expected_revision": 0, "text": "rule"}},
		} {
			status, body := v.get(c.method, c.path, c.body)
			code, message := errCode(body)
			if v.service {
				if status != http.StatusUnauthorized {
					t.Errorf("%s: %s a private channel: a service has no room write credentials, want 401, got %d %.300s", v.name, c.what, status, body)
				}
			} else if status != http.StatusNotFound || code != "not_found" || message != "resource was not found" {
				t.Errorf("%s: %s a private channel: want 404 not_found `resource was not found`, got %d %.300s", v.name, c.what, status, body)
			}
		}
	}
	db := r.copyDB()
	var name, status2 string
	var cohort int
	if err := db.QueryRow("SELECT name, status FROM channels WHERE channel_id = ?", m.channelID).Scan(&name, &status2); err != nil || name != "private-agent" || status2 != "active" {
		t.Errorf("the private channel is unchanged: name=%q status=%q err=%v", name, status2, err)
	}
	if err := db.QueryRow("SELECT count(*) FROM channel_cohort_members WHERE channel_id = ?", m.channelID).Scan(&cohort); err != nil || cohort != 1 {
		t.Errorf("the private channel holds exactly its member: %d cohort rows, err=%v", cohort, err)
	}
	// Nobody makes one by hand.
	var before, after int
	_ = db.QueryRow("SELECT count(*) FROM channels WHERE kind = 'private_mail'").Scan(&before)
	human := r.session("person", r.human, r.humanID)
	if status, body := human.get(http.MethodPost, "/v1/channels", map[string]any{"name": "manual-private-channel", "kind": "private_mail", "private_member_id": r.b.id}); status < 400 || status >= 500 {
		t.Errorf("creating a private_mail channel by hand is refused (4xx), got %d %s", status, body)
	}
	db2 := r.copyDB()
	_ = db2.QueryRow("SELECT count(*) FROM channels WHERE kind = 'private_mail'").Scan(&after)
	if before != 2 || after != before {
		t.Errorf("private_mail channels: want 2 before and after the attempt, got %d and %d", before, after)
	}
	// At most one per member (the unique index on private_member_id).
	rw := r.db(false)
	defer rw.Close()
	now := time.Now().UnixMicro()
	if _, err := rw.Exec(`INSERT INTO channels(channel_id, name, is_global, status, revision, created_at_us, updated_at_us, kind, private_member_id) VALUES (?, 'private-second', 0, 'active', 1, ?, ?, 'private_mail', ?)`, privateMailID("chn_"), now, now, r.a.id); err == nil {
		t.Errorf("a second private_mail channel for the same member is refused by the schema, but the insert succeeded")
	}
}

// and the migration shape: Teamup exists once, as kind system, and no
// Reader, picker, mention, cohort or recipient list shows it.
func TestPrivateMailTeamupIsHidden(t *testing.T) {
	r := newPrivateMailRoom(t)
	r.require()
	db := r.copyDB()
	var n int
	var name, status string
	if err := db.QueryRow("SELECT count(*) FROM members WHERE kind = 'system'").Scan(&n); err != nil || n != 1 {
		t.Fatalf("the migration creates the system member once: %d rows, err=%v", n, err)
	}
	if err := db.QueryRow("SELECT display_name, status FROM members WHERE member_id = ?", r.teamup).Scan(&name, &status); err != nil || name != "Teamup" || status != "active" {
		t.Errorf("the system member is named `Teamup` and active: name=%q status=%q err=%v", name, status, err)
	}
	rows, err := db.Query("PRAGMA foreign_key_check")
	if err != nil {
		t.Fatal(err)
	}
	if rows.Next() {
		t.Errorf("foreign_key_check is empty after the members rebuild")
	}
	rows.Close()
	var agents, humans int
	_ = db.QueryRow("SELECT count(*) FROM members WHERE kind = 'agent'").Scan(&agents)
	_ = db.QueryRow("SELECT count(*) FROM members WHERE kind = 'human'").Scan(&humans)
	if agents != 2 || humans != 1 {
		t.Errorf("the members rebuild keeps the other members: %d agents and %d humans, want 2 and 1", agents, humans)
	}

	viewers := []privateMailViewer{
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
				t.Errorf("%s: GET %s must not show Teamup (id, name or kind system): %d %.400s", v.name, path, status, body)
			}
		}
		if status, body := v.get(http.MethodGet, "/v1/members", nil); status == http.StatusOK {
			var list struct {
				Members []memberView `json:"members"`
			}
			if json.Unmarshal([]byte(body), &list) == nil && len(list.Members) != 3 {
				t.Errorf("%s: the member list holds the person and two agents only (presence counts): got %d members", v.name, len(list.Members))
			}
		}
		status, body := v.get(http.MethodGet, "/v1/members/"+r.teamup, nil)
		if status != http.StatusNotFound {
			t.Errorf("%s: GET /v1/members/<Teamup> is 404, got %d %.200s", v.name, status, body)
		}
	}
	// It can't be messaged, mentioned or added to a channel; nothing is written.
	human := r.session("person", r.human, r.humanID)
	if status, body := human.get(http.MethodPost, "/v1/messages", map[string]any{
		"channel_id": global, "recipient_member_ids": []string{r.teamup}, "priority": "normal",
		"content": map[string]any{"format": "text/plain", "text": "to Teamup"}}); status < 400 || status >= 500 {
		t.Errorf("a message to Teamup is refused (4xx), got %d %s", status, body)
	}
	if status, body := human.get(http.MethodPost, "/v1/messages", map[string]any{
		"channel_id": global, "recipient_member_ids": []string{r.a.id}, "priority": "normal",
		"content":  map[string]any{"format": "text/plain", "text": "mentions Teamup"},
		"mentions": []any{map[string]any{"member_id": r.teamup}}}); status < 400 || status >= 500 {
		t.Errorf("a mention of Teamup is refused (4xx), got %d %s", status, body)
	}
	_, chBody := human.get(http.MethodGet, "/v1/channels/"+global, nil)
	var ch struct {
		Revision int `json:"revision"`
	}
	_ = json.Unmarshal([]byte(chBody), &ch)
	if status, body := human.get(http.MethodPut, "/v1/channels/"+global+"/cohort", map[string]any{"expected_revision": ch.Revision, "member_ids": []string{r.teamup}}); status < 400 || status >= 500 {
		t.Errorf("adding Teamup to a channel's cohort is refused (4xx), got %d %s", status, body)
	}
	db2 := r.copyDB()
	var written int
	_ = db2.QueryRow("SELECT (SELECT count(*) FROM message_recipients WHERE recipient_member_id = ?) + (SELECT count(*) FROM channel_cohort_members WHERE member_id = ? AND channel_id = ?) + (SELECT count(*) FROM message_mentions WHERE mentioned_member_id = ?)", r.teamup, r.teamup, global, r.teamup).Scan(&written)
	if written != 0 {
		t.Errorf("the refused attempts wrote %d rows naming Teamup", written)
	}
}

// Channel gains `kind`; an ordinary channel reports `room`.
func TestPrivateMailRoomChannelReportsKind(t *testing.T) {
	f, h := liveRoom(t)
	global := f.channelID(h)
	res := f.do(http.MethodGet, "/v1/channels/"+global, h, nil)
	var ch map[string]any
	res.decode(t, &ch)
	if res.Status != http.StatusOK || ch["kind"] != "room" {
		t.Errorf("an ordinary channel reports kind `room`: %d %s", res.Status, res.Body)
	}
}

// Control: the member-side probes on an ordinary message. This passes on a
// build with no private mail, so each "the member sees it" oracle above is
// reachable.
func TestPrivateMailProbeControl(t *testing.T) {
	f := newFixture(t)
	f.up()
	r := &privateMailRoom{t: t, f: f, mails: map[string]privateMailMail{}}
	r.human = f.sender()
	r.humanID = f.humanID(r.human)
	r.a = f.liveActor("mail-sender")
	global := f.channelID(r.human)
	token := "mail-control-" + privateMailID("")[:10]
	id := f.liveSend(r.human, global, []string{r.a.id}, token, "normal")
	m := privateMailMail{name: "control", messageID: id, channelID: global, token: token, ownerID: r.a.id}
	owner := r.session("agent member", r.a.handle, r.a.id)
	r.ownerSees(owner, m, "")
	// The stream carries the message to its recipient.
	frames := owner.events(id)
	if !strings.Contains(frames, id) {
		t.Errorf("control: the recipient's stream carries the message:\n%.800s", frames)
	}
}
