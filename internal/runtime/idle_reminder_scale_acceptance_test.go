//go:build acceptance

package runtime

import (
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestIdleReminderScalesWithRoomHistory seeds the same open workload on independently copied workload
// fixtures. Collect the actual pass query and plan with scratch SQL tracing.
func TestIdleReminderScalesWithRoomHistory(t *testing.T) {
	path1, path10 := os.Getenv("TEAMUP_IDLE_REMINDER_DB_1X"), os.Getenv("TEAMUP_IDLE_REMINDER_DB_10X")
	if path1 == "" && path10 == "" {
		t.Skip("set TEAMUP_IDLE_REMINDER_DB_1X and TEAMUP_IDLE_REMINDER_DB_10X to disposable baseline and scaled database copies")
	}
	if !filepath.IsAbs(path1) || !filepath.IsAbs(path10) || path1 == path10 {
		t.Fatal("need two distinct absolute paths to disposable database copies")
	}
	var size1 int
	for _, arm := range []struct{ label, snapshot string }{{"1x", path1}, {"10x", path10}} {
		t.Run(arm.label, func(t *testing.T) {
			r := openReminderScaleRoom(t, arm.snapshot)
			var messages int
			r.check(r.store.DB().QueryRow("SELECT count(*) FROM messages").Scan(&messages))
			t.Logf("fixture message count: %d", messages)
			switch arm.label {
			case "1x":
				size1 = messages
			case "10x":
				if size1 == 0 || messages < 9*size1 {
					t.Fatalf("10x fixture has %d messages for a 1x fixture of %d", messages, size1)
				}
			}
			workers := make(map[reminderQuestion]string, 50)
			for i := 0; i < 50; i++ {
				key := fmt.Sprintf("at459-scale-%02d", i)
				r.agent = r.addWorker(key, "Worker "+key)
				r.report("running", "idle", nil, 0)
				q := r.ask(key, r.agent, 4*time.Hour, r.operator)
				r.receipt(q, r.agent, "none")
				workers[q] = r.agent
			}
			r.advance(15*time.Minute - time.Millisecond)
			for q := range workers {
				r.mail(q)
			}
			start := time.Now()
			r.advance(time.Millisecond)
			t.Logf("scheduler wall time at reminder boundary: %s", time.Since(start))
			failures := 0
			for q, worker := range workers {
				var count int
				r.check(r.store.DB().QueryRow(`SELECT count(*) FROM messages m JOIN message_receipts e ON e.message_id=m.message_id
					JOIN channels c ON c.channel_id=m.channel_id
					WHERE m.regarding_message_id=? AND e.member_id=? AND c.kind='private_mail'
					AND m.content_text LIKE 'Idle with a reply owed to %'`, q.id, worker).Scan(&count))
				if count != 1 {
					failures++
				}
			}
			if failures != 0 {
				t.Fatalf("%d of 50 eligible open receipts lacked exactly one reminder", failures)
			}
		})
	}
}

func openReminderScaleRoom(t *testing.T, snapshot string) *reminderRoom {
	t.Helper()
	// The supplied file is already a self-contained scratch snapshot. Open it
	// read-only and make a new private copy for this arm's writes.
	if _, err := os.Stat(snapshot); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeConfigFile(t, dir, "settings.json", `{"format_version":2}`)
	writeConfigFile(t, dir, "instructions/room.md", "Use the scratch room for the idle reminder scale test.")
	state := filepath.Join(dir, "state")
	if err := os.Mkdir(state, 0700); err != nil {
		t.Fatal(err)
	}
	source := url.URL{Scheme: "file", Path: snapshot, RawQuery: "mode=ro"}
	src, err := sql.Open("sqlite", source.String())
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	r := &reminderRoom{t: t, dir: dir, clock: &reminderClock{now: time.Now().UTC()}}
	r.check(src.QueryRow("SELECT project_id FROM project_metadata WHERE singleton=1").Scan(&r.projectID))
	r.check(src.QueryRow("SELECT member_id FROM members WHERE kind='human' AND status='active' ORDER BY created_at_us LIMIT 1").Scan(&r.human))
	r.check(src.QueryRow("SELECT channel_id FROM channels WHERE is_global=1 AND status='active'").Scan(&r.channel))
	// VACUUM INTO creates the destination without mutating the source.
	_, err = src.Exec("VACUUM INTO ?", filepath.Join(state, "room.sqlite3"))
	r.check(err)
	r.check(os.Chmod(filepath.Join(state, "room.sqlite3"), 0600))
	r.start()
	t.Cleanup(r.stop)
	return r
}
