//go:build acceptance

package scaleroom

// The scale fixture of the SCALEROOM spec (Acceptance, "Scale fixture"): 30
// agents, one person, 10 channels, N messages over 60 days (a third with a
// reply deadline, most replied), 2-3 recipients each, reactions on a tenth,
// attachments on a tenth (with files), a change log spanning the 60 days.
// "Small" is the same shape at a tenth of the volume.
//
// The members and channels are made through the real routes; the history is
// written straight into the room's database with the columns of the schema
// under test, so one builder serves the base and the candidate (their message
// tables differ). The built project state is cached per build and volume.

import (
	"crypto/sha256"
	"database/sql"
	"encoding/base32"
	"encoding/hex"
	"fmt"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

const (
	day = 24 * time.Hour
)

type scale struct {
	Messages    int
	Attachments int
	Reactions   int
}

func scaleLarge() scale {
	n := envInt("SR_MESSAGES", 200000)
	return scale{n, n / 10, n / 10}
}

func scaleSmall() scale {
	n := envInt("SR_SMALL", 20000)
	return scale{n, n / 10, n / 10}
}

func envInt(name string, def int) int {
	var n int
	if v := os.Getenv(name); v != "" {
		if _, err := fmt.Sscanf(v, "%d", &n); err == nil && n > 0 {
			return n
		}
	}
	return def
}

// hex26 is the 26-character canonical Crockford encoding of 128 bits whose
// low 64 bits are n (the encoding the room's ID check accepts: the last
// character's two low bits are padding).
func hex26(n int64) string {
	var raw [16]byte
	for i := 0; i < 8; i++ {
		raw[15-i] = byte(uint64(n) >> (8 * i))
	}
	return strings.ToLower(base32.NewEncoding("0123456789ABCDEFGHJKMNPQRSTVWXYZ").WithPadding(base32.NoPadding).EncodeToString(raw[:]))
}

// room is a restored copy of a template: a project whose database already
// holds the history. Members and channels are listed for the cases.
type roomInfo struct {
	Agents     []string // member IDs of the 30 agents
	Person     string
	Channels   []string // 10 channels; Channels[9] holds the 2,000-message channel
	NewestSeq  int64
	NowUS      int64
	OneNeedles []string
}

func hasColumn(db *sql.DB, table, column string) bool {
	rows, err := db.Query(`SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return false
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		_ = rows.Scan(&name)
		if name == column {
			return true
		}
	}
	return false
}

func (f *fixture) openDB(mode string) *sql.DB {
	f.t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(f.teamup(), "data", "room.sqlite3")+"?_pragma=busy_timeout(60000)&mode="+mode)
	if err != nil {
		f.t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	return db
}

func (f *fixture) dbQueryInt(q string, args ...any) int64 {
	f.t.Helper()
	db := f.openDB("ro")
	defer db.Close()
	var n int64
	if err := db.QueryRow(q, args...).Scan(&n); err != nil {
		f.t.Fatalf("%s: %v", q, err)
	}
	return n
}

func templateRoot() string { return filepath.Join(scratchParent(), "templates") }

// scaleRoom returns a fixture whose room database holds the scale history. The
// room is stopped. A template is built once per build and volume.
func scaleRoom(t *testing.T, sc scale) (*fixture, roomInfo) {
	t.Helper()
	sum, _ := sha256File2(binary)
	key := fmt.Sprintf("v4-%s-%d-%d", sum[:12], sc.Messages, sc.Attachments)
	dir := filepath.Join(templateRoot(), key)
	if _, err := os.Stat(filepath.Join(dir, "done")); err != nil {
		buildTemplate(t, sc, dir)
	}
	f := newFixture(t)
	f.limit = 3 * time.Minute // a scale room takes longer than a small one to start
	copyFile(t, filepath.Join(dir, "project.json"), filepath.Join(f.teamup(), "project.json"))
	if err := os.MkdirAll(filepath.Join(f.teamup(), "data", "attachments"), 0o700); err != nil {
		t.Fatal(err)
	}
	copyFile(t, filepath.Join(dir, "room.sqlite3"), filepath.Join(f.teamup(), "data", "room.sqlite3"))
	list, _ := os.ReadFile(filepath.Join(dir, "attachments.list"))
	for _, line := range strings.Split(strings.TrimSpace(string(list)), "\n") {
		var id string
		var size int64
		if _, err := fmt.Sscanf(line, "%s %d", &id, &size); err == nil {
			writeSparse(t, filepath.Join(f.teamup(), "data", "attachments", id), size)
		}
	}
	var info roomInfo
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
	_ = db.QueryRow(`SELECT MAX(sequence) FROM durable_events`).Scan(&info.NewestSeq)
	info.NowUS = time.Now().UnixMicro()
	return f, info
}

func sha256File2(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	s := sha256.Sum256(data)
	return hex.EncodeToString(s[:]), nil
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	data, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeSparse(t *testing.T, path string, size int64) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_ = file.Truncate(size)
	file.Close()
}

func buildTemplate(t *testing.T, sc scale, dir string) {
	t.Helper()
	started := time.Now()
	f := newFixture(t)
	f.up()
	op := f.sender()
	for i := 0; i < 30; i++ {
		f.enroll(fmt.Sprintf("sr-agent-%02d", i), fmt.Sprintf("SR Agent %02d", i))
	}
	for i := 0; i < 9; i++ {
		r := f.do(http.MethodPost, "/v1/channels", op, map[string]any{"name": fmt.Sprintf("sr-room-%d", i)})
		if r.Status != http.StatusCreated {
			t.Fatalf("fixture precondition: create channel %d: %d %s", i, r.Status, r.Body)
		}
	}
	f.down()
	db := f.openDB("rwc")
	defer db.Close()
	if _, err := db.Exec(`PRAGMA foreign_keys=OFF`); err != nil {
		t.Fatal(err)
	}
	var agents []string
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
	var channels []string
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

	msgSeq := hasColumn(db, "messages", "accepted_sequence")
	reactEvt := hasColumn(db, "message_reactions", "event_sequence")
	reactState := hasColumn(db, "message_reaction_state", "sequence")
	attSeq := hasColumn(db, "message_attachments", "accepted_sequence")
	openDeadline := hasColumn(db, "message_receipts", "open_reply_by_us")

	rng := rand.New(rand.NewSource(20261104))
	nowUS := time.Now().UnixMicro()
	startUS := nowUS - int64(60*day/time.Microsecond)
	spanUS := nowUS - startUS - int64(time.Hour/time.Microsecond)
	attList := &strings.Builder{}
	// the set-up events come first in the log, so they are the oldest: a log's
	// times rise with its sequence
	if _, err := db.Exec(`UPDATE durable_events SET committed_at_us = ? + sequence WHERE sequence < ?`, startUS-int64(time.Hour/time.Microsecond), seq); err != nil {
		t.Fatal(err)
	}

	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	insEvent, _ := tx.Prepare(`INSERT INTO durable_events(sequence,event_id,event_type,schema_version,committed_at_us,actor_role,actor_member_id,affected_entity_type,affected_entity_id,operation,payload_json) VALUES(?,?,?,?,?,?,?,?,?,?,'{}')`)
	msgCols := "message_id,sender_member_id,channel_id,content_format,content_text,priority,created_at_us,reply_by_us"
	msgVals := "?,?,?,'text/plain',?,'normal',?,?"
	if msgSeq {
		msgCols += ",accepted_sequence"
		msgVals += ",?"
	}
	insMsg, err := tx.Prepare(`INSERT INTO messages(` + msgCols + `) VALUES(` + msgVals + `)`)
	if err != nil {
		t.Fatal(err)
	}
	insRcpt, _ := tx.Prepare(`INSERT INTO message_recipients(message_id,recipient_member_id,accepted_sequence) VALUES(?,?,?)`)
	rcptCols := "message_id,member_id,accepted_sequence,seen_at_us,reply_state,replied_at_us"
	rcptVals := "?,?,?,?,?,?"
	if openDeadline {
		rcptCols += ",open_reply_by_us"
		rcptVals += ",?"
	}
	insReceipt, err := tx.Prepare(`INSERT INTO message_receipts(` + rcptCols + `) VALUES(` + rcptVals + `)`)
	if err != nil {
		t.Fatal(err)
	}
	insMention, _ := tx.Prepare(`INSERT INTO message_mentions(message_id,position,start,length,kind,target_id,source,rule_id,created_at_us) VALUES(?,0,0,?,'member',?, 'author', NULL, ?)`)
	reactCols, reactVals := "message_id,member_id,emoji,created_at_us", "?,?,?,?"
	if reactEvt {
		reactCols += ",event_sequence"
		reactVals += ",?"
	}
	insReact, err := tx.Prepare(`INSERT INTO message_reactions(` + reactCols + `) VALUES(` + reactVals + `)`)
	if err != nil {
		t.Fatal(err)
	}
	var insReactState *sql.Stmt
	if reactState {
		insReactState, _ = tx.Prepare(`INSERT INTO message_reaction_state(message_id,sequence) VALUES(?,?)`)
	} else {
		insReactState, _ = tx.Prepare(`INSERT INTO message_reaction_state(message_id) VALUES(?)`)
	}
	attCols, attVals := "attachment_id,message_id,position,file_name,media_type,size_bytes,sha256", "?,?,0,?,'application/octet-stream',?,?"
	if attSeq {
		attCols += ",accepted_sequence"
		attVals += ",?"
	}
	insAtt, err := tx.Prepare(`INSERT INTO message_attachments(` + attCols + `) VALUES(` + attVals + `)`)
	if err != nil {
		t.Fatal(err)
	}
	insAct, _ := tx.Prepare(`INSERT INTO activity_records(activity_id,occurred_at_us,actor_role,actor_member_id,action,target_type,target_id,outcome) VALUES(?,?,'agent',?,'message.create','message',?,'ok')`)

	flush := func() {
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	_ = flush
	attN, reactN, actN := 0, 0, 0
	openLeft := 100
	delMsgs := sc.Messages / 100 // the channel under delete holds 1% of the room's messages
	delLeft := delMsgs
	every := sc.Messages / delMsgs
	if every < 1 {
		every = 1
	}
	for i := 0; i < sc.Messages; i++ {
		tUS := startUS + int64(i)*spanUS/int64(sc.Messages)
		msgID := "msg_" + hex26(int64(i+1))
		var sender string
		isPerson := i%10 < 3
		if isPerson {
			sender = person
		} else {
			sender = agents[rng.Intn(30)]
		}
		chIdx := 1 + i%8
		if i%every == 0 && delLeft > 0 {
			chIdx, delLeft = 9, delLeft-1
		}
		if i%1000 == 0 && chIdx != 9 {
			chIdx = 0
		}
		ch := channels[chIdx]
		text := fmt.Sprintf("message %d about topic t%d from %s", i, i%50, sender[4:10])
		mentioned := ""
		if i%20 == 7 {
			mentioned = agents[(i/20)%30]
			text = "@sr " + text
		}
		if i%(sc.Messages/10) == 3 {
			text += " zephyrneedle"
		}
		wantDeadline := i%3 == 0
		var replyBy any
		if wantDeadline {
			replyBy = tUS + int64(time.Hour/time.Microsecond)
		}
		open := false
		if wantDeadline && i > sc.Messages-3000 && openLeft > 0 && i%25 == 0 {
			open = true
			openLeft--
			replyBy = nowUS + int64(30*day/time.Microsecond)
		}
		evSeq := seq
		seq++
		role, actorMember := "agent", sender
		if isPerson {
			role = "operator"
		}
		if _, err := insEvent.Exec(evSeq, "evt_"+hex26(evSeq), "message.accepted", 1, tUS, role, actorMember, "message", msgID, "message.create"); err != nil {
			t.Fatal(err)
		}
		args := []any{msgID, sender, ch, text, tUS, replyBy}
		if msgSeq {
			args = append(args, evSeq)
		}
		if _, err := insMsg.Exec(args...); err != nil {
			t.Fatal(err)
		}
		nRcpt := 2 + i%2
		first := rng.Intn(30)
		for k := 0; k < nRcpt; k++ {
			rcpt := agents[(first+k)%30]
			if rcpt == sender {
				continue
			}
			if _, err := insRcpt.Exec(msgID, rcpt, evSeq); err != nil {
				t.Fatal(err)
			}
			var seen, state, repliedAt any
			if tUS < nowUS-int64(day/time.Microsecond) {
				seen = tUS + 60_000_000
				if wantDeadline && !open {
					state, repliedAt = "replied", tUS+120_000_000
				}
			}
			ra := []any{msgID, rcpt, evSeq, seen, state, repliedAt}
			if openDeadline {
				if open && state == nil {
					ra = append(ra, replyBy)
				} else {
					ra = append(ra, nil)
				}
			}
			if _, err := insReceipt.Exec(ra...); err != nil {
				t.Fatal(err)
			}
		}
		if mentioned != "" {
			if _, err := insMention.Exec(msgID, 3, mentioned, tUS); err != nil {
				t.Fatal(err)
			}
		}
		// the worker chatter between messages
		chatterSeq := seq
		seq++
		if _, err := insEvent.Exec(chatterSeq, "evt_"+hex26(chatterSeq), "worker.state", 1, tUS+1000, "system", nil, "member", agents[i%30], "worker.state"); err != nil {
			t.Fatal(err)
		}
		if attN < sc.Attachments && i%10 == 5 {
			attID := "att_" + hex26(int64(attN+1))
			size := int64(1 + rng.Intn(100000))
			sum := sha256.Sum256([]byte(attID))
			args := []any{attID, msgID, fmt.Sprintf("file-%d.bin", attN), size, sum[:]}
			if attSeq {
				args = append(args, evSeq)
			}
			if _, err := insAtt.Exec(args...); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(attList, "%s %d\n", attID, size)
			attN++
		}
		if reactN < sc.Reactions && i%10 == 2 {
			rSeq := seq
			seq++
			if _, err := insEvent.Exec(rSeq, "evt_"+hex26(rSeq), "message.reactions.updated", 1, tUS+2000, "agent", agents[(i+3)%30], "message", msgID, "message.reactions.updated"); err != nil {
				t.Fatal(err)
			}
			ra := []any{msgID, agents[(i+3)%30], "👍", tUS + 2000}
			if reactEvt {
				ra = append(ra, rSeq)
			}
			if _, err := insReact.Exec(ra...); err != nil {
				t.Fatal(err)
			}
			if reactState {
				_, err = insReactState.Exec(msgID, rSeq)
			} else {
				_, err = insReactState.Exec(msgID)
			}
			if err != nil {
				t.Fatal(err)
			}
			reactN++
		}
		if i%10 == 9 {
			actN++
			if _, err := insAct.Exec("act_"+hex26(int64(actN)), tUS, agents[i%30], msgID); err != nil {
				t.Fatal(err)
			}
		}
		if i%20000 == 19999 {
			flush()
			if tx, err = db.Begin(); err != nil {
				t.Fatal(err)
			}
			for _, p := range []**sql.Stmt{&insEvent, &insMsg, &insRcpt, &insReceipt, &insMention, &insReact, &insReactState, &insAtt, &insAct} {
				_ = p
			}
			// statements are bound to the old transaction: re-prepare through the new one
			insEvent, _ = tx.Prepare(`INSERT INTO durable_events(sequence,event_id,event_type,schema_version,committed_at_us,actor_role,actor_member_id,affected_entity_type,affected_entity_id,operation,payload_json) VALUES(?,?,?,?,?,?,?,?,?,?,'{}')`)
			insMsg, _ = tx.Prepare(`INSERT INTO messages(` + msgCols + `) VALUES(` + msgVals + `)`)
			insRcpt, _ = tx.Prepare(`INSERT INTO message_recipients(message_id,recipient_member_id,accepted_sequence) VALUES(?,?,?)`)
			insReceipt, _ = tx.Prepare(`INSERT INTO message_receipts(` + rcptCols + `) VALUES(` + rcptVals + `)`)
			insMention, _ = tx.Prepare(`INSERT INTO message_mentions(message_id,position,start,length,kind,target_id,source,rule_id,created_at_us) VALUES(?,0,0,?,'member',?, 'author', NULL, ?)`)
			insReact, _ = tx.Prepare(`INSERT INTO message_reactions(` + reactCols + `) VALUES(` + reactVals + `)`)
			if reactState {
				insReactState, _ = tx.Prepare(`INSERT INTO message_reaction_state(message_id,sequence) VALUES(?,?)`)
			} else {
				insReactState, _ = tx.Prepare(`INSERT INTO message_reaction_state(message_id) VALUES(?)`)
			}
			insAtt, _ = tx.Prepare(`INSERT INTO message_attachments(` + attCols + `) VALUES(` + attVals + `)`)
			insAct, _ = tx.Prepare(`INSERT INTO activity_records(activity_id,occurred_at_us,actor_role,actor_member_id,action,target_type,target_id,outcome) VALUES(?,?,'agent',?,'message.create','message',?,'ok')`)
		}
	}
	flush()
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
	db.Close()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	copyFile(t, filepath.Join(f.teamup(), "project.json"), filepath.Join(dir, "project.json"))
	copyFile(t, filepath.Join(f.teamup(), "data", "room.sqlite3"), filepath.Join(dir, "room.sqlite3"))
	_ = os.WriteFile(filepath.Join(dir, "attachments.list"), []byte(attList.String()), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "done"), []byte(projectID+"\n"), 0o600)
	t.Logf("scale template built in %s: %d messages, %d attachments, %d reactions, last sequence %d", time.Since(started).Round(time.Second), sc.Messages, attN, reactN, seq-1)
}
