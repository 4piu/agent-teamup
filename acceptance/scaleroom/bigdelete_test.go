//go:build acceptance

package scaleroom

// BIGDELETE (AT-269) acceptance, cases A-1, A-2 and A-3: deleting a channel of
// 100 000 messages hides it at once, purges it in the background in short
// batches, resumes after a restart, and leaves every other channel served.
// A-6 (a connector with paused mail) is acceptance/followup/bigdelete_mail_test.go;
// A-4 is the developer's unit test; A-5 is the install rehearsal.
//
// The room is the ROOMSCALE template (a 100 000-message channel with receipts,
// mentions and a rare word, nine channels of 10 000), topped up before the
// room starts with what the delete must also remove: 500 attachments (with
// files), 1 000 reactions, a word only the big channel holds, and a Teamup mail
// regarding one of its messages. The template is cached per build.
//
// Run: SR_BINARY=... SR_EXPECTED_SHA256=... go test -tags acceptance -count=1
//   -timeout 30m -v -run 'TestBD' ./acceptance/scaleroom

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	bdAttachments = 500
	bdReactions   = 1000
	bdNeedle      = "bdneedle"
	bdBound       = 250 * time.Millisecond
)

type bdRoom struct {
	f        *fixture
	info     rsInfo
	big      string // the channel under delete
	other    string // a channel that keeps working
	operator string
	sender   string
	bigMsg   string // a message in the big channel
	mail     string // a Teamup mail in the other channel regarding bigMsg
	attIDs   []string
}

