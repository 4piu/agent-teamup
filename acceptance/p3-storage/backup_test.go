//go:build acceptance

package p3storage

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

func (f *fixture) projectID() string {
	f.t.Helper()
	var status struct {
		ProjectID string `json:"project_id"`
	}
	if err := json.Unmarshal([]byte(f.must("server", "status", "--json")), &status); err != nil || status.ProjectID == "" {
		f.t.Fatalf("server status has no project_id: %v", err)
	}
	return status.ProjectID
}

func integrityOK(t *testing.T, db string) {
	t.Helper()
	conn, err := sql.Open("sqlite", "file:"+db+"?mode=ro&immutable=1")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var result string
	if err := conn.QueryRow(`PRAGMA integrity_check`).Scan(&result); err != nil || result != "ok" {
		t.Fatalf("integrity_check of %s: %q %v", db, result, err)
	}
}

// B1: backup of a room that is running, then restore into a fresh, stopped
// project and start it (contract A8 row B1; C-12 clean case).
func TestB1BackupAndRestore(t *testing.T) {
	f := newFixture(t)
	f.up()
	op := f.sender()
	memberID, _ := f.connectOrFatal("b1", "B1 Agent")
	channel := f.channelID(op)
	file := []byte("b1 attachment bytes\n")
	first := f.post(op, channel, memberID, "b1 first", nil)
	withFile := f.post(op, channel, memberID, "b1 with file", file)
	last := f.post(op, channel, memberID, "b1 last", nil)
	admitted := []string{first.ID, withFile.ID, last.ID}
	if len(withFile.Attachments) != 1 {
		t.Fatalf("fixture precondition: attachment was not admitted: %+v", withFile)
	}
	var doc struct {
		Revision string `json:"revision"`
	}
	f.do(http.MethodGet, "/v1/config", op, nil).decode(t, &doc)
	if r := f.do(http.MethodPut, "/v1/config/settings", op, map[string]any{"expected_revision": doc.Revision, "values": map[string]any{"excerpt_bytes": 321}}); r.Status != http.StatusOK {
		t.Fatalf("fixture precondition: edit a setting: %d %s", r.Status, r.Body)
	}
	// Page size 2 forces several pages for the known messages. The comparison
	// must not be vacuous: the three admitted message IDs must be in the source
	// list, in the order they were sent.
	wantList, _, wantPages := f.listMessages(op, 2)
	if wantPages < 2 {
		t.Fatalf("fixture precondition: the source list came in %d non-empty page(s) of 2, want at least 2 non-empty", wantPages)
	}
	pos := map[string]int{}
	for i, m := range wantList {
		pos[m.ID] = i
	}
	prev := -1
	for _, id := range admitted {
		at, ok := pos[id]
		if !ok || at <= prev {
			t.Fatalf("fixture precondition: admitted message %s is missing or out of order in the source list %v", id, wantList)
		}
		prev = at
	}
	var wantTexts []string
	for _, m := range wantList {
		wantTexts = append(wantTexts, m.Text)
	}
	projectID := f.projectID()

	out, code, path := f.backup()
	if code != 0 || strings.TrimSpace(out) != "Backed up to "+path+"." || path == "" {
		t.Fatalf("backup must print exactly `Backed up to <path>.` and exit 0, got exit %d:\n%s", code, out)
	}
	wantParent := filepath.Join(f.env2("HOME"), ".local", "share", "teamup", "backups", projectID)
	if filepath.Dir(path) != wantParent || !backupFolderName.MatchString(filepath.Base(path)) {
		t.Fatalf("default backup path %s, want %s/<UTC yyyymmddThhmmss.mmmZ>", path, wantParent)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("backup folder %s mode: %v %v, want 0700", path, info, err)
	}
	checkManifest(t, path, projectID)
	integrityOK(t, filepath.Join(path, "data", "room.sqlite3"))

	f.down()           // restore keeps the room ID, so the source room must not be running
	g := newFixture(t) // fresh, stopped project
	restoreInto(t, path, g.teamup())
	g.up()
	gop := g.sender()
	gotList, gotRaw, gotPages := g.listMessages(gop, 2)
	_ = os.WriteFile(filepath.Join(g.root, "b1-restored-list.txt"), []byte(gotRaw), 0o600)
	if gotPages < 2 {
		t.Fatalf("restored list came in %d non-empty page(s) of 2, want at least 2 non-empty", gotPages)
	}
	if len(gotList) != len(wantList) {
		t.Fatalf("restored %d messages, want %d: %v", len(gotList), len(wantList), gotList)
	}
	for i := range wantList {
		if gotList[i].ID != wantList[i].ID || gotList[i].Text != wantList[i].Text {
			t.Fatalf("restored message %d is %+v, want %+v", i+1, gotList[i], wantList[i])
		}
	}
	t.Logf("restored message list equals the source list: %d messages %v", len(gotList), wantTexts)
	restored := filepath.Join(g.teamup(), "data", "attachments", withFile.Attachments[0])
	if data, err := os.ReadFile(restored); err != nil || string(data) != string(file) {
		t.Fatalf("restored attachment %s: %v", restored, err)
	}
	var cfg struct {
		Entries []struct {
			Key     string `json:"key"`
			Running any    `json:"running"`
		} `json:"entries"`
	}
	g.do(http.MethodGet, "/v1/config", gop, nil).decode(t, &cfg)
	found := false
	for _, e := range cfg.Entries {
		if e.Key == "excerpt_bytes" {
			found = true
			if v, _ := e.Running.(float64); v != 321 {
				t.Fatalf("restored setting excerpt_bytes = %v, want 321", e.Running)
			}
		}
	}
	if !found {
		t.Fatal("restored configuration has no excerpt_bytes entry")
	}
}

