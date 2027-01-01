//go:build acceptance && workerhost

package followup

// Exercise reply settings, deadline notices, and their receipts on a real room.

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const timelineGap = 8 * time.Second // time allowed for a deadline action after its deadline

type timelineMsg struct {
	ID                string `json:"id"`
	ChannelID         string `json:"channel_id"`
	SenderMemberID    string `json:"sender_member_id"`
	SenderLabel       string `json:"sender_label"`
	ReplyBy           string `json:"reply_by"`
	RegardingMessage  string `json:"regarding_message_id"`
	ReplyToMessageID  string `json:"reply_to_message_id"`
	AcceptedSequence  int64  `json:"accepted_sequence"`
	RecipientMemberID []string
	Content           struct {
		Text string `json:"text"`
	} `json:"content"`
	ReadState []struct {
		MemberID   string  `json:"member_id"`
		SeenAt     *string `json:"seen_at"`
		ReplyState *string `json:"reply_state"`
		RepliedAt  *string `json:"replied_at"`
	} `json:"read_state"`
}

func (m timelineMsg) state(member string) (replyState string, found bool) {
	for _, r := range m.ReadState {
		if r.MemberID == member {
			if r.ReplyState != nil {
				return *r.ReplyState, true
			}
			return "none", true
		}
	}
	return "", false
}

type timelineRoom struct {
	t        *testing.T
	f        *fixture
	human    string
	operator string
	humanID  string
	ch       string // the global channel
	ag       map[string]liveActor
}

// newTimelineRoom builds a room with the person and the named agents. spec maps an agent
// name to "online", "offline" or "paused".
func newTimelineRoom(t *testing.T, spec map[string]string) *timelineRoom {
	t.Helper()
	f := newFixture(t)
	f.up()
	r := &timelineRoom{t: t, f: f, ag: map[string]liveActor{}}
	r.humanID = f.humanID(f.sender())
	ids := map[string]string{}
	paused := []string{}
	for name, mode := range spec {
		ids[name] = f.enroll("due-"+name, "due-"+name)
		if mode == "paused" {
			paused = append(paused, ids[name])
		}
	}
	if len(paused) > 0 {
		f.down()
		db := (&privateMailRoom{t: t, f: f}).db(false)
		for _, id := range paused {
			if _, err := db.Exec("UPDATE agent_members SET mail_paused = 1 WHERE member_id = ?", id); err != nil {
				t.Fatalf("SETUP_FAILURE: pause %s: %v", id, err)
			}
		}
		db.Close()
		f.up()
	}
	r.human = f.sender()
	r.operator = f.operator()
	r.ch = f.channelID(r.human)
	for name, mode := range spec {
		a := liveActor{id: ids[name], subject: "due-" + name}
		if mode != "offline" {
			c := f.connect("due-"+name, "due-"+name, nil)
			if c.Handle == "" {
				t.Fatalf("SETUP_FAILURE: connect %s: %d %s", name, c.Result.Status, c.Result.Body)
			}
			a.handle = c.Handle
		}
		r.ag[name] = a
	}
	return r
}

func (r *timelineRoom) label(id string) string {
	for _, m := range r.f.members(r.human) {
		if m.ID == id {
			return m.Name
		}
	}
	return ""
}

// send posts a message from handle to the recipients with a deadline `within`.
func (r *timelineRoom) send(handle string, to []string, text string, within time.Duration, extra map[string]any) timelineMsg {
	r.t.Helper()
	body := map[string]any{"channel_id": r.ch, "recipient_member_ids": to, "priority": "normal",
		"content": map[string]any{"format": "text/plain", "text": text}}
	if within > 0 {
		body["reply_within_ms"] = within.Milliseconds()
	}
	for k, v := range extra {
		body[k] = v
	}
	res := r.f.liveJSON("POST", "/v1/messages", handle, body)
	liveSetupCheck(r.t, res, http.StatusCreated, "")
	var d struct {
		Message timelineMsg `json:"message"`
	}
	if json.Unmarshal(res.body, &d) != nil || d.Message.ID == "" {
		r.t.Fatalf("SETUP_FAILURE: send: %s", res.body)
	}
	return d.Message
}

func (r *timelineRoom) reply(handle string, to []string, original timelineMsg, text string) {
	r.t.Helper()
	res := r.f.liveJSON("POST", "/v1/messages", handle, map[string]any{"channel_id": original.ChannelID, "recipient_member_ids": to, "priority": "normal",
		"reply_to_message_id": original.ID, "content": map[string]any{"format": "text/plain", "text": text}})
	liveSetupCheck(r.t, res, http.StatusCreated, "")
}

func (r *timelineRoom) get(handle, id string) timelineMsg {
	r.t.Helper()
	res := r.f.liveRequest("GET", "/v1/messages/"+id, handle, nil, "")
	var m timelineMsg
	if res.status != http.StatusOK || json.Unmarshal(res.body, &m) != nil {
		r.t.Fatalf("GET /v1/messages/%s = %d %s", id, res.status, res.body)
	}
	return m
}

// teamupMail is every message from Teamup the member can read, oldest first.
func (r *timelineRoom) teamupMail(handle string) []timelineMsg {
	r.t.Helper()
	res := r.f.liveRequest("GET", "/v1/messages?limit=100", handle, nil, "")
	var page struct {
		Messages []timelineMsg `json:"messages"`
	}
	if res.status != http.StatusOK || json.Unmarshal(res.body, &page) != nil {
		r.t.Fatalf("GET /v1/messages = %d %s", res.status, res.body)
	}
	var out []timelineMsg
	for _, m := range page.Messages {
		if m.SenderLabel == "Teamup" {
			out = append(out, m)
		}
	}
	return out
}

