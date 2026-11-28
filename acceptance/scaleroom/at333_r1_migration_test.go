//go:build acceptance

package scaleroom

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/storage"
)

// AT-333 R-1 (implementation/…at333-restart-delivery-contract-claude.md, as
// archived): migration 0051 on a fresh snapshot of the owner's live room, run
// inside the bubblewrap sandbox like TestRSA6Migration (same SR_A16_* inputs,
// from a compiled test binary). A live-data run; skipped unless SR_A16_PRE is
// set. No instruction changes after the copy.
//
// Oracle: the room migrates and starts; for each of the owner's existing
// members with a saved client record, the summary asked with that record's
// instructions_through lists exactly the readable sources whose migrated
// changed_sequence is above that cursor, in changed_sequence order, each with
// its current revision; asked again with that answer's through_sequence it
// lists nothing. The readable set is the member's own summary at cursor 0; the
// changed_sequence values are read from the migrated database and checked
// against the migration rule (newest retained update event, else the floor).
func TestAT333R1Migration(t *testing.T) {
	pre := os.Getenv("SR_A16_PRE")
	if pre == "" {
		t.Skip("SR_A16_PRE not set: R-1 is the live-snapshot rehearsal")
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
		t.Fatalf("AT333_SETUP_FAILURE: copy config: %v %s", err, out)
	}
	_ = os.RemoveAll(filepath.Join(root, "data", "attachments"))
	if out, err := exec.Command("cp", "-r", os.Getenv("SR_A16_ATT"), filepath.Join(root, "data", "attachments")).CombinedOutput(); err != nil {
		t.Fatalf("AT333_SETUP_FAILURE: copy attachments: %v %s", err, out)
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
	// The saved cursors, before the migration touches anything.
	cursors := map[string]int64{}
	rows, err := db.Query(`SELECT member_id, body FROM client_records`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		var body []byte
		_ = rows.Scan(&id, &body)
		var rec struct {
			InstructionsThrough int64 `json:"instructions_through"`
		}
		if json.Unmarshal(body, &rec) == nil {
			cursors[id] = rec.InstructionsThrough
		}
	}
	rows.Close()
	var floor int64
	_ = db.QueryRow(`SELECT floor FROM project_sequence WHERE singleton=1`).Scan(&floor)
	db.Close()
	t.Logf("snapshot: %d migrations applied, %d saved client records, floor %d", applied, len(cursors), floor)

	started := time.Now()
	out, err := exec.Command(os.Getenv("SR_A16_MIGRATE"), projectDoc.ProjectID, dbPath).CombinedOutput()
	t.Logf("MIGRATION %s: %s", time.Since(started).Round(time.Millisecond), strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatalf("R-1: hand migration failed: %v\n%s", err, out)
	}

	db = f.openDB("ro")
	var after int
	_ = db.QueryRow(`SELECT count(*) FROM schema_migrations`).Scan(&after)
	if after != applied+1 {
		t.Errorf("R-1: schema_migrations holds %d rows after, %d before; want one more (0051)", after, applied)
	}
	// changed_sequence per source, against the migration rule.
	type source struct {
		kind, id string
		revision int
		changed  int64
	}
	changed := map[string]int64{} // "room" or "channel:<id>" -> changed_sequence
	var integrity string
	_ = db.QueryRow(`PRAGMA integrity_check`).Scan(&integrity)
	if integrity != "ok" {
		t.Errorf("R-1: integrity_check: %s", integrity)
	}
	check := func(key, q string, args ...any) {
		var got, want int64
		if err := db.QueryRow(q, args...).Scan(&got, &want); err != nil {
			t.Fatalf("R-1: %s: %v", key, err)
		}
		changed[key] = got
		if got != want {
			t.Errorf("R-1: %s changed_sequence %d, the migration rule gives %d", key, got, want)
		}
	}
	check("room", `SELECT changed_sequence,
 coalesce((SELECT max(sequence) FROM durable_events WHERE event_type='room.instructions.updated' AND affected_entity_type='room'),
          (SELECT floor FROM project_sequence WHERE singleton=1)) FROM room_instructions`)
	crow, err := db.Query(`SELECT channel_id FROM channel_instructions`)
	if err != nil {
		t.Fatal(err)
	}
	var channelIDs []string
	for crow.Next() {
		var id string
		_ = crow.Scan(&id)
		channelIDs = append(channelIDs, id)
	}
	crow.Close()
	for _, id := range channelIDs {
		check("channel:"+id, `SELECT changed_sequence,
 coalesce((SELECT max(sequence) FROM durable_events WHERE event_type='channel.instructions.updated' AND affected_entity_type='channel' AND affected_entity_id=?),
          (SELECT floor FROM project_sequence WHERE singleton=1)) FROM channel_instructions WHERE channel_id=?`, id, id)
	}
	db.Close()

	// The room starts on the migrated copy and serves its members.
	f.up()
	if n := len(f.members(f.operator())); n == 0 {
		t.Fatalf("R-1: the migrated room started but lists no members")
	}
	f.down()
	// The summary route answers only a member's own agent session, and the
	// copy has none, so the answer is read from the room's own code on the
	// migrated file: the repository call the route makes for the instruction
	// part of the summary (InstructionChangesAfter).
	store, err := storage.Open(projectDoc.ProjectID, dbPath)
	if err != nil {
		t.Fatalf("R-1: production open of the migrated file: %v", err)
	}
	defer store.Close()
	sessions, err := session.NewManager("at333-r1", session.Config{})
	if err != nil {
		t.Fatal(err)
	}
	repo, err := chat.New(context.Background(), store, sessions, chat.Config{})
	if err != nil {
		t.Fatalf("AT333_SETUP_FAILURE: open the room's repository on the copy: %v", err)
	}
	type entry = chat.InstructionChange
	type summary struct {
		Instructions chat.InstructionChanges
	}
	ask := func(member string, cursor int64) summary {
		r, err := repo.InstructionChangesAfter(context.Background(), member, cursor)
		if err != nil {
			t.Fatalf("AT333_SETUP_FAILURE: instruction changes for %s at cursor %d: %v", member, cursor, err)
		}
		return summary{Instructions: r}
	}
	key := func(e entry) string {
		if e.Source == "room" {
			return "room"
		}
		return "channel:" + e.ChannelID
	}
	ids := make([]string, 0, len(cursors))
	for id := range cursors {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var checked, listed, below int
	for _, id := range ids {
		cursor := cursors[id]
		all := ask(id, 0).Instructions.Changed // every readable source (all sequences are above 0)
		want := map[string]int64{}
		for _, e := range all {
			if changed[key(e)] > cursor {
				want[key(e)] = e.Revision
			}
		}
		got := ask(id, cursor)
		gotKeys := map[string]int64{}
		var lastSeq int64
		for i, e := range got.Instructions.Changed {
			gotKeys[key(e)] = e.Revision
			seq := changed[key(e)]
			if i > 0 && seq < lastSeq {
				t.Errorf("R-1: %s at cursor %d: sources not in changed_sequence order: %+v", id, cursor, got.Instructions.Changed)
			}
			lastSeq = seq
		}
		if fmt.Sprint(gotKeys) != fmt.Sprint(want) {
			t.Errorf("R-1: %s at cursor %d: listed %v, want exactly %v", id, cursor, gotKeys, want)
		}
		if cursor < floor {
			below++
		}
		listed += len(got.Instructions.Changed)
		if again := ask(id, got.Instructions.ThroughSequence); len(again.Instructions.Changed) != 0 {
			t.Errorf("R-1: %s at the answer's through_sequence %d: listed %+v, want nothing", id, got.Instructions.ThroughSequence, again.Instructions.Changed)
		}
		checked++
	}
	t.Logf("R-1: %d members checked (%d with a saved cursor below the floor %d); %d source listings in the first answers; sources %d (room + %d channels)",
		checked, below, floor, listed, len(changed), len(channelIDs))
	if checked == 0 {
		t.Errorf("R-1: no member with a saved client record was checked")
	}
}