var missingLine = regexp.MustCompile(`^Backed up to (.+), but (\d+) attachment\(s\) were already missing from the room: (.+)\.$`)

// B1 (missing file): a row whose file is already gone is never silent (A6 item
// 2, A7 item 2): exit 2, the printed line, the ID marked missing, folder kept.
func TestB1MissingAttachmentIsNeverSilent(t *testing.T) {
	f := newFixture(t)
	f.up()
	op := f.sender()
	memberID, _ := f.connectOrFatal("b1m", "B1M Agent")
	sent := f.post(op, f.channelID(op), memberID, "b1m file", []byte("soon gone\n"))
	if len(sent.Attachments) != 1 {
		t.Fatalf("fixture precondition: attachment was not admitted: %+v", sent)
	}
	var gone string
	for _, rel := range []string{"data/attachments", "attachments"} {
		p := filepath.Join(f.teamup(), filepath.FromSlash(rel), sent.Attachments[0])
		if _, err := os.Stat(p); err == nil {
			gone = p
		}
	}
	if gone == "" || os.Remove(gone) != nil {
		t.Fatal("fixture precondition: attachment file not found to remove")
	}
	out, code, _ := f.backup()
	line := strings.TrimSpace(out)
	m := missingLine.FindStringSubmatch(line)
	if code != 2 || m == nil || m[2] != "1" || m[3] != sent.Attachments[0] {
		t.Fatalf("want exit 2 and `Backed up to <path>, but 1 attachment(s) were already missing from the room: %s.`, got exit %d:\n%s", sent.Attachments[0], code, out)
	}
	if info, err := os.Stat(m[1]); err != nil || !info.IsDir() {
		t.Fatalf("backup folder %s was not kept: %v", m[1], err)
	}
	_, missing := checkManifest(t, m[1], f.projectID())
	if len(missing) != 1 || !strings.Contains(missing[0], sent.Attachments[0]) {
		t.Fatalf("manifest must mark %s missing, marked %v", sent.Attachments[0], missing)
	}
}