func (r *timelineRoom) waitState(sender, id, member, want string, within time.Duration) timelineMsg {
	r.t.Helper()
	var m timelineMsg
	r.f.waitFor(within, func() bool {
		m = r.get(sender, id)
		got, _ := m.state(member)
		return got == want
	}, fmt.Sprintf("%s's reply_state on %s to become %s", r.label(member), id, want))
	return m
}

// quiet fails if the member's Teamup mail grows beyond n within d.
func (r *timelineRoom) steady(handle string, n int, d time.Duration, what string) {
	r.t.Helper()
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		if got := len(r.teamupMail(handle)); got != n {
			r.t.Fatalf("%s: want %d Teamup messages, got %d", what, n, got)
		}
		time.Sleep(2 * time.Second)
	}
}

// timelineTime formats reply timestamps in UTC.
func timelineTime(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func (r *timelineRoom) deadline(m timelineMsg) time.Time {
	t, err := time.Parse(time.RFC3339Nano, m.ReplyBy)
	if err != nil {
		r.t.Fatalf("reply_by %q: %v", m.ReplyBy, err)
	}
	return t
}

func excerpt(s string) string { return s } // the texts used here are far below excerpt_bytes

func (r *timelineRoom) wantExact(what string, got timelineMsg, want string) {
	r.t.Helper()
	if got.Content.Text != want {
		r.t.Errorf("%s: text\n  got  %q\n  want %q", what, got.Content.Text, want)
	}
}

// --- cases -------------------------------------------------------------------

// No acknowledgment anywhere in the room's surface.
func TestReplyReceiptNoAcknowledgment(t *testing.T) {
	t.Parallel()
	r := newTimelineRoom(t, map[string]string{"a": "online"})
	a := r.ag["a"]
	m := r.send(r.human, []string{a.id}, "hello", 0, nil)
	// acknowledge_ids is refused as an unknown field.
	res := r.f.liveJSON("POST", "/v1/messages", a.handle, map[string]any{"channel_id": r.ch, "recipient_member_ids": []string{r.humanID}, "priority": "normal",
		"content": map[string]any{"format": "text/plain", "text": "acknowledged"}, "acknowledge_ids": []string{m.ID}})
	if code, _ := errCode(string(res.body)); res.status != http.StatusBadRequest || code != "invalid_request" {
		t.Errorf("acknowledge_ids on send: want 400 invalid_request, got %d %s", res.status, res.body)
	}
	for _, c := range []struct{ method, path string }{
		{"POST", "/v1/members/" + a.id + "/inbox:acknowledge"},
		{"GET", "/v1/members/" + a.id + "/inbox/summary"},
		{"GET", "/v1/members/" + a.id + "/room-actions"},
		{"GET", "/v1/members/" + a.id + "/notices/ntc_00000000000000000000000000"},
	} {
		var body any
		if c.method == "POST" {
			body = map[string]any{"ids": []string{m.ID}}
		}
		got := r.f.do(c.method, c.path, a.handle, body)
		if got.Status != http.StatusNotFound {
			t.Errorf("%s %s: want 404, got %d %s", c.method, c.path, got.Status, got.Body)
		}
	}
	// A send response has no `acknowledgments` and read states carry no
	// acknowledgment fields.
	sent := r.f.liveJSON("POST", "/v1/messages", a.handle, map[string]any{"channel_id": r.ch, "recipient_member_ids": []string{r.humanID}, "priority": "normal",
		"content": map[string]any{"format": "text/plain", "text": "receipt"}})
	if strings.Contains(string(sent.body), "acknowledgments") {
		t.Errorf("the send response has no acknowledgments: %s", sent.body)
	}
	for _, field := range []string{`"state"`, `"acknowledged_at"`, `"closed_reason"`, `"closed_at"`} {
		if strings.Contains(string(sent.body), field) {
			t.Errorf("a read state carries no %s: %s", field, sent.body)
		}
	}
	// The setting is removed with the text.
	var doc struct {
		Revision string `json:"revision"`
	}
	r.f.do(http.MethodGet, "/v1/config", r.operator, nil).decode(t, &doc)
	put := r.f.do(http.MethodPut, "/v1/config/settings", r.operator, map[string]any{"expected_revision": doc.Revision, "values": map[string]any{"reply_grace_ms": 1000}})
	if put.Status != http.StatusUnprocessableEntity || !strings.Contains(string(put.Body), "settings.json: reply_grace_ms: was removed; a deadline acts once, with no grace step; delete the key") {
		t.Errorf("reply_grace_ms is refused with the removal text: %d %s", put.Status, put.Body)
	}
}

// A reply before the deadline is Replied and nothing is sent at the deadline.
func TestReplyReceiptReplyBeforeDeadline(t *testing.T) {
	t.Parallel()
	r := newTimelineRoom(t, map[string]string{"a": "online"})
	a := r.ag["a"]
	m := r.send(r.human, []string{a.id}, "request", 10*time.Second, nil)
	time.Sleep(3 * time.Second)
	r.reply(a.handle, []string{r.humanID}, m, "answer")
	got := r.get(r.human, m.ID)
	if rs, _ := got.state(a.id); rs != "replied" {
		t.Fatalf("after the reply the recipient's state is replied, got %q: %+v", rs, got.ReadState)
	}
	if got.ReadState[0].RepliedAt == nil {
		t.Errorf("replied_at is set")
	}
	time.Sleep(time.Until(r.deadline(m)) + timelineGap)
	if rs, _ := r.get(r.human, m.ID).state(a.id); rs != "replied" {
		t.Errorf("replied beats the deadline: state is %q after it", rs)
	}
	for who, h := range map[string]string{"recipient": a.handle, "sender": r.human} {
		if n := len(r.teamupMail(h)); n != 0 {
			t.Errorf("nothing is sent at the deadline: the %s has %d Teamup messages", who, n)
		}
	}
}

// A recipient that can act and doesn't reply gets one reminder.
func TestReplyReceiptReminderToRecipientThatCanAct(t *testing.T) {
	t.Parallel()
	r := newTimelineRoom(t, map[string]string{"a": "online"})
	a := r.ag["a"]
	const text = "please answer"
	m := r.send(r.human, []string{a.id}, text, 5*time.Second, nil)
	got := r.waitState(r.human, m.ID, a.id, "reminded", 5*time.Second+timelineGap)
	mail := r.teamupMail(a.handle)
	if len(mail) != 1 {
		t.Fatalf("the recipient gets exactly one Teamup message, got %d", len(mail))
	}
	r.wantExact("reminder", mail[0], fmt.Sprintf("Reply owed to %s for message %s, due %s: %s", r.label(r.humanID), m.ID, timelineTime(r.deadline(got)), excerpt(text)))
	if mail[0].RegardingMessage != m.ID {
		t.Errorf("regarding_message_id is the request %s, got %q", m.ID, mail[0].RegardingMessage)
	}
	if n := len(r.teamupMail(r.human)); n != 0 {
		t.Errorf("no mail goes to the sender, got %d", n)
	}
	r.steady(a.handle, 1, 60*time.Second, "nothing more within 60 s")
	if rs, _ := r.get(r.human, m.ID).state(a.id); rs != "reminded" {
		t.Errorf("the sender's view stays Overdue (reminded), got %q", rs)
	}
}

// The sender is told when the recipient can't act (offline; messages paused).
func TestReplyReceiptSenderToldWhenRecipientCannotAct(t *testing.T) {
	t.Parallel()
	r := newTimelineRoom(t, map[string]string{"off": "offline", "pau": "paused"})
	for _, c := range []struct{ name, reason string }{{"off", "offline"}, {"pau", "messages paused"}} {
		a := r.ag[c.name]
		text := "recipient " + c.name
		m := r.send(r.human, []string{a.id}, text, 5*time.Second, nil)
		got := r.waitState(r.human, m.ID, a.id, "notified", 5*time.Second+timelineGap)
		var mine []timelineMsg
		for _, tm := range r.teamupMail(r.human) {
			if tm.RegardingMessage == m.ID {
				mine = append(mine, tm)
			}
		}
		if len(mine) != 1 {
			t.Fatalf("%s: the sender gets exactly one Teamup message about the request, got %d", c.name, len(mine))
		}
		who := r.label(a.id)
		r.wantExact("sender notice for "+c.name, mine[0], fmt.Sprintf("No reply from %s by %s: %s is %s. Message: %s", who, timelineTime(r.deadline(got)), who, c.reason, excerpt(text)))
		if c.name == "pau" {
			if n := len(r.teamupMail(a.handle)); n != 0 {
				t.Errorf("no reminder goes to a recipient that can't act: %d", n)
			}
		}
	}
}

// Answering a question set counts as the reply.
func TestReplyReceiptQuestionSetAnswerIsTheReply(t *testing.T) {
	t.Parallel()
	r := newTimelineRoom(t, map[string]string{"a": "online"})
	a := r.ag["a"]
	m := r.send(r.human, []string{a.id}, "question", 10*time.Second, map[string]any{"question_batch": map[string]any{
		"answerer_member_id": a.id, "questions": []map[string]any{{"id": "q", "prompt": "ok?"}}}})
	res := r.f.liveJSON("POST", "/v1/messages/"+m.ID+"/question-batch:submit", a.handle, map[string]any{"answers": []map[string]any{{"question_id": "q", "choice_ids": []string{}, "text": "yes"}}})
	liveSetupCheck(t, res, http.StatusOK, "")
	if rs, _ := r.get(r.human, m.ID).state(a.id); rs != "replied" {
		t.Errorf("answering the question set is the reply: state %q", rs)
	}
	time.Sleep(time.Until(r.deadline(m)) + timelineGap)
	if n := len(r.teamupMail(a.handle)) + len(r.teamupMail(r.human)); n != 0 {
		t.Errorf("nothing is sent after the answer: %d Teamup messages", n)
	}
}

// The notice store is gone; a removed recipient is worked out from membership.
func TestReplyReceiptNoticeStoreGoneRemovedFromMembership(t *testing.T) {
	t.Parallel()
	r := newTimelineRoom(t, map[string]string{"a": "online", "b": "online"})
	a, b := r.ag["a"], r.ag["b"]
	for _, c := range []struct{ method, path string }{
		{"GET", "/v1/members/" + a.id + "/notices"},
		{"GET", "/v1/members/" + a.id + "/notices/ntc_00000000000000000000000000"},
		{"POST", "/v1/members/" + a.id + "/notices:acknowledge"},
	} {
		if got := r.f.do(c.method, c.path, a.handle, nil); got.Status != http.StatusNotFound {
			t.Errorf("%s %s: want 404, got %d %s", c.method, c.path, got.Status, got.Body)
		}
	}
	m := r.send(r.human, []string{a.id, b.id}, "request", 0, nil)
	mem := r.f.member(r.human, b.id)
	res := r.f.liveJSON("POST", "/v1/members/"+b.id+":dismiss", r.operator, map[string]any{"expected_revision": mem.Revision, "confirm": true, "options": map[string]any{"delete_native_session": false}, "idempotency_key": "dismiss-recipient"})
	if res.status != 200 && res.status != 202 {
		t.Fatalf("SETUP_FAILURE: dismiss: %d %s", res.status, res.body)
	}
	got := r.get(r.human, m.ID)
	if _, ok := got.state(b.id); !ok {
		t.Errorf("the receipt of a removed recipient stays, so the message still shows who it went to: %+v", got.ReadState)
	}
	// A dismissed member keeps its row (status dismissed) and leaves the member list.
	db := (&privateMailRoom{t: t, f: r.f}).copyDB()
	var status string
	if err := db.QueryRow("SELECT status FROM members WHERE member_id = ?", b.id).Scan(&status); err != nil || status != "dismissed" {
		t.Errorf("Removed is worked out from membership: member b's row is %q (%v)", status, err)
	}
}

// Several recipients, one action each; a person recipient has no deadline mechanism.
func TestReplyReceiptSeveralRecipients(t *testing.T) {
	t.Parallel()
	r := newTimelineRoom(t, map[string]string{"s": "online", "x": "online", "y": "online", "z": "offline"})
	s, x, y, z := r.ag["s"], r.ag["x"], r.ag["y"], r.ag["z"]
	const text = "three agents and a person"
	m := r.send(s.handle, []string{x.id, y.id, z.id, r.humanID}, text, 6*time.Second, map[string]any{"reply_from_member_ids": []string{x.id, y.id, z.id, r.humanID}})
	r.reply(x.handle, []string{s.id}, m, "x answers")
	r.reply(r.human, []string{s.id}, m, "the person answers")
	got := r.waitState(s.handle, m.ID, y.id, "reminded", 6*time.Second+timelineGap)
	got = r.waitState(s.handle, m.ID, z.id, "notified", timelineGap)
	for who, id := range map[string]string{"x": x.id, "the person": r.humanID} {
		if rs, _ := got.state(id); rs != "replied" {
			t.Errorf("%s replied, so the state is replied, got %q", who, rs)
		}
	}
	if n := len(r.teamupMail(x.handle)); n != 0 {
		t.Errorf("the recipient that replied gets nothing: %d", n)
	}
	if n := len(r.teamupMail(r.human)); n != 0 {
		t.Errorf("the person recipient gets no reminder and no deadline mail: %d", n)
	}
	ymail := r.teamupMail(y.handle)
	if len(ymail) != 1 {
		t.Fatalf("the recipient that can act gets one reminder, got %d", len(ymail))
	}
	r.wantExact("reply reminder", ymail[0], fmt.Sprintf("Reply owed to %s for message %s, due %s: %s", r.label(s.id), m.ID, timelineTime(r.deadline(got)), excerpt(text)))
	smail := r.teamupMail(s.handle)
	if len(smail) != 1 {
		t.Fatalf("the sender gets one Teamup message (about the offline recipient), got %d", len(smail))
	}
	r.wantExact("sender notice", smail[0], fmt.Sprintf("No reply from %s by %s: %s is offline. Message: %s", r.label(z.id), timelineTime(r.deadline(got)), r.label(z.id), excerpt(text)))
	r.steady(s.handle, 1, 20*time.Second, "one action each, nothing more")
}

// A recipient removed before the deadline: the sender gets the removed text.
func TestReplyReceiptRecipientRemovedBeforeDeadline(t *testing.T) {
	t.Parallel()
	r := newTimelineRoom(t, map[string]string{"b": "online"})
	b := r.ag["b"]
	const text = "request"
	m := r.send(r.human, []string{b.id}, text, 8*time.Second, nil)
	who := r.label(b.id) // the display name, read before the member leaves the list
	mem := r.f.member(r.human, b.id)
	res := r.f.liveJSON("POST", "/v1/members/"+b.id+":dismiss", r.operator, map[string]any{"expected_revision": mem.Revision, "confirm": true, "options": map[string]any{"delete_native_session": false}, "idempotency_key": "dismiss-sender"})
	if res.status != 200 && res.status != 202 {
		t.Fatalf("SETUP_FAILURE: dismiss: %d %s", res.status, res.body)
	}
	got := r.waitState(r.human, m.ID, b.id, "notified", 8*time.Second+timelineGap)
	mail := r.teamupMail(r.human)
	if len(mail) != 1 {
		t.Fatalf("the sender gets exactly one Teamup message, got %d", len(mail))
	}
	r.wantExact("removed", mail[0], fmt.Sprintf("No reply from %s by %s: %s was removed. Message: %s", who, timelineTime(r.deadline(got)), who, excerpt(text)))
}

// A reply after notified is Replied, and the earlier Teamup mail stays.
func TestReplyReceiptReplyAfterNotified(t *testing.T) {
	t.Parallel()
	r := newTimelineRoom(t, map[string]string{"off": "offline"})
	a := r.ag["off"]
	m := r.send(r.human, []string{a.id}, "request", 4*time.Second, nil)
	r.waitState(r.human, m.ID, a.id, "notified", 4*time.Second+timelineGap)
	before := r.teamupMail(r.human)
	c := r.f.connect("disabled-reminder", "disabled-reminder", nil)
	if c.Handle == "" {
		t.Fatalf("SETUP_FAILURE: connect: %d %s", c.Result.Status, c.Result.Body)
	}
	r.reply(c.Handle, []string{r.humanID}, m, "late answer")
	got := r.get(r.human, m.ID)
	if rs, _ := got.state(a.id); rs != "replied" || got.ReadState[0].RepliedAt == nil {
		t.Errorf("a late reply is replied: %+v", got.ReadState)
	}
	after := r.teamupMail(r.human)
	if len(before) != 1 || len(after) != 1 || before[0].ID != after[0].ID {
		t.Errorf("the earlier Teamup mail stays in the inbox as the record: before %d after %d", len(before), len(after))
	}
}

// (room half): the person finds the Teamup mail in their inbox; replying is refused; Seen sets seen_at.
func TestReplyReceiptPersonSenderTeamupMail(t *testing.T) {
	t.Parallel()
	r := newTimelineRoom(t, map[string]string{"off": "offline"})
	a := r.ag["off"]
	m := r.send(r.human, []string{a.id}, "request", 4*time.Second, nil)
	r.waitState(r.human, m.ID, a.id, "notified", 4*time.Second+timelineGap)
	mail := r.teamupMail(r.human)
	if len(mail) != 1 {
		t.Fatalf("the person gets one Teamup message, got %d", len(mail))
	}
	inbox := r.inbox(r.human, r.humanID, "")
	if !strings.Contains(inbox.raw, mail[0].ID) || inbox.total != 1 {
		t.Errorf("the person finds the Teamup mail in their inbox with unseen_total 1: %d %s", inbox.total, inbox.raw)
	}
	res := r.f.liveJSON("POST", "/v1/messages", r.human, map[string]any{"channel_id": mail[0].ChannelID, "recipient_member_ids": []string{r.humanID}, "priority": "normal",
		"reply_to_message_id": mail[0].ID, "content": map[string]any{"format": "text/plain", "text": "reply"}})
	code, message := errCode(string(res.body))
	if res.status != http.StatusConflict || code != "teamup_mail" || message != "Messages from Teamup can't be answered." {
		t.Errorf("replying to Teamup mail: want 409 teamup_mail `Messages from Teamup can't be answered.`, got %d %s", res.status, res.body)
	}
	seen := r.seen(r.human, r.humanID, mail[0].ID)
	if seen[0].State != "seen" || seen[0].SeenAt == "" {
		t.Errorf("Seen on the person's Teamup mail returns seen with seen_at: %+v", seen)
	}
	if again := r.inbox(r.human, r.humanID, ""); again.total != 0 {
		t.Errorf("the inbox follows Seen: unseen_total %d after Seen", again.total)
	}
}

type timelineInbox struct {
	raw   string
	ids   []string
	total int
}

func (r *timelineRoom) inbox(handle, member, query string) timelineInbox {
	r.t.Helper()
	res := r.f.liveRequest("GET", "/v1/members/"+member+"/inbox"+query, handle, nil, "")
	var page struct {
		Messages []struct {
			ID string `json:"id"`
		} `json:"messages"`
		UnseenTotal  int `json:"unseen_total"`
		UnseenUrgent int `json:"unseen_urgent"`
	}
	if res.status != http.StatusOK || json.Unmarshal(res.body, &page) != nil {
		r.t.Fatalf("GET inbox = %d %s", res.status, res.body)
	}
	out := timelineInbox{raw: string(res.body), total: page.UnseenTotal}
	for _, m := range page.Messages {
		out.ids = append(out.ids, m.ID)
	}
	return out
}

type timelineSeen struct {
	ID     string `json:"id"`
	State  string `json:"state"`
	SeenAt string `json:"seen_at"`
}

func (r *timelineRoom) seen(handle, member string, ids ...string) []timelineSeen {
	r.t.Helper()
	res := r.f.liveJSON("POST", "/v1/members/"+member+"/inbox:seen", handle, map[string]any{"ids": ids})
	var out struct {
		Items []timelineSeen `json:"items"`
	}
	if res.status != http.StatusOK || json.Unmarshal(res.body, &out) != nil || len(out.Items) != len(ids) {
		r.t.Fatalf("POST inbox:seen = %d %s", res.status, res.body)
	}
	return out.Items
}

// The inbox follows Seen.
func TestReplyReceiptInboxFollowsSeen(t *testing.T) {
	t.Parallel()
	r := newTimelineRoom(t, map[string]string{"a": "online", "b": "online"})
	a, b := r.ag["a"], r.ag["b"]
	var ids []string
	for i := 0; i < 3; i++ {
		ids = append(ids, r.send(r.human, []string{a.id}, fmt.Sprintf("inbox message %d", i), 0, nil).ID)
	}
	if in := r.inbox(a.handle, a.id, ""); len(in.ids) != 3 || in.total != 3 {
		t.Fatalf("the inbox lists 3 with unseen_total 3, got %d / %d: %s", len(in.ids), in.total, in.raw)
	}
	first := r.seen(a.handle, a.id, ids[1])
	if first[0].State != "seen" || first[0].SeenAt == "" {
		t.Fatalf("inbox:seen returns seen with seen_at: %+v", first)
	}
	if in := r.inbox(a.handle, a.id, ""); len(in.ids) != 2 || in.total != 2 || strings.Contains(in.raw, ids[1]) {
		t.Errorf("the inbox then lists 2 with unseen_total 2, got %d / %d: %s", len(in.ids), in.total, in.raw)
	}
	time.Sleep(1100 * time.Millisecond)
	if again := r.seen(a.handle, a.id, ids[1]); again[0].State != "seen" || again[0].SeenAt != first[0].SeenAt {
		t.Errorf("a repeat returns the first seen_at %q, got %+v", first[0].SeenAt, again)
	}
	// Another member's message, and someone else's Teamup mail, are not_found for a.
	other := r.send(r.human, []string{b.id}, "inbox for b", 3*time.Second, nil)
	r.waitState(r.human, other.ID, b.id, "reminded", 3*time.Second+timelineGap)
	bmail := r.teamupMail(b.handle)
	if len(bmail) != 1 {
		t.Fatalf("SETUP_FAILURE: b has %d Teamup messages", len(bmail))
	}
	for what, id := range map[string]string{"a message addressed to b only": other.ID, "b's Teamup mail": bmail[0].ID} {
		if got := r.seen(a.handle, a.id, id); got[0].State != "not_found" || got[0].SeenAt != "" {
			t.Errorf("Seen on %s is not_found for a: %+v", what, got)
		}
	}
}

// killServer sends SIGKILL to this fixture's room process.
func (f *fixture) killServer() int {
	f.t.Helper()
	entries, _ := os.ReadDir("/proc")
	killed := 0
	for _, e := range entries {
		raw, err := os.ReadFile("/proc/" + e.Name() + "/cmdline")
		if err != nil || !strings.Contains(string(raw), "__server-child") || !strings.Contains(string(raw), f.project) {
			continue
		}
		var pid int
		fmt.Sscanf(e.Name(), "%d", &pid)
		if pid > 0 && syscall.Kill(pid, syscall.SIGKILL) == nil {
			killed++
		}
	}
	return killed
}

// the room is killed around the deadline instant and restarted. Each
// deadline gets exactly one action, however the kill fell: a reminder to the
// recipient or, if it was offline when the room came back, the sender's mail,
// Never both and never two.
func TestReplyReceiptCrashAroundTheDeadline(t *testing.T) {
	for _, off := range []time.Duration{-400 * time.Millisecond, -50 * time.Millisecond, 0, 60 * time.Millisecond, 300 * time.Millisecond} {
		off := off
		t.Run(fmt.Sprintf("kill%+dms", off.Milliseconds()), func(t *testing.T) {
			t.Parallel()
			r := newTimelineRoom(t, map[string]string{"a": "online"})
			a := r.ag["a"]
			m := r.send(r.human, []string{a.id}, "request", 6*time.Second, nil)
			time.Sleep(time.Until(r.deadline(m).Add(off)))
			if r.f.killServer() == 0 {
				t.Fatalf("SETUP_FAILURE: no room process to kill")
			}
			r.f.up()
			r.human = r.f.sender()
			c := r.f.connect("reminder-worker", "reminder-worker", nil)
			a.handle = c.Handle
			r.f.waitFor(20*time.Second, func() bool {
				rs, _ := r.get(r.human, m.ID).state(a.id)
				return rs == "reminded" || rs == "notified"
			}, "the deadline to be handled after the restart")
			time.Sleep(8 * time.Second)
			rs, _ := r.get(r.human, m.ID).state(a.id)
			toRecipient, toSender := 0, 0
			for _, tm := range r.teamupMail(a.handle) {
				if tm.RegardingMessage == m.ID {
					toRecipient++
				}
			}
			for _, tm := range r.teamupMail(r.human) {
				if tm.RegardingMessage == m.ID {
					toSender++
				}
			}
			if toRecipient+toSender != 1 || (rs == "reminded") != (toRecipient == 1) || (rs == "notified") != (toSender == 1) {
				t.Errorf("exactly one action matching the state: state %q, %d to the recipient, %d to the sender", rs, toRecipient, toSender)
			}
		})
	}
}

// One recipient's failure doesn't stop the others, and it retries.
func TestReplyReceiptOneRecipientFailureIsIsolated(t *testing.T) {
	t.Parallel()
	r := newTimelineRoom(t, map[string]string{"y": "online", "z": "online"})
	y, z := r.ag["y"], r.ag["z"]
	my := r.send(r.human, []string{y.id}, "for y", 8*time.Second, nil)
	mz := r.send(r.human, []string{z.id}, "for z", 8*time.Second, nil)
	db := (&privateMailRoom{t: t, f: r.f}).db(false)
	defer db.Close()
	trigger := `CREATE TRIGGER inject_notice_failure BEFORE INSERT ON messages
		WHEN NEW.content_text LIKE '%` + my.ID + `%' AND NEW.sender_member_id = (SELECT member_id FROM members WHERE kind = 'system')
		BEGIN SELECT RAISE(ABORT, 'injected notice failure'); END`
	execRetry(t, db, trigger)
	r.waitState(r.human, mz.ID, z.id, "reminded", 8*time.Second+timelineGap)
	if rs, _ := r.get(r.human, my.ID).state(y.id); rs != "none" {
		t.Errorf("the failed recipient stays open (none) while its transaction fails, got %q", rs)
	}
	if n := len(r.teamupMail(y.handle)); n != 0 {
		t.Errorf("a failed transaction leaves no mail: %d", n)
	}
	execRetry(t, db, `DROP TRIGGER inject_notice_failure`)
	r.waitState(r.human, my.ID, y.id, "reminded", 10*time.Second)
	if n := len(r.teamupMail(y.handle)); n != 1 {
		t.Errorf("the failed recipient retries and gets exactly one reminder: %d", n)
	}
}

func execRetry(t *testing.T, db *sql.DB, stmt string) {
	t.Helper()
	var err error
	for i := 0; i < 40; i++ {
		if _, err = db.Exec(stmt); err == nil {
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatalf("SETUP_FAILURE: %v", err)
}

// upgradeReceiptState reads a room database read-only: its migration count and,
// per message and recipient, the receipt and deadline state the mailbox keeps.
func upgradeReceiptState(t *testing.T, path string) (int, map[string]string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var migrations int
	if err := db.QueryRow(`SELECT count(*) FROM schema_migrations`).Scan(&migrations); err != nil {
		t.Fatalf("read migrations of %s: %v", path, err)
	}
	// The nullable columns are read as their actual values, so a changed
	// deadline, reply target or receipt time shows.
	value := func(column string) string { return "coalesce(CAST(" + column + " AS TEXT), 'NULL')" }
	rows, err := db.Query(`SELECT m.message_id || '/' || coalesce(r.member_id, ''), m.content_text,
		` + value("m.reply_by_us") + `, ` + value("m.reply_to_message_id") + `,
		coalesce(r.reply_state, ''), coalesce(r.owes_reply, 0), ` + value("r.open_reply_by_us") + `,
		` + value("r.seen_at_us") + `, ` + value("r.replied_at_us") + `
		FROM messages m LEFT JOIN message_receipts r ON r.message_id = m.message_id WHERE m.content_text LIKE 'mig %'`)
	if err != nil {
		t.Fatalf("read receipt state of %s: %v", path, err)
	}
	defer rows.Close()
	state := map[string]string{}
	for rows.Next() {
		var key, text, deadline, replyTo, replyState, openBy, seen, replied string
		var owes int
		if err := rows.Scan(&key, &text, &deadline, &replyTo, &replyState, &owes, &openBy, &seen, &replied); err != nil {
			t.Fatal(err)
		}
		state[key] = fmt.Sprintf("%s deadline=%s reply_to=%s reply_state=%s owes=%d open_by=%s seen=%s replied=%s",
			text, deadline, replyTo, replyState, owes, openBy, seen, replied)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return migrations, state
}

// A populated store built by the previous core (FU_BINARY) is upgraded when the
// candidate core starts on it: the room starts, every message reads back, and
// a copy of the older database is left beside it, as it was before the start.
func TestReplyReceiptPopulatedOlderStoreIsUpgradedOnStart(t *testing.T) {
	next, nextSHA := os.Getenv("FU_BINARY_NEXT"), os.Getenv("FU_EXPECTED_SHA256_NEXT")
	if next == "" || nextSHA == "" {
		t.Skip("FU_BINARY_NEXT and FU_EXPECTED_SHA256_NEXT name the candidate core")
	}
	f := newFixture(t)
	f.up()
	human := f.sender()
	ch := f.channelID(human)
	a := f.liveActor("mig-a")
	f.enroll("mig-b", "mig-b")
	var bMember string
	for _, m := range f.members(human) {
		if m.Name == "mig-b" {
			bMember = m.ID
		}
	}
	send := func(to, text string, within int) string {
		body := map[string]any{"channel_id": ch, "recipient_member_ids": []string{to}, "priority": "normal", "content": map[string]any{"format": "text/plain", "text": text}}
		if within > 0 {
			body["reply_within_ms"] = within
		}
		r := f.liveJSON("POST", "/v1/messages", human, body)
		liveSetupCheck(t, r, 201, "")
		var d struct {
			Message struct {
				ID string `json:"id"`
			} `json:"message"`
		}
		_ = json.Unmarshal(r.body, &d)
		return d.Message.ID
	}
	mSeen := send(a.id, "mig seen", 0)
	send(a.id, "mig unread", 0)
	mReplied := send(a.id, "mig replied", 600000)
	send(a.id, "mig open deadline", 3600000)
	send(bMember, "mig told", 3000)
	if r := f.liveJSON("POST", "/v1/members/"+a.id+"/inbox:seen", a.handle, map[string]any{"ids": []string{mSeen}}); r.status != 200 {
		t.Fatalf("SETUP_FAILURE: inbox:seen at the base: %d %s", r.status, r.body)
	}
	if r := f.liveJSON("POST", "/v1/messages", a.handle, map[string]any{"channel_id": ch, "recipient_member_ids": []string{f.humanID(human)}, "priority": "normal", "reply_to_message_id": mReplied, "content": map[string]any{"format": "text/plain", "text": "mig answer"}}); r.status != 201 {
		t.Fatalf("SETUP_FAILURE: reply at the base: %d %s", r.status, r.body)
	}
	time.Sleep(5 * time.Second) // the 3 s deadline passes
	f.down()
	dataDir := filepath.Join(f.teamup(), "data")
	sums := func() map[string]string {
		out := map[string]string{}
		entries, _ := os.ReadDir(dataDir)
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "room.sqlite3") {
				raw, err := os.ReadFile(filepath.Join(dataDir, e.Name()))
				if err != nil {
					t.Fatal(err)
				}
				out[e.Name()] = sha256Bytes(raw)
			}
		}
		return out
	}
	if len(sums()) == 0 {
		t.Fatalf("SETUP_FAILURE: no room database under %s", dataDir)
	}
	roomDB := filepath.Join(dataDir, "room.sqlite3")
	backup := roomDB + ".pre-migration.bak"
	sourceMigrations, source := upgradeReceiptState(t, roomDB)
	if _, err := os.Stat(backup); err == nil {
		t.Fatalf("SETUP_FAILURE: a copy exists before the upgrade")
	}
	// The seeded receipt and deadline state must be there to be carried over.
	var deadlines, replies, seen, replied int
	for _, row := range source {
		deadlines += strings.Count(row, " deadline=") - strings.Count(row, " deadline=NULL")
		replies += strings.Count(row, " reply_to=") - strings.Count(row, " reply_to=NULL")
		seen += strings.Count(row, " seen=") - strings.Count(row, " seen=NULL")
		replied += strings.Count(row, " replied=") - strings.Count(row, " replied=NULL")
	}
	if deadlines == 0 || replies == 0 || seen == 0 || replied == 0 {
		t.Fatalf("SETUP_FAILURE: the older store lacks seeded state (deadlines %d, replies %d, seen %d, replied %d): %v", deadlines, replies, seen, replied, source)
	}
	// Swap in the candidate core over the same data and start it.
	binary = next
	t.Setenv("FU_EXPECTED_SHA256", nextSHA)
	f.installSelectedCore()
	f.sockOnce = sync.Once{}
	stdout, stderr, code := f.run("start")
	if code != 0 {
		t.Fatalf("the candidate core must start on a store at the previous schema: %s %s", stdout, stderr)
	}
	info, err := os.Stat(backup)
	if err != nil {
		t.Fatalf("the upgrade leaves a copy of the older database: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("the copy is private: mode %v", info.Mode().Perm())
	}
	// The copy is the database as it was before the start: same ledger, same state.
	copyMigrations, copied := upgradeReceiptState(t, backup)
	if copyMigrations != sourceMigrations {
		t.Errorf("the copy holds %d migrations; the older database held %d", copyMigrations, sourceMigrations)
	}
	for key, want := range source {
		if copied[key] != want {
			t.Errorf("the copy changed %s: %q, was %q", key, copied[key], want)
		}
	}
	// The live database moved on, and kept every receipt and deadline.
	liveMigrations, live := upgradeReceiptState(t, roomDB)
	if liveMigrations <= sourceMigrations {
		t.Errorf("the room did not upgrade: %d migrations, was %d", liveMigrations, sourceMigrations)
	}
	for key, want := range source {
		if live[key] != want {
			t.Errorf("the upgrade changed %s: %q, was %q", key, live[key], want)
		}
	}
	texts := f.messageTexts(f.sender())
	for _, want := range []string{"mig seen", "mig unread", "mig replied", "mig open deadline", "mig told", "mig answer"} {
		found := false
		for _, got := range texts {
			found = found || got == want
		}
		if !found {
			t.Errorf("after the upgrade the room still holds %q; it reads %q", want, texts)
		}
	}
}

// the room announces a member's private channel with a
// targeted channel.created before the first Teamup mail's message.accepted;
// another member's stream sees neither; a second mail writes no second
// channel.created. Streams are opened before the mail so the person's page and
// An agent's connector hear it live.
func TestReplyReceiptChannelAnnouncedBeforeTheFirstMail(t *testing.T) {
	t.Parallel()
	r := newTimelineRoom(t, map[string]string{"off": "offline", "x": "online"})
	off, x := r.ag["off"], r.ag["x"]
	person := r.f.openLedger(r.human, 0)
	other := r.f.openLedger(x.handle, 0)
	index := func(l *ledger, event, contains string, from int) int {
		l.mu.Lock()
		defer l.mu.Unlock()
		for i := from; i < len(l.frames); i++ {
			if strings.Contains(l.frames[i].Data, event) && strings.Contains(l.frames[i].Data, contains) {
				return i
			}
		}
		return -1
	}
	count := func(l *ledger, event, contains string) int {
		n, from := 0, 0
		for {
			i := index(l, event, contains, from)
			if i < 0 {
				return n
			}
			n, from = n+1, i+1
		}
	}
	m := r.send(r.human, []string{off.id}, "request", 4*time.Second, nil)
	r.waitState(r.human, m.ID, off.id, "notified", 4*time.Second+timelineGap)
	mail := r.teamupMail(r.human)
	if len(mail) != 1 {
		t.Fatalf("the person gets one Teamup message, got %d", len(mail))
	}
	channel := mail[0].ChannelID
	r.f.waitFor(10*time.Second, func() bool { return index(person, "message.accepted", mail[0].ID, 0) >= 0 }, "the person's stream to carry the Teamup mail")
	created, accepted := index(person, "channel.created", channel, 0), index(person, "message.accepted", mail[0].ID, 0)
	if created < 0 || created > accepted {
		t.Errorf("the person's stream carries channel.created for %s before the first mail (created at frame %d, mail at frame %d)", channel, created, accepted)
	}
	time.Sleep(2 * time.Second)
	if index(other, "channel.created", channel, 0) >= 0 || index(other, "message.accepted", mail[0].ID, 0) >= 0 {
		t.Errorf("another member's stream sees neither the channel nor the mail")
	}
	r.send(r.human, []string{off.id}, "request two", 3*time.Second, nil)
	r.f.waitFor(3*time.Second+timelineGap, func() bool { return len(r.teamupMail(r.human)) >= 2 }, "the second Teamup mail")
	time.Sleep(time.Second)
	if n := count(person, "channel.created", channel); n != 1 {
		t.Errorf("a second mail writes no second channel.created: %d for %s", n, channel)
	}
}
