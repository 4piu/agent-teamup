//go:build acceptance

package scaleroom

// SCALEROOM acceptance cases A-3 to A-15 (spec implementation/2026-11-04-
// scaleroom-room-bounds-contract-claude.md). A-1 and A-2 (host reports) are in
// acceptance/followup/scaleroom_host_test.go, which has the fake host. A-16
// (the live-room migration rehearsal) is a queued live-data run, not here.
//
// Every case runs the exact core build named by SR_BINARY on a real room in a
// scratch project with its own home. The scale cases restore a cached copy of
// the scale fixture (fixture_test.go); SR_MESSAGES and SR_SMALL set its volume
// (defaults: the contract's 200,000 and 20,000).

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

func p95(ds []time.Duration) time.Duration {
	if len(ds) == 0 {
		return 0
	}
	s := append([]time.Duration(nil), ds...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	return s[(len(s)*95+99)/100-1]
}

func within(t *testing.T, what string, big, small time.Duration, factor float64) {
	t.Helper()
	limit := time.Duration(float64(small)*factor) + 5*time.Millisecond
	if big > limit {
		t.Errorf("%s: %s in the scale room vs %s in the small room; limit %.1fx of small (%s)", what, big, small, factor, limit)
	} else {
		t.Logf("%s: %s in the scale room, %s in the small room (limit %s)", what, big, small, limit)
	}
}

// appendEvents adds n worker.state events at the end of the log while the room
// is stopped, as the changes a connector or page misses while it is away.
func (f *fixture) appendEvents(n int, agent string) {
	f.t.Helper()
	db := f.openDB("rwc")
	defer db.Close()
	var next int64
	if err := db.QueryRow(`SELECT next FROM project_sequence`).Scan(&next); err != nil {
		f.t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		f.t.Fatal(err)
	}
	stmt, _ := tx.Prepare(`INSERT INTO durable_events(sequence,event_id,event_type,schema_version,committed_at_us,actor_role,affected_entity_type,affected_entity_id,operation,payload_json) VALUES(?,?,'worker.state',1,?,'system','member',?, 'worker.state','{}')`)
	now := time.Now().UnixMicro()
	for i := 0; i < n; i++ {
		seq := next + int64(i)
		if _, err := stmt.Exec(seq, "evt_"+hex26(seq+1_000_000_000), now+int64(i), agent); err != nil {
			f.t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		f.t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE project_sequence SET next=?`, next+int64(n)); err != nil {
		f.t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE sqlite_sequence SET seq=? WHERE name='durable_events'`, next+int64(n)-1); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) floor() int64 { return f.dbQueryInt(`SELECT floor FROM project_sequence`) }

// settingsOK sets a room setting (while the room runs or not).
func (f *fixture) setKey(key string, value int64) {
	f.t.Helper()
	f.must("config", "set", key, fmt.Sprint(value))
}

// A-3: every durable event is stored with payload {} (R-3).
func TestA3EveryEventPayloadIsEmpty(t *testing.T) {
	f := newFixture(t)
	f.up()
	person := f.sender()
	ch := f.channelID(person)
	agent := f.enroll("sr-a3-agent", "SR A3 Agent")
	conn := f.connect("sr-a3-agent", "SR A3 Agent", nil)
	stream := f.openLedger(person, -1)
	m := f.post(person, ch, agent, "A3 send", nil)
	if conn.Handle != "" {
		f.do(http.MethodPost, "/v1/members/"+agent+"/inbox:seen", conn.Handle, map[string]any{"through_sequence": 1 << 30})
		r := f.do(http.MethodPost, "/v1/messages", conn.Handle, map[string]any{"channel_id": ch, "recipient_member_ids": []string{f.members(person)[0].ID},
			"content": map[string]any{"format": "text/plain", "text": "A3 reply"}, "reply_to_message_id": m.ID})
		t.Logf("agent reply: %d", r.Status)
		f.do(http.MethodPost, "/v1/messages/"+m.ID+"/reactions", conn.Handle, map[string]any{"emoji": "👍"})
	}
	f.do(http.MethodPost, "/v1/channels", person, map[string]any{"name": "sr-a3-channel"})
	f.setKey("excerpt_bytes", 300)
	time.Sleep(time.Second)
	frames := stream.text()
	stream.stop()
	if strings.Contains(frames, `"payload"`) {
		t.Errorf("a stream frame carries a payload field; the public envelope never did:\n%.600s", frames)
	}
	f.down()
	db := f.openDB("ro")
	defer db.Close()
	rows, err := db.Query(`SELECT sequence, event_type, payload_json FROM durable_events WHERE payload_json <> '{}'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	bad := 0
	for rows.Next() {
		var seq int64
		var typ, payload string
		_ = rows.Scan(&seq, &typ, &payload)
		bad++
		if bad <= 8 {
			t.Errorf("event %d (%s) has payload %s, want {}", seq, typ, payload)
		}
	}
	if bad > 8 {
		t.Errorf("...and %d more events with a payload", bad-8)
	}
	var total int64
	_ = db.QueryRow(`SELECT count(*) FROM durable_events`).Scan(&total)
	if total < 6 {
		t.Fatalf("fixture precondition: only %d events recorded", total)
	}
}

// A-4: the first pruning pass (R-4, R-5, R-6), default settings, scale fixture.
func TestA4PruningAfterStart(t *testing.T) { pruneAfterStart(t, false) }

// A-4, owner-data arm: the room's floor is already above old events, as in the
// owner's room (12,392 events at or below its floor). Pruning takes every event
// older than the retention window wherever it sits relative to the floor.
func TestA4PruningBelowFloor(t *testing.T) { pruneAfterStart(t, true) }

func pruneAfterStart(t *testing.T, floorAboveOldEvents bool) {
	f, _ := scaleRoom(t, scaleLarge())
	var startFloor, recentBelow, keepAfter int64
	if floorAboveOldEvents {
		// as the owner's room: the floor sits inside the last week, so the events at
		// or below it span the whole history, old and recent
		startFloor = f.dbQueryInt(`SELECT sequence FROM durable_events ORDER BY sequence LIMIT 1 OFFSET (SELECT count(*)*94/100 FROM durable_events)`)
		db := f.openDB("rwc")
		if _, err := db.Exec(`UPDATE project_sequence SET floor=?`, startFloor); err != nil {
			t.Fatal(err)
		}
		db.Close()
		cut := time.Now().Add(-(7*24 + 1) * time.Hour).UnixMicro()
		if n := f.dbQueryInt(`SELECT count(*) FROM durable_events WHERE sequence <= ? AND committed_at_us < ? AND event_type <> 'service.runtime.updated'`, startFloor, cut); n < 1000 {
			t.Fatalf("fixture precondition: only %d old events at or below the floor %d", n, startFloor)
		}
		// B-2: events newer than 7 days stay; the 15 minutes allow for the run's own length
		keepAfter = time.Now().Add(-7*24*time.Hour + 15*time.Minute).UnixMicro()
		recentBelow = f.dbQueryInt(`SELECT count(*) FROM durable_events WHERE sequence <= ? AND committed_at_us >= ?`, startFloor, keepAfter)
		if recentBelow < 1000 {
			t.Fatalf("fixture precondition: only %d recent events at or below the floor %d", recentBelow, startFloor)
		}
	}
	counts := func() map[string]int64 {
		out := map[string]int64{}
		for _, table := range []string{"messages", "message_recipients", "message_receipts", "message_mentions", "message_reactions", "message_attachments"} {
			out[table] = f.dbQueryInt("SELECT count(*) FROM " + table)
		}
		return out
	}
	before := counts()
	eventsBefore := f.dbQueryInt(`SELECT count(*) FROM durable_events`)
	f.up()
	cutoff := func() int64 {
		return time.Now().Add(-(7*24 + 1) * time.Hour).UnixMicro()
	}
	f.waitFor(10*time.Minute, func() bool {
		return f.dbQueryInt(`SELECT count(*) FROM durable_events WHERE committed_at_us < ? AND event_type <> 'service.runtime.updated'`, cutoff()) == 0
	}, "no event older than 7 days + 1 hour left (within 10 minutes of start)")
	f.down()
	after := counts()
	for table, n := range before {
		if after[table] != n {
			t.Errorf("%s: %d rows before, %d after; messages, receipts, reactions, mentions and attachments are kept", table, n, after[table])
		}
	}
	eventsAfter := f.dbQueryInt(`SELECT count(*) FROM durable_events`)
	t.Logf("events: %d before, %d after", eventsBefore, eventsAfter)
	if floorAboveOldEvents {
		if n := f.dbQueryInt(`SELECT count(*) FROM durable_events WHERE sequence <= ? AND committed_at_us >= ?`, startFloor, keepAfter); n < recentBelow {
			t.Errorf("recent events at or below the floor were pruned: %d before, %d after (B-2: they stay until they age out)", recentBelow, n)
		}
	}
	minSeq := f.dbQueryInt(`SELECT MIN(sequence) FROM durable_events`)
	if floor := f.floor(); floor < startFloor || (!floorAboveOldEvents && floor != minSeq-1) {
		t.Errorf("the floor is %d (it started at %d); the lowest event left is %d; the floor never lowers and, without a raised start, equals the lowest event minus 1 (%d)", floor, startFloor, minSeq, minSeq-1)
	}
	f.up()
	op := f.operator()
	oldest := f.do(http.MethodGet, "/v1/messages/msg_"+hex26(1), op, nil)
	if oldest.Status != http.StatusOK {
		t.Errorf("the room's oldest message is gone after pruning: %d %.200s", oldest.Status, oldest.text())
	}
	search := f.do(http.MethodGet, "/v1/messages?q=topic&limit=1", op, nil)
	if search.Status != http.StatusOK {
		t.Errorf("search after pruning: %d %.200s", search.Status, search.text())
	}
}

// A-5: sends during the first pruning pass stay within 1.5x of sends without
// pruning (R-6): the same scale room started once with pruning off.
func TestA5SendsDuringPruningPass(t *testing.T) {
	run := func(label string, retentionMS int64) (p time.Duration, pruned int64) {
		f, info := scaleRoom(t, scaleLarge())
		before := f.dbQueryInt(`SELECT count(*) FROM durable_events`)
		f.setKey("event_retention_ms", retentionMS)
		f.up()
		person := f.sender()
		var mu sync.Mutex
		var lat []time.Duration
		var wg sync.WaitGroup
		stop := time.Now().Add(time.Duration(envInt("SR_A5_SECONDS", 60)) * time.Second)
		for w := 0; w < 8; w++ {
			wg.Add(1)
			go func(w int) {
				defer wg.Done()
				for i := 0; time.Now().Before(stop); i++ {
					started := time.Now()
					_, status, _, _, err := f.postAttempt(person, info.Channels[1], info.Agents[(w*3+i)%30], fmt.Sprintf("A5 %s %d %d", label, w, i), nil, "")
					if err == nil && status == http.StatusCreated {
						mu.Lock()
						lat = append(lat, time.Since(started))
						mu.Unlock()
					}
					time.Sleep(200 * time.Millisecond)
				}
			}(w)
		}
		wg.Wait()
		f.down() // both runs copy one room ID: the first must be gone before the second starts
		after := f.dbQueryInt(`SELECT count(*) FROM durable_events`)
		return p95(lat), before - after
	}
	base, basePruned := run("off", 31_536_000_000)
	during, pruned := run("on", 3_600_000)
	if basePruned > 0 {
		t.Errorf("with the longest retention the room pruned %d events", basePruned)
	}
	if pruned <= 0 {
		t.Fatalf("fixture precondition: the pass removed no events in the window (the room has no pruning)")
	}
	if limit := time.Duration(float64(base) * 1.5); during > limit+10*time.Millisecond {
		t.Errorf("p95 send time %s during the pass vs %s without it; limit %s", during, base, limit)
	}
}

// A-6: a page stream replaying 4,000 events while a pruning pass runs over them
// (R-5, R-8).
func TestA6ReplayDuringPruning(t *testing.T) {
	f, info := scaleRoom(t, scaleLarge())
	w := info.NewestSeq
	n := w - 4000
	f.setKey("event_retention_ms", 3_600_000)
	if err := tryUp(f); err != nil {
		t.Fatal(err)
	}
	op := f.operator()
	stream := f.openLedger(op, n)
	f.waitFor(2*time.Minute, func() bool {
		return stream.count("durable.event") >= 1 || strings.Contains(stream.text(), "live.snapshot")
	}, "the first replayed frame")
	f.waitFor(2*time.Minute, func() bool { return stream.count("durable.event") >= 4000 }, "4,000 replayed events")
	stream.stop()
	text := stream.text()
	if strings.Contains(text, "cursor_reset") {
		if f.floor() > n {
			t.Fatalf("fixture precondition: the pass raised the floor past the cursor before the stream registered")
		}
		t.Fatalf("the stream was reset though no events of its range were pruned")
	}
	var seqs []int64
	stream.mu.Lock()
	for _, fr := range stream.frames {
		if fr.Event == "durable.event" || fr.ID != "" {
			var id int64
			if _, err := fmt.Sscanf(fr.ID, "%d", &id); err == nil && id > 0 {
				seqs = append(seqs, id)
			}
		}
	}
	stream.mu.Unlock()
	if len(seqs) < 4000 {
		t.Fatalf("the stream received %d events of the 4,000 after the cursor", len(seqs))
	}
	for i := 1; i < len(seqs); i++ {
		if seqs[i] != seqs[i-1]+1 {
			t.Fatalf("a hole in the replay: %d then %d", seqs[i-1], seqs[i])
		}
	}
	if seqs[0] != n+1 {
		t.Errorf("the replay starts at %d, want %d", seqs[0], n+1)
	}
}

func tryUp(f *fixture) error {
	out, errOut, code := f.run("server", "up", "-d")
	if code != 0 {
		return fmt.Errorf("server up: %d %s%s", code, out, errOut)
	}
	return nil
}

// A-7: reconnecting after a long absence replays up to max_replay_events
// changes and resets beyond it (R-7).
func TestA7ReplayBound(t *testing.T) {
	for _, tc := range []struct {
		name  string
		extra int
		reset bool
	}{{"under the bound", 4000, false}, {"over the bound", 5500, true}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.up()
			op := f.operator()
			agent := f.enroll("sr-a7-agent", "SR A7 Agent")
			person := f.sender()
			f.post(person, f.channelID(person), agent, "before", nil)
			cursor := f.dbQuerySeq()
			f.down()
			f.appendEvents(tc.extra, agent)
			f.up()
			op = f.operator()
			person = f.sender()
			stream := f.openLedger(op, cursor)
			f.waitFor(30*time.Second, func() bool { return stream.count("durable.event")+stream.count("live.snapshot") > 0 }, "the first frame")
			time.Sleep(3 * time.Second)
			f.post(person, f.channelID(person), agent, "after", nil)
			f.waitFor(10*time.Second, func() bool { return strings.Contains(stream.text(), "after") || stream.count("durable.event") > 0 }, "a live event after the reconnect")
			text := stream.text()
			stream.stop()
			snap := stream.count("live.snapshot")
			resetFrame := strings.Contains(text, `"cursor_reset":true`) || strings.Contains(text, `"cursor_reset": true`)
			switch {
			case tc.reset && (snap != 1 || !resetFrame):
				t.Errorf("%d changes passed: want one live.snapshot with cursor_reset true, got %d snapshot frames (reset %v)", tc.extra, snap, resetFrame)
			case !tc.reset && (snap != 1 || resetFrame):
				t.Errorf("%d changes passed: want a replay after one non-reset snapshot (LIVEFIRST L-2), got %d snapshot frames (reset %v)", tc.extra, snap, resetFrame)
			}
			if !tc.reset {
				if got := stream.count("durable.event"); got < tc.extra {
					t.Errorf("replayed %d of %d events", got, tc.extra)
				}
			}
		})
	}
}

func (f *fixture) dbQuerySeq() int64 {
	f.t.Helper()
	db := f.openDB("ro")
	defer db.Close()
	var n int64
	_ = db.QueryRow(`SELECT COALESCE(MAX(sequence),0) FROM durable_events`).Scan(&n)
	return n
}

type summaryDoc struct {
	Instructions struct {
		ThroughSequence int64 `json:"through_sequence"`
		Changed         []struct {
			Source    string `json:"source"`
			ChannelID string `json:"channel_id"`
			Name      string `json:"name"`
			Revision  int64  `json:"revision"`
		} `json:"changed"`
	} `json:"instructions"`
}

func (f *fixture) summary(handle, member string, instructionsAfter int64) summaryDoc {
	f.t.Helper()
	r := f.do(http.MethodGet, fmt.Sprintf("/v1/members/%s/messages:summary?instructions_after=%d", member, instructionsAfter), handle, nil)
	if r.Status != http.StatusOK {
		f.t.Fatalf("summary: %d %s", r.Status, r.Body)
	}
	var doc summaryDoc
	r.decode(f.t, &doc)
	return doc
}

// backdateAll moves every event (and the records that carry their own times)
// back by age, as if the room had been used that long ago.
func (f *fixture) backdateEvents(age time.Duration) {
	f.t.Helper()
	db := f.openDB("rwc")
	defer db.Close()
	if _, err := db.Exec(`UPDATE durable_events SET committed_at_us = committed_at_us - ?`, int64(age/time.Microsecond)); err != nil {
		f.t.Fatal(err)
	}
}

// A-8: a connector away longer than the log's window gets every current
// instruction from its summary and a reset stream (R-7, R-9).
func TestA8InstructionsAfterLongAbsence(t *testing.T) {
	f := newFixture(t)
	f.up()
	person := f.sender()
	op := f.operator()
	agent := f.enroll("sr-a8-agent", "SR A8 Agent")
	conn := f.connect("sr-a8-agent", "SR A8 Agent", nil)
	if conn.Handle == "" {
		t.Fatalf("fixture precondition: agent connection: %d %s", conn.Result.Status, conn.Result.Body)
	}
	ch := f.channelID(person)
	if r := f.do(http.MethodPut, "/v1/room/instructions", op, map[string]any{"expected_revision": f.instructionRevision(op, "/v1/room/instructions"), "text": "A8 room instruction"}); r.Status >= 300 {
		t.Fatalf("fixture precondition: room instruction: %d %s", r.Status, r.Body)
	}
	other := f.do(http.MethodPost, "/v1/channels", op, map[string]any{"name": "sr-a8-channel"})
	var created struct {
		Channel struct {
			ID string `json:"id"`
		} `json:"channel"`
		ID string `json:"id"`
	}
	other.decode(t, &created)
	chID := created.Channel.ID
	if chID == "" {
		chID = created.ID
	}
	var chDoc struct {
		Channel struct {
			Revision int64 `json:"revision"`
		} `json:"channel"`
		Revision int64 `json:"revision"`
	}
	f.do(http.MethodGet, "/v1/channels/"+chID, op, nil).decode(t, &chDoc)
	chRev := chDoc.Channel.Revision + chDoc.Revision
	if r := f.do(http.MethodPut, "/v1/channels/"+chID+"/cohort", op, map[string]any{"expected_revision": chRev, "member_ids": []string{agent}}); r.Status >= 300 {
		t.Fatalf("fixture precondition: channel cohort: %d %s", r.Status, r.Body)
	}
	if r := f.do(http.MethodPut, "/v1/channels/"+chID+"/instructions", op, map[string]any{"expected_revision": f.instructionRevision(op, "/v1/channels/"+chID+"/instructions"), "text": "A8 channel instruction"}); r.Status >= 300 {
		t.Fatalf("fixture precondition: channel instruction: %d %s", r.Status, r.Body)
	}
	_ = ch
	f.down()
	f.backdateEvents(8*24*time.Hour - 12*time.Hour)
	f.up() // the first pass removes the events older than 7 days
	f.waitFor(2*time.Minute, func() bool { return f.floor() > 0 }, "the floor above 0 after the first pruning pass (the room has no pruning)")
	conn = f.connect("sr-a8-agent", "SR A8 Agent", nil)
	stream := f.openLedger(conn.Handle, 1)
	f.waitFor(30*time.Second, func() bool { return stream.count("live.snapshot") > 0 }, "a reset snapshot for the stale cursor")
	stream.stop()
	if !strings.Contains(stream.text(), "cursor_reset") {
		t.Errorf("the first frame is not a cursor_reset snapshot:\n%.300s", stream.text())
	}
	doc := f.summary(conn.Handle, agent, 1)
	var room, channel bool
	for _, c := range doc.Instructions.Changed {
		switch {
		case c.Source == "room" && c.Revision >= 1:
			room = true
		case c.ChannelID == chID && c.Revision >= 1:
			channel = true
		}
	}
	if !room || !channel {
		t.Errorf("the summary should list the room instruction and the channel instruction (room %v, channel %v): %+v", room, channel, doc.Instructions)
	}
	if doc.Instructions.ThroughSequence < f.floor() {
		t.Errorf("through_sequence %d is below the floor %d", doc.Instructions.ThroughSequence, f.floor())
	}
	next := f.summary(conn.Handle, agent, doc.Instructions.ThroughSequence)
	if len(next.Instructions.Changed) != 0 {
		t.Errorf("the next summary from through_sequence lists %+v, want none", next.Instructions.Changed)
	}
}

// A-9: through_sequence is the watermark even when nothing changed (R-9).
func TestA9QuietRoomWatermark(t *testing.T) {
	f := newFixture(t)
	f.up()
	person := f.sender()
	agent := f.enroll("sr-a9-agent", "SR A9 Agent")
	conn := f.connect("sr-a9-agent", "SR A9 Agent", nil)
	f.post(person, f.channelID(person), agent, "quiet", nil)
	first := f.summary(conn.Handle, agent, 0)
	w := f.dbQuerySeq()
	for i := 0; i < 3; i++ {
		doc := f.summary(conn.Handle, agent, first.Instructions.ThroughSequence)
		if doc.Instructions.ThroughSequence < first.Instructions.ThroughSequence || doc.Instructions.ThroughSequence < w-20 {
			t.Errorf("fetch %d: through_sequence %d, the room has read through %d", i, doc.Instructions.ThroughSequence, w)
		}
		if len(doc.Instructions.Changed) != 0 {
			t.Errorf("fetch %d: a quiet room lists %+v", i, doc.Instructions.Changed)
		}
	}
	if first.Instructions.ThroughSequence == 0 || first.Instructions.ThroughSequence < w-20 {
		t.Errorf("through_sequence %d with no instruction change; want the watermark near %d", first.Instructions.ThroughSequence, w)
	}
}

// A-10: a repeated key is answered from the ledger inside the window and is a
// new request after it (R-10).
func TestA10IdempotencyWindow(t *testing.T) {
	f := newFixture(t)
	f.up()
	person := f.sender()
	ch := f.channelID(person)
	agent := f.enroll("sr-a10-agent", "SR A10 Agent")
	conn := f.connect("sr-a10-agent", "SR A10 Agent", nil)
	send := func(key, text string) (id string, replayed bool, status int) {
		body := map[string]any{"channel_id": ch, "recipient_member_ids": []string{agent}, "content": map[string]any{"format": "text/plain", "text": text}}
		socket := f.socket()
		_ = socket
		r := f.doKey(http.MethodPost, "/v1/messages", person, body, key)
		var out struct {
			Message struct {
				ID string `json:"id"`
			} `json:"message"`
			Replayed bool `json:"idempotency_replayed"`
		}
		_ = json.Unmarshal(r.Body, &out)
		return out.Message.ID, out.Replayed, r.Status
	}
	// a reaction answers {changed, reactions_sequence}: the first request
	// changes the state; the same key again returns that first answer; a new
	// request for a reaction already there changes nothing
	type reacted struct {
		Changed bool  `json:"changed"`
		Seq     int64 `json:"reactions_sequence"`
	}
	react := func(key string, emoji string, msg string) (out reacted, status int) {
		r := f.doKey(http.MethodPost, "/v1/messages/"+msg+"/reactions", conn.Handle, map[string]any{"emoji": emoji}, key)
		_ = json.Unmarshal(r.Body, &out)
		return out, r.Status
	}
	m1, _, s1 := send("sr-a10-recent", "recent")
	m2, _, s2 := send("sr-a10-old", "old")
	if s1 != http.StatusCreated || s2 != http.StatusCreated {
		t.Fatalf("fixture precondition: sends %d %d", s1, s2)
	}
	firstRecent, s := react("sr-a10-r-recent", "👍", m1)
	if s >= 300 || !firstRecent.Changed {
		t.Fatalf("fixture precondition: reaction %d %+v", s, firstRecent)
	}
	firstOld, s := react("sr-a10-r-old", "🎉", m1)
	if s >= 300 || !firstOld.Changed {
		t.Fatalf("fixture precondition: reaction %d %+v", s, firstOld)
	}
	f.down()
	db := f.openDB("rwc")
	age := func(key string, by time.Duration) {
		us := time.Now().Add(-by).UnixMicro()
		for _, q := range []string{`UPDATE idempotency_records SET created_at_us=? WHERE idempotency_key=?`, `UPDATE reaction_requests SET created_at_us=? WHERE idempotency_key=?`} {
			if _, err := db.Exec(q, us, key); err != nil {
				t.Fatal(err)
			}
		}
	}
	age("sr-a10-recent", time.Hour)
	age("sr-a10-r-recent", time.Hour)
	age("sr-a10-old", 25*time.Hour)
	age("sr-a10-r-old", 25*time.Hour)
	db.Close()
	f.up()
	f.waitFor(2*time.Minute, func() bool {
		return f.dbQueryInt(`SELECT count(*) FROM idempotency_records WHERE idempotency_key='sr-a10-old'`) == 0
	}, "the pruning pass deleting the 25-hour-old ledger rows (the room has no ledger expiry)")
	person = f.sender()
	conn = f.connect("sr-a10-agent", "SR A10 Agent", nil)
	again, replayed, status := send("sr-a10-recent", "recent")
	if status != http.StatusOK && status != http.StatusCreated || !replayed || again != m1 {
		t.Errorf("1 hour old key: want the first result marked replayed (%s), got %s replayed=%v status %d", m1, again, replayed, status)
	}
	fresh, replayed, status := send("sr-a10-old", "old")
	if status != http.StatusCreated || replayed || fresh == m2 || fresh == "" {
		t.Errorf("25 hour old key: want a new message, got %s (first %s) replayed=%v status %d", fresh, m2, replayed, status)
	}
	if got, s := react("sr-a10-r-recent", "👍", m1); s >= 300 || got != firstRecent {
		t.Errorf("1 hour old reaction key: want the first answer %+v again, got %+v (status %d)", firstRecent, got, s)
	}
	if got, s := react("sr-a10-r-old", "🎉", m1); s >= 300 || got.Changed {
		t.Errorf("25 hour old reaction key: want a new request (the reaction is already there, changed false), got %+v (status %d)", got, s)
	}
}

// doKey is do with a chosen Idempotency-Key.
func (f *fixture) doKey(method, path, handle string, body any, key string) apiResult {
	f.t.Helper()
	f.forceKey = key
	defer func() { f.forceKey = "" }()
	return f.do(method, path, handle, body)
}

func (f *fixture) attachmentsDir() string { return f.teamup() + "/data/attachments" }
func removeFile(p string) error           { return os.Remove(p) }
func fileExists(p string) bool            { _, err := os.Stat(p); return err == nil }
func readFile(p string) string            { b, _ := os.ReadFile(p); return string(b) }

// A-11: send latency at scale and reply reminders (R-11).
func TestA11DeadlineTimer(t *testing.T) {
	p := func(f *fixture, info roomInfo, label string) time.Duration {
		person := f.sender()
		var lat []time.Duration
		for i := 0; i < 300; i++ {
			started := time.Now()
			_, status, _, _, err := f.postAttempt(person, info.Channels[2], info.Agents[i%30], fmt.Sprintf("A11 %s %d", label, i), nil, "")
			if err == nil && status == http.StatusCreated {
				lat = append(lat, time.Since(started))
			}
		}
		return p95(lat)
	}
	big, bigInfo := scaleRoom(t, scaleLarge())
	big.up()
	scaleP := p(big, bigInfo, "scale")
	fresh := newFixture(t)
	fresh.up()
	person := fresh.sender()
	agent := fresh.enroll("sr-a11-agent", "SR A11 Agent")
	var lat []time.Duration
	for i := 0; i < 300; i++ {
		started := time.Now()
		_, status, _, _, err := fresh.postAttempt(person, fresh.channelID(person), agent, fmt.Sprintf("A11 fresh %d", i), nil, "")
		if err == nil && status == http.StatusCreated {
			lat = append(lat, time.Since(started))
		}
	}
	within(t, "p95 send time", scaleP, p95(lat), 1.5)

	// Reminders in the scale room: a request due in 2 s gets exactly one reminder
	// (a "Reply owed to ..." message naming it); a replied one gets none.
	op := big.sender()
	chn := bigInfo.Channels[3]
	agentID := big.enroll("sr-a11-agent", "SR A11 Agent")
	agentConn := big.connect("sr-a11-agent", "SR A11 Agent", nil)
	if agentConn.Handle == "" {
		t.Fatalf("fixture precondition: agent connection: %d %s", agentConn.Result.Status, agentConn.Result.Body)
	}
	dueAt := time.Now().Add(3 * time.Second).UTC().Format(time.RFC3339Nano)
	sendDue := func(text string) string {
		r := big.do(http.MethodPost, "/v1/messages", op, map[string]any{"channel_id": chn, "recipient_member_ids": []string{agentID},
			"content": map[string]any{"format": "text/plain", "text": text}, "reply_by": dueAt})
		var out struct {
			Message struct {
				ID string `json:"id"`
			} `json:"message"`
		}
		r.decode(t, &out)
		if r.Status != http.StatusCreated || out.Message.ID == "" {
			t.Fatalf("fixture precondition: send with a deadline: %d %s", r.Status, r.Body)
		}
		return out.Message.ID
	}
	unanswered := sendDue("A11 due and unanswered")
	answered := sendDue("A11 due and answered")
	rep := big.do(http.MethodPost, "/v1/messages", agentConn.Handle, map[string]any{"channel_id": chn, "recipient_member_ids": []string{bigInfo.Person},
		"content": map[string]any{"format": "text/plain", "text": "A11 reply"}, "reply_to_message_id": answered})
	if rep.Status >= 300 {
		t.Fatalf("fixture precondition: the agent's reply: %d %s", rep.Status, rep.Body)
	}
	owed := func(id string) int64 {
		return big.dbQueryInt(`SELECT count(*) FROM messages WHERE content_text LIKE 'Reply owed to %' AND content_text LIKE '%' || ? || '%'`, id)
	}
	big.waitFor(time.Minute, func() bool { return owed(unanswered) >= 1 }, "the reminder for a request due in 3 s")
	time.Sleep(8 * time.Second) // several timer turns: still one
	if n := owed(unanswered); n != 1 {
		t.Errorf("the unanswered request got %d reminders, want exactly 1", n)
	}
	if n := owed(answered); n != 0 {
		t.Errorf("the answered request got %d reminders, want 0", n)
	}
}

// A-12: deleting a channel with 1% of the room's messages costs the same per
// message at scale, and the 2,000-message delete completes within 1 s (R-12).
func TestA12ChannelDelete(t *testing.T) {
	del := func(sc scale) (time.Duration, int) {
		f, info := scaleRoom(t, sc)
		f.up()
		op := f.operator()
		ch := info.Channels[9]
		msgs := int(f.dbQueryInt(`SELECT count(*) FROM messages WHERE channel_id=?`, ch))
		if msgs != sc.Messages/100 {
			t.Fatalf("fixture precondition: the channel holds %d messages, want %d (1%% of %d)", msgs, sc.Messages/100, sc.Messages)
		}
		var channel struct {
			Channel struct {
				Revision int64 `json:"revision"`
			} `json:"channel"`
			Revision int64 `json:"revision"`
		}
		f.do(http.MethodGet, "/v1/channels/"+ch, op, nil).decode(t, &channel)
		rev := channel.Channel.Revision
		if rev == 0 {
			rev = channel.Revision
		}
		person := f.sender()
		stopSend := make(chan struct{})
		var mu sync.Mutex
		var longest time.Duration
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; ; i++ {
				select {
				case <-stopSend:
					return
				default:
				}
				started := time.Now()
				f.postAttempt(person, info.Channels[1], info.Agents[i%30], "A12 other channel", nil, "")
				mu.Lock()
				if d := time.Since(started); d > longest {
					longest = d
				}
				mu.Unlock()
				time.Sleep(20 * time.Millisecond)
			}
		}()
		started := time.Now()
		r := f.do(http.MethodPost, "/v1/channels/"+ch+":delete", op, map[string]any{"expected_revision": rev})
		d := time.Since(started)
		close(stopSend)
		wg.Wait()
		if r.Status >= 300 {
			t.Fatalf("delete channel: %d %s", r.Status, r.Body)
		}
		mu.Lock()
		defer mu.Unlock()
		// 50 ms is the sender's own service time on top of waiting for the delete
		if longest > d+50*time.Millisecond {
			t.Errorf("a send in another channel waited %s during a delete that took %s", longest, d)
		}
		return d, msgs
	}
	big, bigMsgs := del(scaleLarge())
	small, smallMsgs := del(scaleSmall())
	perBig, perSmall := big/time.Duration(bigMsgs), small/time.Duration(smallMsgs)
	t.Logf("delete: %s for %d messages in the scale room (%s per message), %s for %d in the small room (%s per message)", big, bigMsgs, perBig, small, smallMsgs, perSmall)
	if perBig > 2*perSmall {
		t.Errorf("per-message delete time %s in the scale room vs %s in the small room; limit 2x", perBig, perSmall)
	}
	if bigMsgs == 2000 && big > time.Second {
		t.Errorf("the 2,000-message delete took %s, want within 1 s", big)
	}
}

// A-13: history filters and search cost what they match (R-13).
func TestA13HistoryAndSearch(t *testing.T) {
	type result struct{ recipient, mention, search time.Duration }
	run := func(sc scale) (res result, bodies [3]string) {
		f, info := scaleRoom(t, sc)
		f.up()
		op := f.operator()
		member := info.Agents[7]
		timed := func(path string) (time.Duration, string) {
			var best time.Duration
			var body string
			for i := 0; i < 3; i++ {
				started := time.Now()
				r := f.do(http.MethodGet, path, op, nil)
				d := time.Since(started)
				if r.Status != http.StatusOK {
					t.Fatalf("%s: %d %.200s", path, r.Status, r.Body)
				}
				if i == 0 || d < best {
					best = d
				}
				body = r.text()
			}
			return best, body
		}
		res.recipient, bodies[0] = timed("/v1/messages?limit=50&recipient_member_id=" + url.QueryEscape(member))
		res.mention, bodies[1] = timed("/v1/messages?limit=50&mentions_member_id=" + url.QueryEscape(member))
		res.search, bodies[2] = timed("/v1/messages?limit=50&q=zephyrneedle")
		return
	}
	big, bigBodies := run(scaleLarge())
	small, _ := run(scaleSmall())
	within(t, "history by recipient, first page", big.recipient, small.recipient, 2)
	within(t, "history by mention, first page", big.mention, small.mention, 2)
	within(t, "search matching 10 messages", big.search, small.search, 2)
	if n := strings.Count(bigBodies[2], `"id":"msg_`); n != 10 {
		t.Errorf("the search should match exactly 10 messages, got %d", n)
	}
}

// A-14: the attachments dialog and the start-up file check (R-14).
func TestA14Attachments(t *testing.T) {
	timed := func(sc scale, orphans bool) (newest, size time.Duration, f *fixture) {
		f, info := scaleRoom(t, sc)
		_ = info
		if orphans {
			dir := f.attachmentsDir()
			for i := 0; i < 3; i++ {
				writeSparse(t, dir+"/att_"+hex26(int64(900000000+i)), 10)
			}
			removed := 0
			db := f.openDB("ro")
			rows, _ := db.Query(`SELECT attachment_id FROM message_attachments ORDER BY attachment_id LIMIT 2`)
			for rows.Next() {
				var id string
				_ = rows.Scan(&id)
				if err := removeFile(dir + "/" + id); err == nil {
					removed++
				}
			}
			rows.Close()
			db.Close()
			if removed != 2 {
				t.Fatalf("fixture precondition: removed %d attachment files, want 2", removed)
			}
		}
		f.up()
		op := f.operator()
		best := func(path string) time.Duration {
			var b time.Duration
			for i := 0; i < 3; i++ {
				started := time.Now()
				r := f.do(http.MethodGet, path, op, nil)
				d := time.Since(started)
				if r.Status != http.StatusOK {
					t.Fatalf("%s: %d %.200s", path, r.Status, r.Body)
				}
				if i == 0 || d < b {
					b = d
				}
			}
			return b
		}
		return best("/v1/attachments?order=newest&limit=50"), best("/v1/attachments?order=size&limit=50"), f
	}
	bigNewest, bigSize, f := timed(scaleLarge(), true)
	smallNewest, smallSize, _ := timed(scaleSmall(), false)
	within(t, "attachments, newest, first page", bigNewest, smallNewest, 2)
	within(t, "attachments, size, first page", bigSize, smallSize, 2)
	var orphanLeft int
	for i := 0; i < 3; i++ {
		if fileExists(f.attachmentsDir() + "/att_" + hex26(int64(900000000+i))) {
			orphanLeft++
		}
	}
	if orphanLeft != 0 {
		t.Errorf("the start left %d of the 3 files that have no row", orphanLeft)
	}
	log := readFile(f.teamup() + "/logs/server.log")
	if !strings.Contains(log, "2 attachments have no file") {
		t.Errorf("the start should report 2 attachments without a file; server.log:\n%.600s", log)
	}
}

// A-15: the three new settings (R-15).
func TestA15Settings(t *testing.T) {
	f := newFixture(t)
	f.up()
	shown := f.must("config", "show")
	for _, want := range []string{
		"event_retention_ms: 604800000. Default 604800000. How long the room keeps its change log for reconnecting apps and pages. One away longer reloads its whole view.",
		"max_replay_events: 5000. Default 5000. The most changes a reconnecting app or page catches up on one by one. Beyond it, it reloads its whole view.",
		"idempotency_ttl_ms: 86400000. Default 86400000. How long a retried request with the same key returns its first result instead of acting again.",
	} {
		if !strings.Contains(shown, want) {
			t.Errorf("`teamup config show` lacks the line:\n%s\n--- got:\n%s", want, shown)
		}
	}
	// control: how an existing setting is refused out of range
	cout, cerr, ccode := f.run("config", "set", "excerpt_bytes", "1")
	t.Logf("control: config set excerpt_bytes 1 -> exit %d stdout %q stderr %q", ccode, cout, cerr)
	for _, k := range []struct {
		key      string
		min, max int64
	}{{"event_retention_ms", 3_600_000, 31_536_000_000}, {"max_replay_events", 100, 1_000_000}, {"idempotency_ttl_ms", 3_600_000, 31_536_000_000}} {
		before := f.must("config", "show")
		for _, bad := range []int64{k.min - 1, k.max + 1} {
			out, errOut, code := f.run("config", "set", k.key, fmt.Sprint(bad))
			if code == 0 || !strings.Contains(errOut, "Nothing written.") {
				t.Errorf("%s=%d: want a refusal like an existing setting's (exit non-zero, \"Nothing written.\"), got exit %d:\n%s%s", k.key, bad, code, out, errOut)
			}
		}
		if after := f.must("config", "show"); after != before {
			t.Errorf("%s: an out-of-range value changed the settings", k.key)
		}
		for _, ok := range []int64{k.min, k.max} {
			f.must("config", "set", k.key, fmt.Sprint(ok))
			if !strings.Contains(f.must("config", "show"), fmt.Sprintf("%s: %d.", k.key, ok)) {
				t.Errorf("%s=%d was not applied", k.key, ok)
			}
		}
	}
}

// instructionRevision is the instruction's current revision; 0 when absent.
func (f *fixture) instructionRevision(handle, path string) int64 {
	f.t.Helper()
	r := f.do(http.MethodGet, path, handle, nil)
	var d struct {
		Revision int64 `json:"revision"`
	}
	if r.Status == http.StatusOK {
		r.decode(f.t, &d)
	}
	return d.Revision
}