// B4: refused targets print their text, exit non-zero and leave no folder.
func TestB4FailedBackupLeavesNothing(t *testing.T) {
	f := newFixture(t)
	f.up()
	existing := filepath.Join(f.root, "already-here")
	if err := os.Mkdir(existing, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(existing, "keep")
	if err := os.WriteFile(marker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, code, _ := f.backup("--to", existing)
	if code == 0 || !strings.Contains(out, existing+" already exists.") {
		t.Fatalf("existing target: want `%s already exists.` and non-zero exit, got %d:\n%s", existing, code, out)
	}
	if entries, _ := os.ReadDir(existing); len(entries) != 1 {
		t.Fatalf("existing target was written to: %v", entries)
	}
	notRoot(t)
	readonly := filepath.Join(f.root, "readonly")
	if err := os.Mkdir(readonly, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(readonly, 0o700) })
	target := filepath.Join(readonly, "backup")
	out, code, _ = f.backup("--to", target)
	if code == 0 || !strings.Contains(out, target+" can't be written.") {
		t.Fatalf("unwritable target: want `%s can't be written.` and non-zero exit, got %d:\n%s", target, code, out)
	}
	if _, err := os.Lstat(target); err == nil {
		t.Fatal("a folder was left behind at the unwritable target")
	}
	if entries, _ := os.ReadDir(filepath.Join(f.env2("HOME"), ".local", "share", "teamup", "backups")); len(entries) != 0 {
		t.Fatalf("a failed backup left a default-location folder: %v", entries)
	}
}

// B2: backup while one message a second flows. Nobody is slowed, replaced or
// set offline, and the restored list is a prefix with every file present.
func TestB2BackupUnderTraffic(t *testing.T) {
	f := newFixture(t)
	f.up()
	op := f.sender()
	memberID, conn := f.connectOrFatal("b2", "B2 Agent")
	stream := f.openLedger(conn.Handle, f.through(op))
	channel := f.channelID(op)

	const total = 30
	type result struct {
		text    string
		file    []byte
		id      sentMessage
		latency time.Duration
		err     error
	}
	results := make([]result, total)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for i := 0; i < total; i++ {
			<-tick.C
			r := result{text: sprintf("b2-%03d", i+1)}
			if i%5 == 0 {
				r.file = []byte(sprintf("b2 file %d\n", i+1))
			}
			start := time.Now()
			r.id, r.err = f.postErr(op, channel, memberID, r.text, r.file)
			r.latency = time.Since(start)
			results[i] = r
		}
	}()
	f.socketQuiet() // resolve the socket before any goroutine uses it
	time.Sleep(10 * time.Second)
	var offline []string
	stopWatch := make(chan struct{})
	var watch sync.WaitGroup
	watch.Add(1)
	go func() {
		defer watch.Done()
		for {
			select {
			case <-stopWatch:
				return
			case <-time.After(500 * time.Millisecond):
				if m := f.memberQuiet(op, memberID); m != "online" {
					offline = append(offline, m)
				}
			}
		}
	}()
	out, code, path := f.backup()
	close(stopWatch)
	watch.Wait()
	wg.Wait()
	if code != 0 || path == "" {
		t.Fatalf("backup under traffic exited %d:\n%s", code, out)
	}
	for i, r := range results {
		if r.err != nil {
			t.Errorf("send %d failed during the run: %v", i+1, r.err)
		} else if r.latency > 2*time.Second {
			t.Errorf("send %d waited %s", i+1, r.latency)
		}
	}
	if len(offline) > 0 {
		t.Errorf("member was not online throughout the backup: %v", offline)
	}
	if _, ended := stream.ended(); ended {
		t.Errorf("the connection was closed during the backup:\n%s", stream.text())
	}
	if t.Failed() {
		return
	}
	checkManifest(t, path, f.projectID())
	integrityOK(t, filepath.Join(path, "data", "room.sqlite3"))

	f.down() // restore keeps the room ID, so the source room must not be running
	g := newFixture(t)
	restoreInto(t, path, g.teamup())
	g.up()
	gop := g.sender()
	listedAll, rawPages, restoredPages := g.listMessages(gop, 3)
	listFile := filepath.Join(g.root, "b2-restored-list.txt")
	_ = os.WriteFile(listFile, []byte("every page of GET /v1/messages (limit 3, paged by after_sequence, has_more) as the restored room's human operator\n\n"+rawPages), 0o600)
	// Correlate with the restored database: its message IDs against the list.
	dbIDs := restoredMessageIDs(t, filepath.Join(g.teamup(), "data", "room.sqlite3"))
	inList := map[string]bool{}
	var got []string
	for _, m := range listedAll {
		inList[m.ID] = true
		got = append(got, m.Text)
	}
	missingFromList := 0
	for _, id := range dbIDs {
		if !inList[id] {
			missingFromList++
		}
	}
	t.Logf("restored room: database holds %d messages, the paged list returned %d, %d database IDs absent from the list; every page in %s", len(dbIDs), len(listedAll), missingFromList, listFile)
	if len(dbIDs) > 0 && missingFromList > 0 {
		t.Fatalf("the restored database holds %d messages but the list lacks %d of them; see %s", len(dbIDs), missingFromList, listFile)
	}
	if restoredPages < 2 {
		t.Fatalf("the restored list came in %d non-empty page(s) of 3, want at least 2 non-empty; see %s", restoredPages, listFile)
	}
	if len(listedAll) != len(dbIDs) {
		t.Fatalf("the paged list has %d messages, the restored database %d; see %s", len(listedAll), len(dbIDs), listFile)
	}
	k := 0
	for _, text := range got {
		if strings.HasPrefix(text, "b2-") {
			k++
			if text != sprintf("b2-%03d", k) {
				t.Fatalf("restored list is not a gap-free prefix: %v", got)
			}
		}
	}
	if k < 5 {
		t.Fatalf("restored only %d of the messages sent before the backup began: %v", k, got)
	}
	// The restored messages are the admitted ones: IDs equal the IDs the sends returned.
	idOf := map[string]string{}
	for _, m := range listedAll {
		idOf[m.Text] = m.ID
	}
	for i := 0; i < k; i++ {
		if want := results[i].id.ID; idOf[sprintf("b2-%03d", i+1)] != want {
			t.Fatalf("restored message b2-%03d has ID %q, the send returned %q; see %s", i+1, idOf[sprintf("b2-%03d", i+1)], want, listFile)
		}
	}
	for i := 0; i < k; i++ {
		if results[i].file == nil {
			continue
		}
		p := filepath.Join(g.teamup(), "data", "attachments", results[i].id.Attachments[0])
		if data, err := os.ReadFile(p); err != nil || string(data) != string(results[i].file) {
			t.Fatalf("restored message %d lacks its attachment %s: %v", i+1, p, err)
		}
	}
}