// bdTopUp adds, before the room starts, the rows a channel delete must also
// remove. The template is shared, so the room's own copy is changed.
func bdTopUp(t *testing.T, f *fixture, info rsInfo) (bigMsg, mail string, attIDs []string) {
	t.Helper()
	db := f.openDB("rwc")
	defer db.Close()
	if _, err := db.Exec(`PRAGMA foreign_keys=OFF`); err != nil {
		t.Fatal(err)
	}
	// The template's 100 000-message channel is the global one, which can't be
	// deleted: swap its messages with those of the last channel, so that the
	// last channel holds the 100 000 and the global one the 10 000.
	global, big, other := info.Channels[0], info.Channels[9], info.Channels[1]
	for _, q := range []string{
		`UPDATE messages SET channel_id=CASE channel_id WHEN ? THEN ? ELSE ? END WHERE channel_id IN (?,?)`,
		`UPDATE message_receipts SET channel_id=CASE channel_id WHEN ? THEN ? ELSE ? END WHERE channel_id IN (?,?)`,
	} {
		if _, err := db.Exec(q, global, big, global, global, big); err != nil {
			t.Fatalf("fixture precondition: swap the channels' messages: %v", err)
		}
	}
	type row struct {
		id  string
		seq int64
	}
	var rows []row
	q, err := db.Query(`SELECT message_id, accepted_sequence FROM messages WHERE channel_id=? ORDER BY accepted_sequence LIMIT ?`, big, bdAttachments+bdReactions)
	if err != nil {
		t.Fatal(err)
	}
	for q.Next() {
		var r row
		_ = q.Scan(&r.id, &r.seq)
		rows = append(rows, r)
	}
	q.Close()
	if len(rows) != bdAttachments+bdReactions {
		t.Fatalf("fixture precondition: the big channel holds %d messages, want at least %d", len(rows), bdAttachments+bdReactions)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	must := func(_ sql.Result, err error) {
		if err != nil {
			t.Fatalf("fixture precondition: top-up: %v", err)
		}
	}
	nowUS := time.Now().UnixMicro()
	if err := os.MkdirAll(filepath.Join(f.teamup(), "data", "attachments"), 0o700); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < bdAttachments; i++ {
		id := "att_" + hex26(int64(900000+i))
		sum := sha256.Sum256([]byte(id))
		must(tx.Exec(`INSERT INTO message_attachments(attachment_id,message_id,position,file_name,media_type,size_bytes,sha256,accepted_sequence) VALUES(?,?,0,?,'application/octet-stream',1000,?,?)`,
			id, rows[i].id, fmt.Sprintf("bd-%d.bin", i), sum[:], rows[i].seq))
		writeSparse(t, filepath.Join(f.teamup(), "data", "attachments", id), 1000)
		attIDs = append(attIDs, id)
	}
	for i := bdAttachments; i < bdAttachments+bdReactions; i++ {
		must(tx.Exec(`INSERT INTO message_reactions(message_id,member_id,emoji,created_at_us,event_sequence) VALUES(?,?,?,?,?)`, rows[i].id, info.Agents[0], "👍", nowUS, rows[i].seq))
		must(tx.Exec(`INSERT INTO message_reaction_state(message_id,sequence) VALUES(?,?)`, rows[i].id, rows[i].seq))
	}
	// a word only the big channel holds
	for _, r := range rows[:3] {
		must(tx.Exec(`UPDATE messages SET content_text=content_text||' '||? WHERE message_id=?`, bdNeedle, r.id))
	}
	// a Teamup mail in another channel regarding a message of the big channel
	bigMsg = rows[10].id
	var seq int64
	if err := tx.QueryRow(`SELECT next FROM project_sequence`).Scan(&seq); err != nil {
		t.Fatal(err)
	}
	mail = "msg_" + hex26(8000000)
	prefix := "Your message was read: "
	must(tx.Exec(`INSERT INTO durable_events(sequence,event_id,event_type,schema_version,committed_at_us,actor_role,actor_member_id,affected_entity_type,affected_entity_id,operation,payload_json) VALUES(?,?,?,?,?,?,?,?,?,?,'{}')`,
		seq, "evt_"+hex26(seq), "message.accepted", 1, nowUS, "operator", nil, "message", mail, "message.create"))
	must(tx.Exec(`INSERT INTO messages(message_id,accepted_sequence,sender_member_id,channel_id,content_format,content_text,priority,created_at_us,regarding_message_id,regarding_excerpt_at) VALUES(?,?,?,?,'text/plain',?,'normal',?,?,?)`,
		mail, seq, info.Person, other, prefix+"an old note", nowUS, bigMsg, len(prefix)))
	must(tx.Exec(`UPDATE project_sequence SET next=?`, seq+1))
	must(tx.Exec(`UPDATE sqlite_sequence SET seq=? WHERE name='durable_events'`, seq))
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var bad int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_foreign_key_check`).Scan(&bad); err != nil || bad != 0 {
		t.Fatalf("fixture precondition: foreign_key_check %d rows (%v)", bad, err)
	}
	return bigMsg, mail, attIDs
}

func bdNewRoom(t *testing.T) *bdRoom {
	t.Helper()
	f, info := rsRoom(t)
	r := &bdRoom{f: f, info: info, big: info.Channels[9], other: info.Channels[1]}
	r.bigMsg, r.mail, r.attIDs = bdTopUp(t, f, info)
	f.up()
	r.operator = f.operator()
	r.sender = f.sender()
	if n := f.dbQueryInt(`SELECT count(*) FROM messages WHERE channel_id=?`, r.big); n != rsBig+0 {
		t.Fatalf("fixture precondition: the big channel holds %d messages, want %d", n, rsBig)
	}
	return r
}

func (r *bdRoom) bigRows() int64 {
	return r.f.dbQueryInt(`SELECT count(*) FROM messages WHERE channel_id=?`, r.big)
}

// deletions counts the channels whose purge is pending (0 where the room has
// no such record).
func (r *bdRoom) deletions() int64 {
	if r.f.dbQueryInt(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name='channel_deletions'`) == 0 {
		return 0
	}
	return r.f.dbQueryInt(`SELECT count(*) FROM channel_deletions`)
}

func (r *bdRoom) deleting() bool { return r.deletions() > 0 }

