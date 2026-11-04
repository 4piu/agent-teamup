//go:build acceptance && p6one

package followup

// REPLYFROM AT-272: slice A-1..A-7, plus the existing threaded-reply control
// (A-10/R-3). A-8 is the browser case; A-9 is separately scheduled migration
// integration. Real server, real connector tools, scripted MCP clients; no model.
import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

type rfReceipt struct {
	MemberID string  `json:"member_id"`
	Owes     *bool   `json:"owes_reply"`
	State    *string `json:"reply_state"`
}
type rfMessage struct {
	ID        string      `json:"id"`
	ReplyBy   string      `json:"reply_by"`
	ReadState []rfReceipt `json:"read_state"`
}
type rfRoom struct {
	*p52Room
	peers  map[string]*claudeHost
	serial int
}

func newRF(t *testing.T) *rfRoom {
	f := newFixture(t)
	f.up()
	r := &rfRoom{p52Room: &p52Room{t: t, f: f, human: f.sender(), ag: map[string]p4Actor{}}, peers: map[string]*claudeHost{}}
	r.humanID = f.humanID(r.human)
	r.ch = f.channelID(r.human)
	for i, name := range []string{"B", "C", "D"} {
		before := map[string]bool{}
		for _, m := range f.members(r.human) {
			before[m.ID] = true
		}
		h := f.startClaude(fmt.Sprintf("5a1c0de0-0046-4222-8333-%012d", i+1))
		h.join("rf-join-" + name)
		var id string
		for _, m := range f.members(r.human) {
			if !before[m.ID] && m.Kind == "agent" {
				if id != "" {
					t.Fatal("fixture: multiple new agents")
				}
				id = m.ID
			}
		}
		if id == "" {
			t.Fatal("fixture: MCP join created no agent")
		}
		r.peers[name] = h
		r.ag[name] = p4Actor{id: id}
	}
	return r
}
func (r *rfRoom) body(to []string, text string, extra map[string]any) map[string]any {
	b := map[string]any{"channel_id": r.ch, "recipient_member_ids": to, "content": map[string]any{"format": "text/plain", "text": text}, "priority": "normal"}
	for k, v := range extra {
		b[k] = v
	}
	return b
}
func (r *rfRoom) request(to []string, extra map[string]any) rfMessage {
	r.t.Helper()
	r.serial++
	res := r.f.do("POST", "/v1/messages", r.human, r.body(to, fmt.Sprintf("REPLYFROM request %d", r.serial), extra))
	if res.Status != http.StatusCreated {
		r.t.Fatalf("request admission: want 201, got %d %s", res.Status, res.Body)
	}
	var out struct {
		Message rfMessage `json:"message"`
	}
	res.decode(r.t, &out)
	if out.Message.ID == "" {
		r.t.Fatal("admission omitted message ID")
	}
	return out.Message
}
func (r *rfRoom) read(id string) rfMessage {
	r.t.Helper()
	res := r.f.do("GET", "/v1/messages/"+id, r.human, nil)
	if res.Status != 200 {
		r.t.Fatalf("read message: %d %s", res.Status, res.Body)
	}
	var m rfMessage
	res.decode(r.t, &m)
	return m
}
func (r *rfRoom) receipt(m rfMessage, name string) rfReceipt {
	r.t.Helper()
	for _, s := range m.ReadState {
		if s.MemberID == r.ag[name].id {
			return s
		}
	}
	r.t.Fatalf("receipt for %s missing: %+v", name, m)
	return rfReceipt{}
}
func (r *rfRoom) wantOwes(m rfMessage, names ...string) {
	r.t.Helper()
	want := map[string]bool{}
	for _, n := range names {
		want[r.ag[n].id] = true
	}
	for _, s := range m.ReadState {
		if s.Owes == nil {
			r.t.Errorf("receipt %s omits required owes_reply", s.MemberID)
		} else if *s.Owes != want[s.MemberID] {
			r.t.Errorf("receipt %s owes_reply=%v want %v", s.MemberID, *s.Owes, want[s.MemberID])
		}
	}
	for _, n := range []string{"B", "C", "D"} {
		if want[r.ag[n].id] {
			_ = r.receipt(m, n)
		}
	}
}
func (r *rfRoom) answer(name string, to []string, id string, threaded bool) {
	r.t.Helper()
	h := r.peers[name]
	r.serial++
	args := map[string]any{"session_id": h.id, "channel_id": r.ch, "recipient_member_ids": to, "text": "Answer to " + id, "idempotency_key": fmt.Sprintf("rf-answer-%d", r.serial)}
	if threaded {
		args["reply_to_message_id"] = id
	}
	text, bad := h.try("send", args)
	if bad {
		r.t.Fatalf("connector answer refused: %s", text)
	}
}
func (r *rfRoom) afterDeadline(m rfMessage) {
	r.t.Helper()
	deadline, err := time.Parse(time.RFC3339Nano, m.ReplyBy)
	if err != nil {
		r.t.Fatal(err)
	}
	if d := time.Until(deadline.Add(p52Gap)); d > 0 {
		time.Sleep(d)
	}
}
func (r *rfRoom) reminders(name, id string) int {
	r.t.Helper()
	h := r.peers[name]
	text, bad := h.try("history", map[string]any{"session_id": h.id, "after_sequence": 0, "limit": 100})
	if bad {
		r.t.Fatalf("connector history: %s", text)
	}
	// Every relevant mail is shorter than the history excerpt budget. Count the
	// message text once per history item, rather than repeated reads/delivery attempts.
	count := 0
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, "Reply owed to") && strings.Contains(line, id) {
			count++
		}
	}
	return count
}
func TestReplyFromA1OnlyNamedRecipientOwes(t *testing.T) {
	r := newRF(t)
	m := r.request([]string{r.ag["B"].id, r.ag["C"].id, r.ag["D"].id}, map[string]any{"reply_by": time.Now().Add(2 * time.Second).UTC().Format(time.RFC3339Nano), "reply_from_member_ids": []string{r.ag["B"].id}})
	r.wantOwes(m, "B")
	r.afterDeadline(m)
	r.wantOwes(r.read(m.ID), "B")
	for _, n := range []string{"B", "C", "D"} {
		want := 0
		if n == "B" {
			want = 1
		}
		if got := r.reminders(n, m.ID); got != want {
			t.Errorf("%s reminders=%d want %d", n, got, want)
		}
	}
	// A copied recipient must not produce a sender-facing No reply from notice.
	for _, mail := range r.teamupMail(r.human) {
		if strings.Contains(mail.Content.Text, m.ID) && strings.Contains(mail.Content.Text, "No reply from") {
			t.Errorf("unexpected sender escalation: %s", mail.Content.Text)
		}
	}
}
func TestReplyFromA3CitedAnswerToSender(t *testing.T) {
	r := newRF(t)
	m := r.request([]string{r.ag["B"].id}, map[string]any{"reply_within_ms": 2000})
	r.answer("B", []string{r.humanID}, m.ID, false)
	got := r.receipt(r.read(m.ID), "B")
	if got.State == nil || *got.State != "replied" {
		t.Errorf("cited answer before deadline: %+v", got)
	}
	due, _ := time.Parse(time.RFC3339Nano, m.ReplyBy)
	if !time.Now().Before(due) {
		t.Fatal("precondition: answer observation missed deadline")
	}
	r.afterDeadline(m)
	if n := r.reminders("B", m.ID); n != 0 {
		t.Errorf("answered request reminders=%d", n)
	}
	r.wantOwes(r.read(m.ID), "B")
}
func TestReplyFromA4CitationToOtherPersonDoesNotReply(t *testing.T) {
	r := newRF(t)
	m := r.request([]string{r.ag["B"].id}, map[string]any{"reply_within_ms": 2000})
	r.answer("B", []string{r.ag["C"].id}, m.ID, false)
	got := r.receipt(r.read(m.ID), "B")
	if got.State != nil && *got.State == "replied" {
		t.Fatal("citation to C incorrectly replied to A")
	}
	r.afterDeadline(m)
	if n := r.reminders("B", m.ID); n != 1 {
		t.Errorf("unanswered request reminders=%d want 1", n)
	}
}
func TestReplyFromA5CopiedRecipientCitationDoesNotReply(t *testing.T) {
	r := newRF(t)
	m := r.request([]string{r.ag["B"].id, r.ag["C"].id, r.ag["D"].id}, map[string]any{"reply_within_ms": 2000, "reply_from_member_ids": []string{r.ag["B"].id}})
	before := r.receipt(m, "C")
	r.answer("C", []string{r.humanID}, m.ID, false)
	after := r.receipt(r.read(m.ID), "C")
	if before.State != nil || after.State != nil || after.Owes == nil || *after.Owes {
		t.Errorf("copied receipt changed: before=%+v after=%+v", before, after)
	}
	r.afterDeadline(m)
	if n := r.reminders("B", m.ID); n != 1 {
		t.Errorf("B reminders=%d want 1", n)
	}
	if n := r.reminders("C", m.ID); n != 0 {
		t.Errorf("C reminders=%d", n)
	}
}
func TestReplyFromA2A6AdmissionRefusals(t *testing.T) {
	r := newRF(t)
	b, c := r.ag["B"].id, r.ag["C"].id
	question := map[string]any{"answerer_member_id": b, "questions": []map[string]any{{"id": "q", "prompt": "Ready?"}}}
	cases := []struct {
		name         string
		to           []string
		extra        map[string]any
		reason, text string
	}{
		{"without_deadline", []string{b}, map[string]any{"reply_from_member_ids": []string{b}}, "reply_from_without_deadline", "reply_from_member_ids needs reply_by or reply_within_ms."},
		{"not_recipient", []string{b}, map[string]any{"reply_within_ms": 2000, "reply_from_member_ids": []string{c}}, "reply_from_not_recipient", "Everyone in reply_from_member_ids must be a recipient other than you."},
		{"sender", []string{r.humanID, b}, map[string]any{"reply_within_ms": 2000, "reply_from_member_ids": []string{r.humanID}}, "reply_from_not_recipient", "Everyone in reply_from_member_ids must be a recipient other than you."},
		{"A2_required", []string{b, c}, map[string]any{"reply_by": time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano)}, "reply_from_required", "Name who owes the reply in reply_from_member_ids; this message has several recipients."},
		{"no_other_recipient", []string{r.humanID}, map[string]any{"reply_within_ms": 2000}, "reply_from_no_recipient", "A reply deadline needs a recipient other than you."},
		{"not_answerer", []string{b, c}, map[string]any{"reply_within_ms": 2000, "reply_from_member_ids": []string{c}, "question_batch": question}, "reply_from_not_answerer", "A question set's reply is owed by its answerer only."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := r.f.do("POST", "/v1/messages", r.human, r.body(tc.to, "Refusal probe", tc.extra))
			var doc struct {
				Error struct {
					Code, Message string
					Details       struct {
						Reason string `json:"reason"`
					} `json:"details"`
				} `json:"error"`
			}
			if err := json.Unmarshal(res.Body, &doc); err != nil {
				t.Fatal(err)
			}
			if res.Status != 400 || doc.Error.Code != "invalid_reply_deadline" || doc.Error.Message != tc.text || doc.Error.Details.Reason != tc.reason {
				t.Errorf("want 400 invalid_reply_deadline/%s %q, got %d %s", tc.reason, tc.text, res.Status, res.Body)
			}
		})
	}
}
func TestReplyFromA6QuestionAnswererAndNoDeadline(t *testing.T) {
	r := newRF(t)
	b, c := r.ag["B"].id, r.ag["C"].id
	m := r.request([]string{b, c}, map[string]any{"reply_within_ms": 2000, "question_batch": map[string]any{"answerer_member_id": b, "questions": []map[string]any{{"id": "q", "prompt": "Ready?"}}}})
	r.wantOwes(m, "B")
	plain := r.request([]string{b, c}, nil)
	r.wantOwes(plain)
}
func TestReplyFromA7ConnectorHeadingsAndSend(t *testing.T) {
	r := newRF(t)
	h := r.peers["B"]
	text, bad := h.try("send", map[string]any{"session_id": h.id, "channel_id": r.ch, "recipient_member_ids": []string{r.ag["C"].id, r.ag["D"].id}, "reply_from_member_ids": []string{r.ag["C"].id}, "reply_within_ms": 60000, "text": "Connector request", "idempotency_key": "rf-connector-request"})
	if bad {
		t.Fatalf("connector reply_from send: %s", text)
	}
	id := regexp.MustCompile(`msg_[0-9a-z]{26}`).FindString(text)
	if id == "" {
		t.Fatalf("send result omitted ID: %s", text)
	}
	r.wantOwes(r.read(id), "C")
	for _, n := range []string{"C", "D"} {
		peer := r.peers[n]
		for _, tool := range []string{"inbox", "message"} {
			args := map[string]any{"session_id": peer.id}
			if tool == "message" {
				args["id"] = id
			} else {
				args["after_sequence"] = 0
				args["limit"] = 100
			}
			out, err := peer.try(tool, args)
			if err {
				t.Fatalf("%s %s: %s", n, tool, out)
			}
			if !strings.Contains(out, id) {
				t.Errorf("%s %s omitted request: %s", n, tool, out)
			}
			if strings.Contains(out, "Reply by") != (n == "C") {
				t.Errorf("%s %s Reply by mismatch: %s", n, tool, out)
			}
		}
	}
}
func TestReplyFromA10ThreadedReplyStillCounts(t *testing.T) {
	r := newRF(t)
	m := r.request([]string{r.ag["B"].id}, map[string]any{"reply_within_ms": 2000})
	r.answer("B", []string{r.humanID}, m.ID, true)
	got := r.receipt(r.read(m.ID), "B")
	if got.State == nil || *got.State != "replied" {
		t.Fatalf("threaded reply: %+v", got)
	}
}