func (f *fixture) memberQuiet(handle, id string) string {
	var out struct {
		Members []memberView `json:"members"`
	}
	r := f.doQuiet(http.MethodGet, "/v1/members", handle)
	if json.Unmarshal(r, &out) != nil {
		return "unreadable"
	}
	for _, m := range out.Members {
		if m.ID == id {
			return m.Presence
		}
	}
	return "missing"
}

// B4 (second backup while one runs): a real overlap with no seam. Enough
// attachment data is seeded that one backup runs for several seconds; the
// second `teamup backup` starts while the first process is still alive and is
// refused with `A backup is already running.` (contract A10 S1). If the first
// had already finished the precondition was not met and both runs are recorded.
func TestB4SecondBackupWhileOneRuns(t *testing.T) {
	f := newFixture(t)
	f.up()
	op := f.sender()
	memberID, _ := f.connectOrFatal("s1", "S1 Agent")
	channel := f.channelID(op)
	megabytes := 1024
	if v := os.Getenv("P3_S1_MB"); v != "" {
		fmt.Sscanf(v, "%d", &megabytes)
	}
	// The seeder honours the room's per-actor send limit: a 429 waits for the
	// room's retry_after_ms and retries the same file; every attempt is counted
	// and the whole seed has a 4 minute bound.
	seedBy := time.Now().Add(4 * time.Minute)
	attemptsMade, limited := 0, 0
	for i := 0; i < megabytes/10; i++ {
		chunk := bytes.Repeat([]byte{byte(i), byte(i >> 8), 'x'}, (10<<20)/3)
		for {
			if time.Now().After(seedBy) {
				t.Fatalf("fixture precondition: the seed did not finish within 4 minutes (%d of %d attached, %d attempts, %d rate limited)", i, megabytes/10, attemptsMade, limited)
			}
			_, status, retry, raw, err := f.postAttempt(op, channel, memberID, sprintf("s1 seed %03d", i), chunk, "")
			attemptsMade++
			if err != nil {
				t.Fatalf("fixture precondition: seed attachment %d: %v", i+1, err)
			}
			if status == http.StatusCreated {
				break
			}
			if status != http.StatusTooManyRequests {
				t.Fatalf("fixture precondition: seed attachment %d: %d %s", i+1, status, raw)
			}
			limited++
			time.Sleep(retry + 10*time.Millisecond)
		}
	}
	t.Logf("seed: %d attachments, %d attempts, %d rate limited", megabytes/10, attemptsMade, limited)
	first := exec.Command(f.executable(), "backup")
	first.Dir, first.Env = f.project, f.env
	var firstOut bytes.Buffer
	first.Stdout, first.Stderr = &firstOut, &firstOut
	started := time.Now()
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- first.Wait() }()
	time.Sleep(300 * time.Millisecond)
	out, code, _ := f.backup()
	var aliveAtRefusal bool
	select {
	case <-done:
		done <- nil
	default:
		aliveAtRefusal = true
	}
	t.Logf("first backup alive at the second's refusal: %v (started %s ago); second exit %d: %s", aliveAtRefusal, time.Since(started), code, strings.TrimSpace(out))
	if !aliveAtRefusal {
		t.Fatalf("precondition not met: the first backup had already finished (%s). Enlarge P3_S1_MB (now %d). first:\n%s\nsecond:\n%s", time.Since(started), megabytes, firstOut.String(), out)
	}
	if code == 0 || !strings.Contains(out, "A backup is already running.") {
		t.Fatalf("second backup while one runs: want `A backup is already running.` and a non-zero exit, got %d:\n%s", code, out)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the first backup did not finish cleanly: %v\n%s", err, firstOut.String())
		}
	case <-time.After(120 * time.Second):
		_ = first.Process.Kill()
		t.Fatal("the first backup did not finish within 120 s")
	}
}

// restoredMessageIDs lists the message IDs in a room database, read-only.
func restoredMessageIDs(t *testing.T, db string) []string {
	t.Helper()
	conn, err := sql.Open("sqlite", "file:"+db+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	rows, err := conn.Query(`SELECT message_id FROM messages ORDER BY accepted_sequence`)
	if err != nil {
		t.Fatalf("read the restored database's messages: %v", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}