// delete asks for the channel's deletion as the operator and returns the
// result and how long the answer took.
func (r *bdRoom) delete(t *testing.T) (apiResult, time.Duration) {
	t.Helper()
	var ch struct {
		Channel struct {
			Revision int64 `json:"revision"`
		} `json:"channel"`
		Revision int64 `json:"revision"`
	}
	r.f.do(http.MethodGet, "/v1/channels/"+r.big, r.operator, nil).decode(t, &ch)
	if ch.Channel.Revision != 0 {
		ch.Revision = ch.Channel.Revision
	}
	// The harness's own client gives up after 10 s; a delete that is slow must
	// be measured, not cut off, so this call waits up to 5 minutes.
	data, _ := json.Marshal(map[string]any{"expected_revision": ch.Revision})
	req, err := http.NewRequest(http.MethodPost, "http://teamup.local/v1/channels/"+r.big+":delete", bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "TeamupSession "+r.operator)
	req.Header.Set("Idempotency-Key", fmt.Sprintf("bd-delete-%d", time.Now().UnixNano()))
	transport := r.f.transport(r.f.socket())
	defer transport.CloseIdleConnections()
	start := time.Now()
	response, err := (&http.Client{Transport: transport, Timeout: 5 * time.Minute}).Do(req)
	if err != nil {
		t.Fatalf("the delete did not answer within 5 minutes: %v", err)
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	return apiResult{Status: response.StatusCode, Body: body}, time.Since(start)
}

// waitPurged waits until nothing of the channel is left (no channels row, no
// channel_deletions row) and returns how long it took from start.
func (r *bdRoom) waitPurged(t *testing.T, start time.Time, limit time.Duration) time.Duration {
	t.Helper()
	r.f.waitFor(limit, func() bool {
		return r.f.dbQueryInt(`SELECT count(*) FROM channels WHERE channel_id=?`, r.big) == 0 &&
			r.deletions() == 0
	}, "the purge to finish")
	return time.Since(start)
}

// nothingLeft fails for every row the deleted channel's messages still own, in
// any table, and for any attachment file.
func (r *bdRoom) nothingLeft(t *testing.T) {
	t.Helper()
	f := r.f
	gone := func(what, q string) {
		if n := f.dbQueryInt(q); n != 0 {
			t.Errorf("after the purge %d %s remain", n, what)
		}
	}
	gone("messages of the channel", fmt.Sprintf(`SELECT count(*) FROM messages WHERE channel_id='%s'`, r.big))
	gone("receipts of the channel", fmt.Sprintf(`SELECT count(*) FROM message_receipts WHERE channel_id='%s'`, r.big))
	gone("receipts of a missing message", `SELECT count(*) FROM message_receipts WHERE message_id NOT IN (SELECT message_id FROM messages)`)
	gone("recipient rows of a missing message", `SELECT count(*) FROM message_recipients WHERE message_id NOT IN (SELECT message_id FROM messages)`)
	gone("mentions of a missing message", `SELECT count(*) FROM message_mentions WHERE message_id NOT IN (SELECT message_id FROM messages)`)
	gone("attachment rows of a missing message", `SELECT count(*) FROM message_attachments WHERE message_id NOT IN (SELECT message_id FROM messages)`)
	gone("reactions of a missing message", `SELECT count(*) FROM message_reactions WHERE message_id NOT IN (SELECT message_id FROM messages)`)
	gone("reaction states of a missing message", `SELECT count(*) FROM message_reaction_state WHERE message_id NOT IN (SELECT message_id FROM messages)`)
	gone("question batches of a missing message", `SELECT count(*) FROM question_batches WHERE message_id NOT IN (SELECT message_id FROM messages)`)
	gone("events about a missing message", `SELECT count(*) FROM durable_events WHERE affected_entity_type='message' AND affected_entity_id NOT IN (SELECT message_id FROM messages)`)
	gone("channels rows for it", fmt.Sprintf(`SELECT count(*) FROM channels WHERE channel_id='%s'`, r.big))
	if n := r.deletions(); n != 0 {
		t.Errorf("after the purge %d channel_deletions rows remain", n)
	}
	var left []string
	for _, id := range r.attIDs {
		if fileExists(filepath.Join(f.attachmentsDir(), id)) {
			left = append(left, id)
		}
	}
	if len(left) > 0 {
		t.Errorf("after the purge %d of %d attachment files remain, first %s", len(left), len(r.attIDs), left[0])
	}
	// the other channels are whole
	if n := f.dbQueryInt(`SELECT count(*) FROM messages WHERE channel_id=?`, r.other); n < rsSmallCh {
		t.Errorf("the other channel lost messages: %d, want at least %d", n, rsSmallCh)
	}
	db := f.openDB("ro")
	defer db.Close()
	var bad int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_foreign_key_check`).Scan(&bad); err != nil || bad != 0 {
		t.Errorf("foreign_key_check after the purge: %d rows (%v)", bad, err)
	}
}

func bdServerLog(f *fixture) string { return readFile(f.teamup() + "/logs/server.log") }

// A-1 (D-1, D-3, D-5; scale): the delete answers within 1 s; a client sending
// once a second and reading its inbox once a second into another channel is
// answered within 250 ms throughout; the purge finishes and nothing remains.
func TestBDA1BigDeleteDoesNotStopTheRoom(t *testing.T) {
	r := bdNewRoom(t)
	f := r.f
	type sample struct {
		at   time.Time
		what string
		took time.Duration
		code int
	}
	var mu sync.Mutex
	var samples []sample
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for n := 0; ; n++ {
			select {
			case <-stop:
				return
			case <-tick.C:
			}
			s := time.Now()
			_, status, _, _, err := f.postAttempt(r.sender, r.other, r.info.Agents[0], fmt.Sprintf("bd-a1-send-%03d", n), nil, "")
			took := time.Since(s)
			code := status
			if err != nil {
				code = -1
			}
			mu.Lock()
			samples = append(samples, sample{s, "send", took, code})
			mu.Unlock()
			s = time.Now()
			res := f.do(http.MethodGet, "/v1/members/"+r.info.Person+"/inbox?limit=50", r.sender, nil)
			mu.Lock()
			samples = append(samples, sample{s, "inbox", time.Since(s), res.Status})
			mu.Unlock()
		}
	}()
	var once sync.Once
	stopClient := func() { once.Do(func() { close(stop); wg.Wait() }) }
	defer stopClient()          // also when the test ends early: the client must not outlive it
	time.Sleep(3 * time.Second) // a baseline before the delete
	res, answered := r.delete(t)
	t.Logf("A-1: the delete answered %d in %s", res.Status, answered.Round(time.Millisecond))
	deleteAt := time.Now().Add(-answered)
	if res.Status != http.StatusOK || !strings.Contains(string(res.Body), `"deleted"`) {
		t.Fatalf("the delete answered %d %s, want 200 {\"deleted\": true}", res.Status, res.Body)
	}
	if answered > time.Second {
		t.Errorf("the delete took %s to answer, want within 1 s", answered)
	}
	purged := r.waitPurged(t, deleteAt, 10*time.Minute)
	endAt := time.Now()
	time.Sleep(2 * time.Second)
	stopClient()
	t.Logf("A-1: the purge finished %s after the delete", purged.Round(time.Millisecond))

	mu.Lock()
	defer mu.Unlock()
	var during int
	var worst time.Duration
	for _, s := range samples {
		if s.at.Before(deleteAt.Add(-time.Second)) || s.at.After(endAt.Add(time.Second)) {
			continue
		}
		during++
		if s.took > worst {
			worst = s.took
		}
		if s.code != http.StatusCreated && s.code != http.StatusOK {
			t.Errorf("a %s at +%s answered %d", s.what, s.at.Sub(deleteAt).Round(time.Millisecond), s.code)
		}
		if s.took > bdBound {
			t.Errorf("a %s at +%s took %s, want within %s", s.what, s.at.Sub(deleteAt).Round(time.Millisecond), s.took.Round(time.Millisecond), bdBound)
		}
	}
	t.Logf("A-1: %d samples while the delete ran, slowest %s", during, worst.Round(time.Millisecond))
	if want := int(purged / time.Second); during < want {
		t.Errorf("only %d samples fall in the %s the purge took; the client did not keep up", during, purged.Round(time.Second))
	}
	r.nothingLeft(t)
	log := bdServerLog(f)
	for _, part := range []string{"Deleting channel " + r.big + ": started.", "Deleting channel " + r.big + ": done, "} {
		if !strings.Contains(log, part) {
			t.Errorf("server.log lacks %q", part)
		}
	}
}

// A-2 (D-4; restart): stop the server (SIGTERM) halfway through the purge and
// start it; the channel stays gone on every route, the purge resumes and
// finishes, nothing remains.
func TestBDA2RestartResumesThePurge(t *testing.T) {
	r := bdNewRoom(t)
	f := r.f
	res, _ := r.delete(t)
	if res.Status != http.StatusOK {
		t.Fatalf("the delete answered %d %s", res.Status, res.Body)
	}
	start := time.Now()
	for {
		if left := r.bigRows(); left > 0 && left <= rsBig/2 {
			break
		} else if left == 0 {
			t.Fatalf("the delete answered only after the whole purge: nothing was left to stop halfway (D-1, D-3); %s after the answer", time.Since(start))
		}
		if time.Since(start) > 5*time.Minute {
			t.Fatal("the purge did not reach half in 5 minutes")
		}
		time.Sleep(20 * time.Millisecond)
	}
	f.down()
	left := r.bigRows()
	t.Logf("A-2: stopped with %d of %d messages left", left, rsBig)
	if left == 0 {
		t.Fatal("fixture precondition: the purge finished before the stop completed")
	}
	f.up()
	r.operator, r.sender = f.operator(), f.sender()
	r.goneOnEveryRoute(t, "right after the start")
	r.waitPurged(t, time.Now(), 10*time.Minute)
	r.nothingLeft(t)
	if log := bdServerLog(f); !strings.Contains(log, "Deleting channel "+r.big+": resumed.") {
		t.Errorf("server.log lacks the resumed line for %s", r.big)
	}
}

// goneOnEveryRoute checks D-2 for the channel under delete.
func (r *bdRoom) goneOnEveryRoute(t *testing.T, when string) {
	t.Helper()
	f := r.f
	var list struct {
		Channels []struct {
			ID string `json:"id"`
		} `json:"channels"`
	}
	f.do(http.MethodGet, "/v1/channels", r.sender, nil).decode(t, &list)
	for _, c := range list.Channels {
		if c.ID == r.big {
			t.Errorf("%s: the channel is still in the channel list", when)
		}
	}
	for _, path := range []string{"/v1/channels/" + r.big, "/v1/messages/" + r.bigMsg, "/v1/channels/" + r.big + "/instructions"} {
		if res := f.do(http.MethodGet, path, r.sender, nil); res.Status != http.StatusNotFound {
			t.Errorf("%s: GET %s answered %d %s, want 404", when, path, res.Status, res.Body)
		}
	}
	if snap := f.do(http.MethodGet, "/v1/snapshot", r.sender, nil); strings.Contains(string(snap.Body), r.big) {
		t.Errorf("%s: the snapshot still names the channel", when)
	}
	_, status, _, raw, _ := f.postAttempt(r.sender, r.big, r.info.Agents[0], "bd-into-deleted", nil, "")
	if status != http.StatusConflict && status != http.StatusNotFound {
		t.Errorf("%s: a send into the channel answered %d %s, want 409 channel_busy (or 404 once purged)", when, status, raw)
	}
}

type bdAnswers map[string]string

func (r *bdRoom) observe(t *testing.T) bdAnswers {
	t.Helper()
	f := r.f
	out := bdAnswers{}
	get := func(name, path string) {
		res := f.do(http.MethodGet, path, r.sender, nil)
		out[name] = fmt.Sprintf("%d %s", res.Status, bytes.TrimSpace(res.Body))
	}
	get("channel", "/v1/channels/"+r.big)
	get("message", "/v1/messages/"+r.bigMsg)
	get("mail", "/v1/messages/"+r.mail)
	get("search", "/v1/messages?limit=50&q="+bdNeedle)
	get("search-in-channel", "/v1/messages?limit=50&q="+bdNeedle+"&channel_id="+r.big)
	get("unread", "/v1/members/"+r.info.Person+"/unread")
	get("inbox", "/v1/members/"+r.info.Person+"/inbox?limit=20")
	del := f.do(http.MethodPost, "/v1/channels/"+r.big+":delete", r.operator, map[string]any{"expected_revision": 1})
	out["second delete"] = fmt.Sprintf("%d %s", del.Status, errCode(del))
	_, status, _, raw, _ := f.postAttempt(r.sender, r.big, r.info.Agents[0], "bd-a3-send-into", nil, "")
	out["send"] = fmt.Sprintf("%d %s", status, raw)
	return out
}

func errCode(r apiResult) string { return r.errorCode() }

// A-3 (D-2; regression of visible state): right after the delete answers,
// before the purge ends, every reader sees what it sees for a deleted channel.
// The answers during the purge are compared with the answers to the same
// requests once the purge is done (today's deleted channel); only a send into
// the channel differs by design: 409 channel_busy while it is being deleted.
func TestBDA3HiddenAtOnce(t *testing.T) {
	r := bdNewRoom(t)
	f := r.f
	before := f.do(http.MethodGet, "/v1/members/"+r.info.Person+"/unread", r.sender, nil)
	if !strings.Contains(string(before.Body), r.big) {
		t.Fatalf("fixture precondition: the unread summary does not mention the big channel before the delete:\n%.300s", before.Body)
	}
	mailBefore := f.do(http.MethodGet, "/v1/messages/"+r.mail, r.sender, nil)
	if !strings.Contains(string(mailBefore.Body), "an old note") {
		t.Fatalf("fixture precondition: the Teamup mail is not readable before the delete: %d %.300s", mailBefore.Status, mailBefore.Body)
	}
	if hits := f.do(http.MethodGet, "/v1/messages?limit=50&q="+bdNeedle, r.sender, nil); !strings.Contains(string(hits.Body), r.bigMsg) && !strings.Contains(string(hits.Body), `"messages":[{`) {
		t.Fatalf("fixture precondition: search for %s finds nothing before the delete: %.300s", bdNeedle, hits.Body)
	}
	res, _ := r.delete(t)
	if res.Status != http.StatusOK {
		t.Fatalf("the delete answered %d %s", res.Status, res.Body)
	}
	during := r.observe(t)
	if !r.deleting() {
		t.Fatalf("right after the delete answered no purge was pending: the delete did not answer before the purge (D-1, D-3)")
	}
	r.waitPurged(t, time.Now(), 10*time.Minute)
	after := r.observe(t)

	var names []string
	for k := range during {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		if k == "send" {
			continue
		}
		if during[k] != after[k] {
			t.Errorf("%s differs while the channel is being deleted:\n  during: %.300s\n  after:  %.300s", k, during[k], after[k])
		}
	}
	if !strings.HasPrefix(during["send"], "409 ") || !strings.Contains(during["send"], "channel_busy") {
		t.Errorf("a send into the channel during the purge: %.300s, want 409 channel_busy", during["send"])
	}
	for _, k := range []string{"channel", "message"} {
		if !strings.HasPrefix(during[k], "404 ") {
			t.Errorf("%s during the purge: %.200s, want 404", k, during[k])
		}
	}
	if strings.Contains(during["unread"], r.big) || strings.Contains(during["inbox"], r.big) {
		t.Errorf("the unread summary or inbox still names the channel while it is being deleted")
	}
	if !strings.Contains(during["mail"], "(deleted)") || strings.Contains(during["mail"], "an old note") {
		t.Errorf("the Teamup mail during the purge does not read '… (deleted)': %.300s", during["mail"])
	}
	if strings.Contains(during["search"], r.bigMsg) {
		t.Errorf("search still finds a message of the channel while it is being deleted")
	}
	if strings.Contains(during["search-in-channel"], `"id":"msg_`) {
		t.Errorf("a one-channel search finds messages of the channel while it is being deleted: %.300s", during["search-in-channel"])
	}
	r.nothingLeft(t)
}