// A-7's landing boundary uses the real admitted wire document and the shared
// native landing planner. The MCP case above separately crosses the actual
// selected connector executable for send, inbox and message. No app/model is
// needed to inspect the text that is handed to the native route.
func TestReplyFromA7LandingHeading(t *testing.T) {
	r := newRF(t)
	m := r.request([]string{r.ag["B"].id, r.ag["C"].id, r.ag["D"].id}, map[string]any{"reply_by": time.Now().Add(2 * time.Second).UTC().Format(time.RFC3339Nano), "reply_from_member_ids": []string{r.ag["B"].id}})
	res := r.f.do("GET", "/v1/messages/"+m.ID, r.human, nil)
	if res.Status != 200 {
		t.Fatalf("landing input: %d %s", res.Status, res.Body)
	}
	var wire connectorchat.Message
	res.decode(t, &wire)
	for _, name := range []string{"B", "C"} {
		cfg := connectorchat.LandingSettings{MessageCount: 1, RouteCapacity: 65536, BatchID: "rf-landing-" + name, Attempt: 1, SelfMemberID: r.ag[name].id, App: "claude"}
		plan := connectorchat.PlanLanding(connectorchat.LandingSummary{ThroughSequence: wire.AcceptedSequence, Count: 1}, []connectorchat.Message{wire}, connectorchat.EmptyDeliveryRecord(), cfg, func(p connectorchat.Prompt) int { return len(p.Text) })
		if plan.Err != nil || plan.Batch == nil {
			t.Fatalf("%s landing not produced: %v", name, plan.Err)
		}
		heading := ""
		for _, line := range strings.Split(plan.Prompt.Text, "\n") {
			if strings.HasPrefix(line, "— "+m.ID+" ·") {
				heading = line
				break
			}
		}
		if heading == "" {
			t.Fatalf("%s landing omitted message heading: %s", name, plan.Prompt.Text)
		}
		if strings.Contains(heading, " · Reply by ") != (name == "B") {
			t.Errorf("%s landing heading: %s", name, heading)
		}
	}
}
