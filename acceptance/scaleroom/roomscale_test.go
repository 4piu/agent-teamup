//go:build acceptance

package scaleroom

// ROOMSCALE acceptance (spec implementation/2026-11-04-roomscale-room-reads-
// at-scale-contract-claude.md, interfaces/roomscale.yaml): A-1 to A-5 and A-8
// on the contract's scale fixture; A-6 (migration on a live snapshot copy) is
// the integration rehearsal and A-7 the existing history, inbox, search and
// connector cases plus conformance.
//
// The fixture: one channel of 100 000 messages and nine of 10 000; the person
// is a recipient of 60 % of the messages not sent by them and has 50 000
// unread across all ten channels (1 in 50 urgent); 20 000 messages mention
// the person; the person sent 10 000 messages, 3 000 of which have a reply;
// 50 000 messages in the nine small channels carry the term alphaterm, and 3 in
// the big one; 5 000 question batches the person answered. The members and
// channels are made through the routes, the history is written straight into
// the room's database with the columns of the schema under test (the base's
// tables and the candidate's differ in the three ROOMSCALE columns).
//
// "Same results as at the base" is checked against a golden record: a run on
// the base with RS_RECORD=1 writes the ID lists to RS_GOLDEN, a run on the
// candidate compares with them. The fixture is deterministic, so message IDs
// and order are identical across builds.
//
// Run: SR_BINARY=... SR_EXPECTED_SHA256=... [RS_RECORD=1] RS_GOLDEN=<dir>
//   go test -tags acceptance -count=1 -timeout 120m -v -run 'TestRS' ./acceptance/scaleroom

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

const (
	rsBig     = 100000
	rsSmallCh = 10000
	rsUnread  = 50000
	rsMention = 20000
	rsReplies = 3000
	rsAlpha   = 50000
	rsAnswers = 5000
)

func rsTotal() int { return rsBig + 9*rsSmallCh }

type rsInfo struct {
	Person   string
	Agents   []string
	Channels []string
}

func rsGolden() string {
	dir := os.Getenv("RS_GOLDEN")
	if dir == "" {
		dir = "/home/foo/Documents/Project/teamup-work/logs/ROOMSCALE/golden"
	}
	return dir
}

// rsCompare writes the list when RS_RECORD is set, else compares it with the
// recorded one.
func rsCompare(t *testing.T, name string, got []string) {
	t.Helper()
	path := filepath.Join(rsGolden(), name+".json")
	if os.Getenv("RS_RECORD") != "" {
		if err := os.MkdirAll(rsGolden(), 0o755); err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(got)
		if err := os.WriteFile(path, raw, 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("recorded %s: %d IDs", name, len(got))
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Errorf("%s: no recorded base result at %s (run on the base with RS_RECORD=1)", name, path)
		return
	}
	var want []string
	_ = json.Unmarshal(raw, &want)
	if !reflect.DeepEqual(got, want) {
		first := -1
		for i := 0; i < len(got) && i < len(want); i++ {
			if got[i] != want[i] {
				first = i
				break
			}
		}
		t.Errorf("%s: differs from the base: %d IDs against %d recorded, first difference at %d", name, len(got), len(want), first)
	} else {
		t.Logf("%s: %d IDs identical to the base", name, len(got))
	}
}

// ---- the fixture -----------------------------------------------------------

func rsRoom(t *testing.T) (*fixture, rsInfo) {
	t.Helper()
	sum, _ := sha256File2(binary)
	key := fmt.Sprintf("rs2-%s-%d", sum[:12], rsTotal())
	dir := filepath.Join(templateRoot(), key)
	if _, err := os.Stat(filepath.Join(dir, "done")); err != nil {
		rsBuildTemplate(t, dir)
	}
	f := newFixture(t)
	f.limit = 3 * time.Minute
	copyFile(t, filepath.Join(dir, "project.json"), filepath.Join(f.teamup(), "project.json"))
	copyFile(t, filepath.Join(dir, "room.sqlite3"), filepath.Join(f.teamup(), "data", "room.sqlite3"))
	var info rsInfo
	db := f.openDB("ro")
	defer db.Close()
	rows, _ := db.Query(`SELECT member_id, kind FROM members WHERE kind IN ('agent','human') ORDER BY created_at_us, member_id`)
	for rows.Next() {
		var id, kind string
		_ = rows.Scan(&id, &kind)
		if kind == "human" {
			info.Person = id
		} else {
			info.Agents = append(info.Agents, id)
		}
	}
	rows.Close()
	rows, _ = db.Query(`SELECT channel_id FROM channels WHERE kind='room' ORDER BY is_global DESC, created_at_us, channel_id`)
	for rows.Next() {
		var id string
		_ = rows.Scan(&id)
		info.Channels = append(info.Channels, id)
	}
	rows.Close()
	return f, info
}

func rsBuildTemplate(t *testing.T, dir string) {
	t.Helper()
	started := time.Now()
	f := newFixture(t)
	f.up()
	op := f.sender()
	for i := 0; i < 30; i++ {
		f.enroll(fmt.Sprintf("rs-agent-%02d", i), fmt.Sprintf("RS Agent %02d", i))
	}
	for i := 0; i < 9; i++ {
		if r := f.do(http.MethodPost, "/v1/channels", op, map[string]any{"name": fmt.Sprintf("rs-room-%d", i)}); r.Status != http.StatusCreated {
			t.Fatalf("fixture precondition: create channel %d: %d %s", i, r.Status, r.Body)
		}
	}
	f.down()
	db := f.openDB("rwc")
	defer db.Close()
	if _, err := db.Exec(`PRAGMA foreign_keys=OFF`); err != nil {
		t.Fatal(err)
	}
	var agents, channels []string
	var person string
	rows, _ := db.Query(`SELECT member_id, kind FROM members WHERE kind IN ('agent','human') ORDER BY created_at_us, member_id`)
	for rows.Next() {
		var id, kind string
		_ = rows.Scan(&id, &kind)
		if kind == "human" {
			person = id
		} else {
			agents = append(agents, id)
		}
	}
	rows.Close()
	rows, _ = db.Query(`SELECT channel_id FROM channels WHERE kind='room' ORDER BY is_global DESC, created_at_us, channel_id`)
	for rows.Next() {
		var id string
		_ = rows.Scan(&id)
		channels = append(channels, id)
	}
	rows.Close()
	if len(agents) != 30 || person == "" || len(channels) != 10 {
		t.Fatalf("fixture precondition: %d agents, person %q, %d channels", len(agents), person, len(channels))
	}
	var seq int64
	if err := db.QueryRow(`SELECT next FROM project_sequence`).Scan(&seq); err != nil {
		t.Fatal(err)
	}
	var projectID string
	_ = db.QueryRow(`SELECT project_id FROM project_metadata`).Scan(&projectID)
	// the three ROOMSCALE columns exist on the candidate and are written as admission writes them
	rcptChannel := hasColumn(db, "message_receipts", "channel_id")
	mentionSeq := hasColumn(db, "message_mentions", "accepted_sequence")
	replySender := hasColumn(db, "messages", "reply_to_sender_member_id")
	openDeadline := hasColumn(db, "message_receipts", "open_reply_by_us")

	n := rsTotal()
	chanOf := func(i int) int {
		if i < rsBig {
			return 0
		}
		return 1 + (i-rsBig)/rsSmallCh
	}
	isPerson := func(i int) bool { return i%19 == 0 }
	received := func(i int) bool { return i%5 < 3 && !isPerson(i) }
	// Bresenham picks: exactly k of the m candidates, spread evenly
	pick := func(rank, m, k int) bool { return (rank+1)*k/m > rank*k/m }
	nReceived, nNonPerson, nEligible := 0, 0, 0
	for i := 0; i < n; i++ {
		if received(i) {
			nReceived++
		}
		if !isPerson(i) {
			nNonPerson++
		}
		if isPerson(i) && i+1 < n && chanOf(i) == chanOf(i+1) {
			nEligible++
		}
	}
	replyTo := map[int]int{} // reply message index -> replied-to message index
	rank := 0
	for i := 0; i < n; i++ {
		if isPerson(i) && i+1 < n && chanOf(i) == chanOf(i+1) {
			if pick(rank, nEligible, rsReplies) {
				replyTo[i+1] = i
			}
			rank++
		}
	}
	rng := rand.New(rand.NewSource(20261105))
	nowUS := time.Now().UnixMicro()
	startUS := nowUS - int64(30*day/time.Microsecond)
	spanUS := nowUS - startUS - int64(time.Hour/time.Microsecond)
	if _, err := db.Exec(`UPDATE durable_events SET committed_at_us = ? + sequence WHERE sequence < ?`, startUS-int64(time.Hour/time.Microsecond), seq); err != nil {
		t.Fatal(err)
	}
	msgSeqOf := func(i int) int64 { return seq + int64(i) }

	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	var (
		insEvent, insMsg, insRcpt, insReceipt, insMention *sql.Stmt
	)
	msgCols := "message_id,accepted_sequence,sender_member_id,channel_id,content_format,content_text,priority,reply_to_message_id,created_at_us"
	msgVals := "?,?,?,?,'text/plain',?,?,?,?"
	if replySender {
		msgCols += ",reply_to_sender_member_id"
		msgVals += ",?"
	}
	rcptCols, rcptVals := "message_id,member_id,accepted_sequence,seen_at_us", "?,?,?,?"
	if rcptChannel {
		rcptCols += ",channel_id"
		rcptVals += ",?"
	}
	if openDeadline {
		rcptCols += ",open_reply_by_us"
		rcptVals += ",NULL"
	}
	mentionCols, mentionVals := "message_id,position,start,length,kind,target_id,source,rule_id,created_at_us", "?,0,0,?,'member',?, 'author', NULL, ?"
	if mentionSeq {
		mentionCols += ",accepted_sequence"
		mentionVals += ",?"
	}
	prepare := func() {
		var e error
		prep := func(q string) *sql.Stmt {
			s, err := tx.Prepare(q)
			if err != nil {
				e = err
			}
			return s
		}
		insEvent = prep(`INSERT INTO durable_events(sequence,event_id,event_type,schema_version,committed_at_us,actor_role,actor_member_id,affected_entity_type,affected_entity_id,operation,payload_json) VALUES(?,?,?,?,?,?,?,?,?,?,'{}')`)
		insMsg = prep(`INSERT INTO messages(` + msgCols + `) VALUES(` + msgVals + `)`)
		insRcpt = prep(`INSERT INTO message_recipients(message_id,recipient_member_id,accepted_sequence) VALUES(?,?,?)`)
		insReceipt = prep(`INSERT INTO message_receipts(` + rcptCols + `) VALUES(` + rcptVals + `)`)
		insMention = prep(`INSERT INTO message_mentions(` + mentionCols + `) VALUES(` + mentionVals + `)`)
		if e != nil {
			t.Fatal(e)
		}
	}
	prepare()
	exec := func(s *sql.Stmt, args ...any) {
		if _, err := s.Exec(args...); err != nil {
			t.Fatal(err)
		}
	}
	recvRank, mentionRank := 0, 0
	for i := 0; i < n; i++ {
		tUS := startUS + int64(i)*spanUS/int64(n)
		msgID := "msg_" + hex26(int64(i+1))
		sender := agents[rng.Intn(30)]
		role := "agent"
		if isPerson(i) {
			sender, role = person, "operator"
		}
		ch := channels[chanOf(i)]
		text := fmt.Sprintf("message %d about topic t%d", i, i%50)
		if i >= rsBig && (i-rsBig)%9 < 5 {
			text += " alphaterm" // 50 000 in the nine small channels
		}
		if i == 500 || i == 50000 || i == 99000 {
			text += " alphaterm" // 3 in the big channel
		}
		mentions := false
		if !isPerson(i) {
			if pick(mentionRank, nNonPerson, rsMention) {
				mentions = true
				text = "@person " + text
			}
			mentionRank++
		}
		prio := "normal"
		if i%50 == 11 {
			prio = "urgent"
		}
		var replyID any
		var replySenderID any
		if r, ok := replyTo[i]; ok {
			replyID = "msg_" + hex26(int64(r+1))
			replySenderID = person
		}
		evSeq := msgSeqOf(i)
		exec(insEvent, evSeq, "evt_"+hex26(evSeq), "message.accepted", 1, tUS, role, sender, "message", msgID, "message.create")
		args := []any{msgID, evSeq, sender, ch, text, prio, replyID, tUS}
		if replySender {
			args = append(args, replySenderID)
		}
		exec(insMsg, args...)
		// the person: a recipient of the received set, 50 000 of them unread
		if received(i) {
			exec(insRcpt, msgID, person, evSeq)
			var seen any
			if !pick(recvRank, nReceived, rsUnread) {
				seen = tUS + 60_000_000
			}
			ra := []any{msgID, person, evSeq, seen}
			if rcptChannel {
				ra = append(ra, ch)
			}
			exec(insReceipt, ra...)
			recvRank++
		}
		// one agent recipient, seen
		agent := agents[(i+7)%30]
		if agent != sender {
			exec(insRcpt, msgID, agent, evSeq)
			ra := []any{msgID, agent, evSeq, tUS + 30_000_000}
			if rcptChannel {
				ra = append(ra, ch)
			}
			exec(insReceipt, ra...)
		}
		if mentions {
			ma := []any{msgID, 7, person, tUS}
			if mentionSeq {
				ma = append(ma, evSeq)
			}
			exec(insMention, ma...)
		}
		if i%20000 == 19999 {
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			if tx, err = db.Begin(); err != nil {
				t.Fatal(err)
			}
			prepare()
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	// 5 000 answered question batches of the person, on messages from the small channels
	tx, err = db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	insQB, err := tx.Prepare(`INSERT INTO question_batches(message_id,answerer_member_id,state,questions_json,answers_json,created_sequence,closed_sequence,closed_by_member_id,closed_at_us,reply_status,reply_message_id) VALUES(?,?, 'answered','[]','[]',?,?,?,?, 'sent', ?)`)
	if err != nil {
		t.Fatal(err)
	}
	for k := 0; k < rsAnswers; k++ {
		i := rsBig + k*17 + 1 // message index in the small channels
		reply := i + 1
		if chanOf(reply) != chanOf(i) {
			reply = i - 1
		}
		if _, err := insQB.Exec("msg_"+hex26(int64(i+1)), person, msgSeqOf(i), msgSeqOf(i)+3, person, startUS+int64(i)*spanUS/int64(n)+5_000_000, "msg_"+hex26(int64(reply+1))); err != nil {
			t.Fatal(err)
		}
	}
	// and three open ones
	insOpen, err := tx.Prepare(`INSERT INTO question_batches(message_id,answerer_member_id,state,questions_json,created_sequence) VALUES(?,?, 'open','[]',?)`)
	if err != nil {
		t.Fatal(err)
	}
	for k := 0; k < 3; k++ {
		i := 188000 + k
		if _, err := insOpen.Exec("msg_"+hex26(int64(i+1)), person, msgSeqOf(i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	seq += int64(n)
	if _, err := db.Exec(`UPDATE project_sequence SET next=?`, seq); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE sqlite_sequence SET seq=? WHERE name='durable_events'`, seq-1); err != nil {
		t.Fatal(err)
	}
	var bad int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_foreign_key_check`).Scan(&bad); err != nil || bad != 0 {
		t.Fatalf("fixture precondition: foreign_key_check %d rows (%v)", bad, err)
	}
	// the fixture's own counts
	count := func(q string, args ...any) int64 {
		var c int64
		if err := db.QueryRow(q, args...).Scan(&c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	checks := []struct {
		what string
		got  int64
		want int64
	}{
		{"messages in the big channel", count(`SELECT count(*) FROM messages WHERE channel_id=?`, channels[0]), rsBig},
		{"unread of the person", count(`SELECT count(*) FROM message_receipts WHERE member_id=? AND seen_at_us IS NULL`, person), rsUnread},
		{"mentions of the person", count(`SELECT count(*) FROM message_mentions WHERE target_id=?`, person), rsMention},
		{"messages sent by the person", count(`SELECT count(*) FROM messages WHERE sender_member_id=?`, person), int64(n+18) / 19},
		{"replies to the person", count(`SELECT count(*) FROM messages WHERE reply_to_message_id IS NOT NULL`), rsReplies},
		{"alphaterm elsewhere", count(`SELECT count(*) FROM messages WHERE channel_id<>? AND content_text LIKE '%alphaterm%'`, channels[0]), rsAlpha},
		{"alphaterm in the big channel", count(`SELECT count(*) FROM messages WHERE channel_id=? AND content_text LIKE '%alphaterm%'`, channels[0]), 3},
		{"answered batches", count(`SELECT count(*) FROM question_batches WHERE state='answered'`), rsAnswers},
		{"answered batch replies in their batch's channel", count(`SELECT count(*) FROM question_batches q JOIN messages batch ON batch.message_id=q.message_id JOIN messages reply ON reply.message_id=q.reply_message_id WHERE q.state='answered' AND batch.channel_id=reply.channel_id`), rsAnswers},
		{"open batches", count(`SELECT count(*) FROM question_batches WHERE state='open'`), 3},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Fatalf("fixture precondition: %s = %d, want %d", c.what, c.got, c.want)
		}
	}
	db.Close()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	copyFile(t, filepath.Join(f.teamup(), "project.json"), filepath.Join(dir, "project.json"))
	copyFile(t, filepath.Join(f.teamup(), "data", "room.sqlite3"), filepath.Join(dir, "room.sqlite3"))
	_ = os.WriteFile(filepath.Join(dir, "done"), []byte(projectID+"\n"), 0o600)
	t.Logf("SCALE ROOMSCALE template built in %s: %d messages, %d unread, %d mentions, %d answered batches", time.Since(started).Round(time.Second), n, rsUnread, rsMention, rsAnswers)
	_ = sha256.Sum256
	_ = strings.TrimSpace
	_ = sort.Strings
}

// ---- reading helpers -------------------------------------------------------

type rsMessage struct {
	ID               string `json:"id"`
	ChannelID        string `json:"channel_id"`
	Priority         string `json:"priority"`
	AcceptedSequence int64  `json:"accepted_sequence"`
}

type rsPage struct {
	Messages        []rsMessage `json:"messages"`
	HasMore         bool        `json:"has_more"`
	NextAfter       *int64      `json:"next_after_sequence"`
	NextAtOrBefore  *int64      `json:"next_at_or_before_sequence"`
	UnseenTotal     int64       `json:"unseen_total"`
	UnseenUrgent    int64       `json:"unseen_urgent"`
	ThroughSequence int64       `json:"through_sequence"`
}

func (p rsPage) ids() []string {
	out := make([]string, 0, len(p.Messages))
	for _, m := range p.Messages {
		out = append(out, m.ID)
	}
	return out
}

// cursor is the query parameter that fetches the page after this one.
func (p rsPage) cursor() string {
	switch {
	case p.NextAtOrBefore != nil:
		return fmt.Sprintf("&at_or_before_sequence=%d", *p.NextAtOrBefore)
	case p.NextAfter != nil:
		return fmt.Sprintf("&after_sequence=%d", *p.NextAfter)
	}
	return ""
}

func rsGet(t *testing.T, f *fixture, handle, path string) (rsPage, apiResult) {
	t.Helper()
	r := f.do(http.MethodGet, path, handle, nil)
	var p rsPage
	if r.Status == http.StatusOK {
		_ = json.Unmarshal(r.Body, &p)
	}
	return p, r
}

// rsBest is the server's work for one request: the fastest of ten answers
// ("warm cache") less the fastest of ten answers to a trivial authenticated
// request (GET /v1/members/{id}), which is the cost every request carries here
// before it does any work (about 30 ms on this machine). The spec's bounds are
// server side.
func rsBest(t *testing.T, f *fixture, handle, path string) time.Duration {
	t.Helper()
	work := rsFastest(t, f, handle, path)
	floor := rsFastest(t, f, handle, "/v1/members/"+rsPersonOf(f))
	t.Logf("timing %s: %s, fixed cost %s, work %s", path, work.Round(time.Millisecond), floor.Round(time.Millisecond), (work - floor).Round(time.Millisecond))
	if work < floor {
		return 0
	}
	return work - floor
}

var rsPersonCache = map[*fixture]string{}

func rsPersonOf(f *fixture) string {
	if id, ok := rsPersonCache[f]; ok {
		return id
	}
	db := f.openDB("ro")
	defer db.Close()
	var id string
	_ = db.QueryRow(`SELECT member_id FROM members WHERE kind='human' LIMIT 1`).Scan(&id)
	rsPersonCache[f] = id
	return id
}

func rsFastest(t *testing.T, f *fixture, handle, path string) time.Duration {
	t.Helper()
	var best time.Duration
	for i := 0; i < 10; i++ {
		started := time.Now()
		r := f.do(http.MethodGet, path, handle, nil)
		d := time.Since(started)
		if r.Status != http.StatusOK {
			t.Fatalf("GET %s = %d %.200s", path, r.Status, r.Body)
		}
		if i == 0 || d < best {
			best = d
		}
	}
	return best
}

// rsWalk follows a history query to its end and returns every page's cursor
// path and IDs.
func rsWalk(t *testing.T, f *fixture, handle, base string) (paths []string, pages [][]string) {
	t.Helper()
	path := base
	for {
		p, r := rsGet(t, f, handle, path)
		if r.Status != http.StatusOK {
			t.Fatalf("GET %s = %d %.200s", path, r.Status, r.Body)
		}
		paths = append(paths, path)
		pages = append(pages, p.ids())
		if !p.HasMore || p.cursor() == "" {
			return
		}
		path = base + p.cursor()
	}
}

func rsBound(t *testing.T, what string, got, limit time.Duration) {
	t.Helper()
	t.Logf("%s: %s (bound %s)", what, got.Round(time.Millisecond), limit)
	if got > limit {
		t.Errorf("%s took %s; the bound is %s", what, got.Round(time.Millisecond), limit)
	}
}

// ---- A-1 -------------------------------------------------------------------

// A-1 (B-2, B-6): the unread summary equals paging the whole inbox and answers
// within 100 ms.
func TestRSA1UnreadSummary(t *testing.T) {
	f, info := rsRoom(t)
	f.up()
	op := f.sender()
	// the whole inbox, 100 at a time
	type perChannel struct {
		n     int64
		first rsMessage
	}
	want := map[string]*perChannel{}
	var urgent, total int64
	var unseenTotal, unseenUrgent int64
	path := "/v1/members/" + info.Person + "/inbox?limit=100"
	for {
		p, r := rsGet(t, f, op, path)
		if r.Status != http.StatusOK {
			t.Fatalf("GET %s = %d %.200s", path, r.Status, r.Body)
		}
		unseenTotal, unseenUrgent = p.UnseenTotal, p.UnseenUrgent
		for _, m := range p.Messages {
			c := want[m.ChannelID]
			if c == nil {
				c = &perChannel{first: m}
				want[m.ChannelID] = c
			}
			c.n++
			total++
			if m.Priority == "urgent" {
				urgent++
			}
		}
		if !p.HasMore || p.NextAfter == nil {
			break
		}
		path = fmt.Sprintf("/v1/members/%s/inbox?limit=100&after_sequence=%d", info.Person, *p.NextAfter)
	}
	if total != rsUnread {
		t.Fatalf("fixture precondition: the inbox pages hold %d messages, want %d", total, rsUnread)
	}
	if unseenTotal != total || unseenUrgent != urgent {
		t.Errorf("B-6: the inbox's unseen_total/unseen_urgent are %d/%d; paging it gives %d/%d", unseenTotal, unseenUrgent, total, urgent)
	}
	summaryPath := "/v1/members/" + info.Person + "/unread"
	r := f.do(http.MethodGet, summaryPath, op, nil)
	if r.Status != http.StatusOK {
		t.Fatalf("A-1: GET %s = %d %.200s", summaryPath, r.Status, r.Body)
	}
	var s struct {
		Through  int64 `json:"through_sequence"`
		Total    int64 `json:"total"`
		Urgent   int64 `json:"urgent"`
		Channels []struct {
			ChannelID string `json:"channel_id"`
			Unread    int64  `json:"unread"`
			FirstID   string `json:"first_unread_message_id"`
			FirstSeq  int64  `json:"first_unread_sequence"`
		} `json:"channels"`
	}
	r.decode(t, &s)
	if s.Total != total || s.Urgent != urgent {
		t.Errorf("A-1: summary total/urgent %d/%d, paged inbox %d/%d", s.Total, s.Urgent, total, urgent)
	}
	if len(s.Channels) != len(want) {
		t.Errorf("A-1: summary lists %d channels, the paged inbox has unread in %d", len(s.Channels), len(want))
	}
	ids := make([]string, 0, len(s.Channels))
	for _, c := range s.Channels {
		ids = append(ids, c.ChannelID)
		w := want[c.ChannelID]
		if w == nil {
			t.Errorf("A-1: summary lists channel %s, which has nothing unread", c.ChannelID)
			continue
		}
		if c.Unread != w.n || c.FirstID != w.first.ID || c.FirstSeq != w.first.AcceptedSequence {
			t.Errorf("A-1: channel %s: summary unread %d first %s (%d), paged inbox %d first %s (%d)", c.ChannelID, c.Unread, c.FirstID, c.FirstSeq, w.n, w.first.ID, w.first.AcceptedSequence)
		}
	}
	if !sort.StringsAreSorted(ids) {
		t.Errorf("A-1: channels are not in channel ID order: %v", ids)
	}
	if s.Through < 1 {
		t.Errorf("A-1: through_sequence %d", s.Through)
	}
	rsBound(t, "A-1: unread summary", rsBest(t, f, op, summaryPath), 100*time.Millisecond)
}

// ---- A-2, A-3, A-4 ---------------------------------------------------------

func rsPaged(t *testing.T, name, base string, deepPage int, bound time.Duration) {
	f, info := rsRoom(t)
	f.up()
	op := f.operator()
	base = strings.ReplaceAll(base, "{person}", url.QueryEscape(info.Person))
	base = strings.ReplaceAll(base, "{big}", url.QueryEscape(info.Channels[0]))
	paths, pages := rsWalk(t, f, op, base)
	t.Logf("%s: %d pages", name, len(pages))
	if deepPage >= len(pages) {
		t.Fatalf("fixture precondition: %s has %d pages, want more than %d", name, len(pages), deepPage)
	}
	var flat []string
	for _, p := range pages {
		flat = append(flat, p...)
	}
	rsCompare(t, name, flat)
	for label, i := range map[string]int{"first page": 0, "deep page": deepPage, "last page": len(pages) - 1} {
		rsBound(t, name+" "+label, rsBest(t, f, op, paths[i]), bound)
	}
}

// A-2 (B-3): Mentions, the first page, a page 10 000 mentions back, the last.
func TestRSA2Mentions(t *testing.T) {
	rsPaged(t, "a2-mentions", "/v1/messages?limit=50&mentions_member_id={person}", 10000/50, 30*time.Millisecond)
}

// A-3 (B-4): For you, the first page and a deep page.
func TestRSA3ForYou(t *testing.T) {
	rsPaged(t, "a3-foryou", "/v1/messages?limit=50&involving_member_id={person}", 100, 30*time.Millisecond)
}

// A-4 (B-5): one-channel search, a rare term here (3 matches, 50 000 elsewhere)
// and a common one.
func TestRSA4ChannelSearch(t *testing.T) {
	f, info := rsRoom(t)
	f.up()
	op := f.operator()
	big := url.QueryEscape(info.Channels[0])
	rare := "/v1/messages?limit=50&q=alphaterm&channel_id=" + big
	_, pages := rsWalk(t, f, op, rare)
	var flat []string
	for _, p := range pages {
		flat = append(flat, p...)
	}
	if len(flat) != 3 {
		t.Errorf("A-4: alphaterm in the big channel matches %d messages, want 3", len(flat))
	}
	rsCompare(t, "a4-rare", flat)
	rsBound(t, "A-4: rare term in the big channel", rsBest(t, f, op, rare), 100*time.Millisecond)
	common := "/v1/messages?limit=50&q=message&channel_id=" + big
	p, r := rsGet(t, f, op, common)
	if r.Status != http.StatusOK {
		t.Fatalf("GET %s = %d %.200s", common, r.Status, r.Body)
	}
	pageTwo, _ := rsGet(t, f, op, common+p.cursor())
	rsCompare(t, "a4-common", append(p.ids(), pageTwo.ids()...))
	rsBound(t, "A-4: common term in the big channel", rsBest(t, f, op, common), 100*time.Millisecond)
}

// ---- A-5 -------------------------------------------------------------------

// A-5 (B-1, B-2): a message, a reply and a mention are admitted after the
// migration; their columns are set, and the summary moves with them and with
// Seen.
func TestRSA5Admission(t *testing.T) {
	f, info := rsRoom(t)
	f.up()
	person := f.sender()
	conn := f.connect("rs-agent-00", "RS Agent 00", nil)
	if conn.Handle == "" {
		t.Fatalf("fixture precondition: connect as the first fixture agent: %d %.200s", conn.Result.Status, conn.Result.Body)
	}
	summary := func() (total int64, perChannel map[string]int64) {
		r := f.do(http.MethodGet, "/v1/members/"+info.Person+"/unread", person, nil)
		if r.Status != http.StatusOK {
			t.Fatalf("GET unread = %d %.200s", r.Status, r.Body)
		}
		var s struct {
			Total    int64 `json:"total"`
			Channels []struct {
				ChannelID string `json:"channel_id"`
				Unread    int64  `json:"unread"`
			} `json:"channels"`
		}
		r.decode(t, &s)
		perChannel = map[string]int64{}
		for _, c := range s.Channels {
			perChannel[c.ChannelID] = c.Unread
		}
		return s.Total, perChannel
	}
	before, beforeCh := summary()
	// the person's own message, to reply to
	own := f.post(person, info.Channels[2], info.Agents[0], "a question from the person", nil)
	reply := f.do(http.MethodPost, "/v1/messages", conn.Handle, map[string]any{
		"channel_id": info.Channels[2], "recipient_member_ids": []string{info.Person}, "reply_to_message_id": own.ID,
		"content": map[string]any{"format": "text/plain", "text": "an answer"},
	})
	if reply.Status != http.StatusCreated {
		t.Fatalf("fixture precondition: reply = %d %.300s", reply.Status, reply.Body)
	}
	var sentDoc struct {
		Message struct {
			ID               string `json:"id"`
			AcceptedSequence int64  `json:"accepted_sequence"`
		} `json:"message"`
	}
	reply.decode(t, &sentDoc)
	sent := sentDoc.Message
	mention := f.do(http.MethodPost, "/v1/messages", conn.Handle, map[string]any{
		"channel_id": info.Channels[3], "recipient_member_ids": []string{info.Person},
		"content":  map[string]any{"format": "text/plain", "text": "hello @Person"},
		"mentions": []any{map[string]any{"start": 6, "length": 7, "kind": "member", "id": info.Person}},
	})
	if mention.Status != http.StatusCreated {
		t.Fatalf("fixture precondition: mention message = %d %.300s", mention.Status, mention.Body)
	}
	var sentDoc2 struct {
		Message struct {
			ID               string `json:"id"`
			AcceptedSequence int64  `json:"accepted_sequence"`
		} `json:"message"`
	}
	mention.decode(t, &sentDoc2)
	sent2 := sentDoc2.Message
	// the columns, read from the room's database
	db := f.openDB("ro")
	var rch sql.NullString
	if err := db.QueryRow(`SELECT channel_id FROM message_receipts WHERE message_id=? AND member_id=?`, sent.ID, info.Person).Scan(&rch); err != nil || rch.String != info.Channels[2] {
		t.Errorf("B-1: the reply's receipt channel_id = %q (%v), want %s", rch.String, err, info.Channels[2])
	}
	var rs sql.NullString
	if err := db.QueryRow(`SELECT reply_to_sender_member_id FROM messages WHERE message_id=?`, sent.ID).Scan(&rs); err != nil || rs.String != info.Person {
		t.Errorf("B-1: the reply's reply_to_sender_member_id = %q (%v), want %s", rs.String, err, info.Person)
	}
	var plain sql.NullString
	if err := db.QueryRow(`SELECT reply_to_sender_member_id FROM messages WHERE message_id=?`, own.ID).Scan(&plain); err != nil || plain.Valid {
		t.Errorf("B-1: a message that isn't a reply has reply_to_sender_member_id %q (%v), want NULL", plain.String, err)
	}
	var mseq sql.NullInt64
	if err := db.QueryRow(`SELECT accepted_sequence FROM message_mentions WHERE message_id=? AND target_id=?`, sent2.ID, info.Person).Scan(&mseq); err != nil || mseq.Int64 != sent2.AcceptedSequence {
		t.Errorf("B-1: the mention's accepted_sequence = %d (%v), want %d", mseq.Int64, err, sent2.AcceptedSequence)
	}
	db.Close()
	after, afterCh := summary()
	if after != before+2 || afterCh[info.Channels[2]] != beforeCh[info.Channels[2]]+1 || afterCh[info.Channels[3]] != beforeCh[info.Channels[3]]+1 {
		t.Errorf("B-2: after two messages to the person the summary reads total %d (was %d), channels %v (were %v)", after, before, afterCh, beforeCh)
	}
	seen := f.do(http.MethodPost, "/v1/members/"+info.Person+"/inbox:seen", person, map[string]any{"ids": []string{sent.ID}})
	if seen.Status != http.StatusOK {
		t.Fatalf("fixture precondition: Seen = %d %.300s", seen.Status, seen.Body)
	}
	done, doneCh := summary()
	if done != before+1 || doneCh[info.Channels[2]] != beforeCh[info.Channels[2]] || doneCh[info.Channels[3]] != beforeCh[info.Channels[3]]+1 {
		t.Errorf("B-2: after Seen on the reply the summary reads total %d (want %d), channels %v", done, before+1, doneCh)
	}
}

// ---- A-8 -------------------------------------------------------------------

// A-8 (B-7): the answered batches newest first, three pages, no gap; both
// cursors is a 400.
func TestRSA8QuestionsNewestFirst(t *testing.T) {
	f, info := rsRoom(t)
	f.up()
	op := f.sender()
	db := f.openDB("ro")
	rows, err := db.Query(`SELECT message_id, created_sequence FROM question_batches WHERE answerer_member_id=? AND state='answered' ORDER BY created_sequence DESC`, info.Person)
	if err != nil {
		t.Fatal(err)
	}
	var wantIDs []string
	var maxSeq int64
	for rows.Next() {
		var id string
		var s int64
		_ = rows.Scan(&id, &s)
		if len(wantIDs) == 0 {
			maxSeq = s
		}
		wantIDs = append(wantIDs, id)
	}
	rows.Close()
	db.Close()
	if len(wantIDs) != rsAnswers {
		t.Fatalf("fixture precondition: %d answered batches, want %d", len(wantIDs), rsAnswers)
	}
	type batch struct {
		MessageID string `json:"message_id"`
		ID        string `json:"id"`
	}
	var page struct {
		Batches []batch `json:"batches"`
		Items   []batch `json:"items"`
		Next    *int64  `json:"next_before_sequence"`
		Total   *int64  `json:"total"`
	}
	path := fmt.Sprintf("/v1/members/%s/question-batches?state=answered&before_sequence=%d&limit=50", info.Person, maxSeq+1)
	var got []string
	var firstPath string
	for n := 0; n < 3; n++ {
		r := f.do(http.MethodGet, path, op, nil)
		if r.Status != http.StatusOK {
			t.Fatalf("A-8: GET %s = %d %.200s", path, r.Status, r.Body)
		}
		page.Batches, page.Items, page.Next, page.Total = nil, nil, nil, nil
		r.decode(t, &page)
		if page.Total != nil {
			t.Errorf("A-8: answered page %d has total %d; for answered it is null and no count runs", n+1, *page.Total)
		}
		items := page.Batches
		if items == nil {
			items = page.Items
		}
		for _, b := range items {
			if b.ID != "" {
				got = append(got, b.ID)
			} else {
				got = append(got, b.MessageID)
			}
		}
		if n == 0 {
			firstPath = path
		}
		if page.Next == nil {
			t.Fatalf("A-8: page %d has no next_before_sequence: %.300s", n+1, r.Body)
		}
		path = fmt.Sprintf("/v1/members/%s/question-batches?state=answered&before_sequence=%d&limit=50", info.Person, *page.Next)
	}
	if !reflect.DeepEqual(got, wantIDs[:150]) {
		first := -1
		for i := range got {
			if i >= 150 || got[i] != wantIDs[i] {
				first = i
				break
			}
		}
		detail := ""
		if first >= 0 && first < len(got) && first < 150 {
			detail = fmt.Sprintf(": index %d is %s, the DB says %s (created_sequence order)", first, got[first], wantIDs[first])
		}
		t.Errorf("A-8: three pages are not the 150 newest answered batches in order (%d listed)%s", len(got), detail)
	}
	rsBound(t, "A-8: newest page", rsBest(t, f, op, firstPath), 30*time.Millisecond)
	rsBound(t, "A-8: third page", rsBest(t, f, op, path), 30*time.Millisecond)
	open := f.do(http.MethodGet, "/v1/members/"+info.Person+"/question-batches?state=open&limit=50", op, nil)
	var openPage struct {
		Batches []batch `json:"batches"`
		Items   []batch `json:"items"`
		Total   *int64  `json:"total"`
	}
	open.decode(t, &openPage)
	if open.Status != http.StatusOK || openPage.Total == nil || *openPage.Total != 3 || len(openPage.Batches)+len(openPage.Items) != 3 {
		t.Errorf("A-8: the open page: %d %.300s, want total 3 and 3 batches", open.Status, open.Body)
	}
	both := f.do(http.MethodGet, fmt.Sprintf("/v1/members/%s/question-batches?state=answered&before_sequence=%d&after_sequence=1", info.Person, maxSeq+1), op, nil)
	if both.Status != http.StatusBadRequest || both.errorCode() != "invalid_request" || both.errorMessage() != "Use after_sequence or before_sequence, not both." {
		t.Errorf("A-8: both cursors: %d %s %q, want 400 invalid_request \"Use after_sequence or before_sequence, not both.\"", both.Status, both.errorCode(), both.errorMessage())
	}
}

// ---- A-6 -------------------------------------------------------------------

// A-6 (B-1): migration 0045 on a fresh snapshot of the owner's live room, run
// inside the bubblewrap sandbox like SCALEROOM A-16 (same SR_A16_* inputs, from
// a compiled test binary): every row is backfilled as the schema section says,
// the room starts at schema 45, and for the owner the unread summary equals
// paging the whole inbox.
func TestRSA6Migration(t *testing.T) {
	pre := os.Getenv("SR_A16_PRE")
	if pre == "" {
		t.Skip("SR_A16_PRE not set: A-6 is the live-snapshot rehearsal")
	}
	f := newFixture(t)
	root := f.teamup()
	dbPath := filepath.Join(root, "data", "room.sqlite3")
	copyFile(t, os.Getenv("SR_A16_PROJECT"), filepath.Join(root, "project.json"))
	for _, p := range []string{dbPath, dbPath + "-wal", dbPath + "-shm"} {
		_ = os.Remove(p)
	}
	copyFile(t, pre, dbPath)
	if out, err := exec.Command("cp", "-rf", os.Getenv("SR_A16_CONFIG")+"/.", filepath.Join(root, "config")).CombinedOutput(); err != nil {
		t.Fatalf("copy config: %v %s", err, out)
	}
	_ = os.RemoveAll(filepath.Join(root, "data", "attachments"))
	if out, err := exec.Command("cp", "-r", os.Getenv("SR_A16_ATT"), filepath.Join(root, "data", "attachments")).CombinedOutput(); err != nil {
		t.Fatalf("copy attachments: %v %s", err, out)
	}
	var projectDoc struct {
		ProjectID string `json:"project_id"`
	}
	raw, _ := os.ReadFile(filepath.Join(root, "project.json"))
	_ = json.Unmarshal(raw, &projectDoc)
	db := f.openDB("rwc")
	if _, err := db.Exec(`UPDATE plugin_enablements SET enabled=0, disabled_at_us=?`, time.Now().UnixMicro()); err != nil {
		t.Fatal(err)
	}
	var applied int
	_ = db.QueryRow(`SELECT count(*) FROM schema_migrations`).Scan(&applied)
	var msgs, receipts, mentions, replies int64
	_ = db.QueryRow(`SELECT count(*) FROM messages`).Scan(&msgs)
	_ = db.QueryRow(`SELECT count(*) FROM message_receipts`).Scan(&receipts)
	_ = db.QueryRow(`SELECT count(*) FROM message_mentions`).Scan(&mentions)
	_ = db.QueryRow(`SELECT count(*) FROM messages WHERE reply_to_message_id IS NOT NULL`).Scan(&replies)
	db.Close()
	t.Logf("snapshot: %d migrations applied, %d messages, %d receipts, %d mentions, %d replies", applied, msgs, receipts, mentions, replies)
	started := time.Now()
	out, err := exec.Command(os.Getenv("SR_A16_MIGRATE"), projectDoc.ProjectID, dbPath).CombinedOutput()
	t.Logf("MIGRATION %s: %s", time.Since(started).Round(time.Millisecond), strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatalf("hand migration: %v\n%s", err, out)
	}
	db = f.openDB("ro")
	count := func(q string) int64 {
		var c int64
		if err := db.QueryRow(q).Scan(&c); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return c
	}
	var after int
	_ = db.QueryRow(`SELECT count(*) FROM schema_migrations`).Scan(&after)
	if after != applied+1 {
		t.Errorf("A-6: schema_migrations holds %d rows after, %d before; want one more (0045)", after, applied)
	}
	checks := []struct {
		what string
		got  int64
	}{
		{"receipts with a NULL channel_id", count(`SELECT count(*) FROM message_receipts WHERE channel_id IS NULL`)},
		{"receipts whose channel_id isn't their message's", count(`SELECT count(*) FROM message_receipts r JOIN messages m ON m.message_id=r.message_id WHERE r.channel_id IS NOT m.channel_id`)},
		{"mentions with a NULL accepted_sequence", count(`SELECT count(*) FROM message_mentions WHERE accepted_sequence IS NULL`)},
		{"mentions whose accepted_sequence isn't their message's", count(`SELECT count(*) FROM message_mentions x JOIN messages m ON m.message_id=x.message_id WHERE x.accepted_sequence IS NOT m.accepted_sequence`)},
		{"replies without reply_to_sender_member_id", count(`SELECT count(*) FROM messages WHERE reply_to_message_id IS NOT NULL AND reply_to_sender_member_id IS NULL`)},
		{"non-replies with reply_to_sender_member_id", count(`SELECT count(*) FROM messages WHERE reply_to_message_id IS NULL AND reply_to_sender_member_id IS NOT NULL`)},
		{"replies whose reply_to_sender_member_id isn't the original's sender", count(`SELECT count(*) FROM messages r JOIN messages o ON o.message_id=r.reply_to_message_id WHERE r.reply_to_sender_member_id IS NOT o.sender_member_id`)},
	}
	for _, c := range checks {
		if c.got != 0 {
			t.Errorf("A-6: %d %s", c.got, c.what)
		}
	}
	if n := count(`SELECT count(*) FROM sqlite_master WHERE name IN ('message_receipts_unseen_channel','message_mentions_by_target_sequence','messages_by_reply_sender')`); n != 3 {
		t.Errorf("A-6: %d of the three new indexes exist", n)
	}
	if n := count(`SELECT count(*) FROM sqlite_master WHERE name='message_mentions_by_target'`); n != 0 {
		t.Errorf("A-6: the old message_mentions_by_target index remains")
	}
	var integrity string
	_ = db.QueryRow(`PRAGMA integrity_check`).Scan(&integrity)
	if integrity != "ok" {
		t.Errorf("A-6: integrity_check: %s", integrity)
	}
	if count(`SELECT count(*) FROM messages`) != msgs || count(`SELECT count(*) FROM message_receipts`) != receipts || count(`SELECT count(*) FROM message_mentions`) != mentions {
		t.Errorf("A-6: row counts changed across the migration")
	}
	db.Close()
	f.up()
	person := f.sender()
	owner := ""
	for _, m := range f.members(f.operator()) {
		if m.Kind == "human" {
			owner = m.ID
		}
	}
	if owner == "" {
		t.Fatal("A-6: no human member in the migrated room")
	}
	want := map[string]int64{}
	var total int64
	path := "/v1/members/" + owner + "/inbox?limit=100"
	for {
		p, r := rsGet(t, f, person, path)
		if r.Status != http.StatusOK {
			t.Fatalf("A-6: GET %s = %d %.200s", path, r.Status, r.Body)
		}
		for _, m := range p.Messages {
			want[m.ChannelID]++
			total++
		}
		if !p.HasMore || p.NextAfter == nil {
			break
		}
		path = fmt.Sprintf("/v1/members/%s/inbox?limit=100&after_sequence=%d", owner, *p.NextAfter)
	}
	r := f.do(http.MethodGet, "/v1/members/"+owner+"/unread", person, nil)
	if r.Status != http.StatusOK {
		t.Fatalf("A-6: GET unread = %d %.200s", r.Status, r.Body)
	}
	var s struct {
		Total    int64 `json:"total"`
		Channels []struct {
			ChannelID string `json:"channel_id"`
			Unread    int64  `json:"unread"`
		} `json:"channels"`
	}
	r.decode(t, &s)
	t.Logf("A-6: the owner's inbox holds %d unseen in %d channels; the summary says %d in %d", total, len(want), s.Total, len(s.Channels))
	if s.Total != total || len(s.Channels) != len(want) {
		t.Errorf("A-6: summary total %d / %d channels, paged inbox %d / %d", s.Total, len(s.Channels), total, len(want))
	}
	for _, c := range s.Channels {
		if want[c.ChannelID] != c.Unread {
			t.Errorf("A-6: channel %s: summary %d, paged inbox %d", c.ChannelID, c.Unread, want[c.ChannelID])
		}
	}
}
