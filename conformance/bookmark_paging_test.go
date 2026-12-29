//go:build linux

package conformance

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/identity"
)

// bookmarkRoom is a started room with a person (the operator's human member),
// an agent and the global channel.
type bookmarkRoom struct {
	t         *testing.T
	harness   *conformanceHarness
	project   string
	api       *externalAPI
	handle    string
	member    string
	agent     string
	agentID   string
	channel   string
	sendCount int
}

func newBookmarkRoom(t *testing.T, name string) *bookmarkRoom {
	t.Helper()
	harness := newConformanceHarness(t)
	project := harness.project(t, name)
	harness.run(t, project, "start")
	r := &bookmarkRoom{t: t, harness: harness, project: project, api: harness.api(t, project)}
	operator := r.expect(http.MethodPost, "/v1/sessions/operator", "", map[string]any{"attach_human": true, "connector_protocol": 1}, http.StatusCreated)
	r.handle = operator["session_handle"].(string)
	r.member = operator["member"].(map[string]any)["id"].(string)
	status, agent := r.api.joinAndBootstrap(map[string]any{
		"adapter_id": "fixture.local", "adapter_version": "1", "subject_namespace": "fixture",
		"subject_value": "bookmark-paging-agent", "display_name": "Bookmark paging agent",
	})
	if status != http.StatusCreated {
		t.Fatalf("agent bootstrap: %d %#v", status, agent)
	}
	r.agent = agent["session_handle"].(string)
	r.agentID = agent["member"].(map[string]any)["id"].(string)
	channels := r.expect(http.MethodGet, "/v1/channels", r.handle, nil, http.StatusOK)
	r.channel = channels["channels"].([]any)[0].(map[string]any)["id"].(string)
	return r
}

func (r *bookmarkRoom) expect(method, path, handle string, body any, want int) map[string]any {
	r.t.Helper()
	status, result := r.api.request(method, path, body, handle)
	if status != want {
		r.t.Fatalf("%s %s: %d %#v; want %d", method, path, status, result, want)
	}
	return result
}

func (r *bookmarkRoom) status(method, path, handle string, body any) int {
	r.t.Helper()
	status, _ := r.api.request(method, path, body, handle)
	return status
}

// send admits one message from the agent to the person and returns its ID.
func (r *bookmarkRoom) send(channel string) string {
	r.t.Helper()
	r.sendCount++
	key := fmt.Sprintf("bookmark-paging-%d", r.sendCount)
	status, result := r.api.requestHeaders(http.MethodPost, "/v1/messages", map[string]any{
		"channel_id": channel, "recipient_member_ids": []string{r.member},
		"content": map[string]any{"format": "text/plain", "text": "bookmark paging " + key},
	}, r.agent, map[string]string{"Idempotency-Key": key})
	if status != http.StatusCreated {
		r.t.Fatalf("send in %s: %d %#v", channel, status, result)
	}
	return result["message"].(map[string]any)["id"].(string)
}

// restart starts the stopped room again. Sessions end with the room, so both
// members sign in again.
func (r *bookmarkRoom) restart() {
	r.t.Helper()
	r.harness.run(r.t, r.project, "start")
	reopened := r.expect(http.MethodPost, "/v1/sessions/operator", "", map[string]any{"attach_human": true, "connector_protocol": 1}, http.StatusCreated)
	if reopened["member"].(map[string]any)["id"] != r.member {
		r.t.Fatalf("the person is a different member after the restart: %#v", reopened["member"])
	}
	r.handle = reopened["session_handle"].(string)
	status, again := r.api.joinAndBootstrap(map[string]any{
		"adapter_id": "fixture.local", "adapter_version": "1", "subject_namespace": "fixture",
		"subject_value": "bookmark-paging-agent", "display_name": "Bookmark paging agent",
	})
	if status != http.StatusCreated || again["member"].(map[string]any)["id"] != r.agentID {
		r.t.Fatalf("the agent after the restart: %d %#v", status, again)
	}
	r.agent = again["session_handle"].(string)
}

// mixedBookmarks bookmarks 45 messages of the global channel and 5 of a second
// channel, the second channel's interleaved one after every nine, and checks the
// full list before any deletion. It returns the live and doomed messages.
func (r *bookmarkRoom) mixedBookmarks(doomedChannel string) (live, doomed []string) {
	r.t.Helper()
	for i := 0; i < 45; i++ {
		live = append(live, r.send(r.channel))
	}
	for i := 0; i < 5; i++ {
		doomed = append(doomed, r.send(doomedChannel))
	}
	var order []string
	for i, id := range live {
		order = append(order, id)
		if (i+1)%9 == 0 {
			order = append(order, doomed[(i+1)/9-1])
		}
	}
	for _, id := range order {
		r.expect(http.MethodPut, r.bookmarks()+"/"+id, r.handle, nil, http.StatusOK)
	}
	if ids, sizes := r.listAll(20); len(ids) != 50 || fmt.Sprint(sizes) != "[20 20 10]" {
		r.t.Fatalf("before the deletion the list holds %d bookmarks in pages %v, want 50 in [20 20 10]", len(ids), sizes)
	}
	return live, doomed
}

func (r *bookmarkRoom) bookmarks() string { return "/v1/members/" + r.member + "/bookmarks" }

func (r *bookmarkRoom) database(mode string) *sql.DB {
	r.t.Helper()
	path := filepath.Join(r.project, ".teamup", "data", "room.sqlite3")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(30000)&mode="+mode)
	if err != nil {
		r.t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	r.t.Cleanup(func() { db.Close() })
	return db
}

// listAll reads every page with the given limit and returns the message IDs in
// order and the page sizes. It fails if a page's next_before is wrongly null
// or set.
func (r *bookmarkRoom) listAll(limit int) (ids []string, sizes []int) {
	r.t.Helper()
	before := ""
	for pages := 0; ; pages++ {
		if pages > 100 {
			r.t.Fatalf("the bookmark list did not end after 100 pages")
		}
		path := fmt.Sprintf("%s?limit=%d", r.bookmarks(), limit)
		if before != "" {
			path += "&before=" + before
		}
		page := r.expect(http.MethodGet, path, r.handle, nil, http.StatusOK)
		rows := page["bookmarks"].([]any)
		for _, row := range rows {
			message := row.(map[string]any)["message"].(map[string]any)
			if message["bookmarked"] != true {
				r.t.Fatalf("a listed message is not marked bookmarked: %#v", message)
			}
			ids = append(ids, message["id"].(string))
		}
		sizes = append(sizes, len(rows))
		cursor, present := page["next_before"]
		if !present {
			r.t.Fatalf("a page of %d rows omits next_before instead of sending a string or null", len(rows))
		}
		next, _ := cursor.(string)
		if next == "" {
			if cursor != nil {
				r.t.Fatalf("next_before is neither a string nor null: %#v", page["next_before"])
			}
			return ids, sizes
		}
		if len(rows) == 0 {
			r.t.Fatalf("an empty page carries a next_before")
		}
		before = next
	}
}

func (r *bookmarkRoom) createChannel(name string) (id string, revision json.Number) {
	r.t.Helper()
	status, result := r.api.requestHeaders(http.MethodPost, "/v1/channels", map[string]any{"name": name}, r.handle,
		map[string]string{"Idempotency-Key": "bookmark-channel-" + name})
	if status != http.StatusCreated {
		r.t.Fatalf("create channel: %d %#v", status, result)
	}
	channel := result
	if nested, ok := result["channel"].(map[string]any); ok {
		channel = nested
	}
	return channel["id"].(string), channel["revision"].(json.Number)
}

func (r *bookmarkRoom) deleteChannel(id string, revision json.Number) {
	r.t.Helper()
	status, result := r.api.requestHeaders(http.MethodPost, "/v1/channels/"+id+":delete", map[string]any{"expected_revision": revision}, r.handle,
		map[string]string{"Idempotency-Key": "bookmark-delete-" + id})
	if status != http.StatusOK {
		r.t.Fatalf("delete channel: %d %#v", status, result)
	}
}

// bookmarkID is a valid room ID: the prefix without its underscore, e.g. "msg".
func bookmarkID(t *testing.T, prefix string) string {
	t.Helper()
	id, err := identity.Generate(prefix)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// Bookmarks of messages in a channel that is being or has been deleted:
// the list omits them from the deletion on, pages keep their size and order
// around them, the purge removes the rows, and removing one always answers 204.
func TestExternalBookmarkListSkipsDeletedChannelsAndPurges(t *testing.T) {
	r := newBookmarkRoom(t, "bookmark-purge")
	doomedChannel, revision := r.createChannel("bookmark-doomed")
	live, doomed := r.mixedBookmarks(doomedChannel)

	r.deleteChannel(doomedChannel, revision)

	want := make([]string, 0, len(live))
	for i := len(live) - 1; i >= 0; i-- {
		want = append(want, live[i])
	}
	ids, sizes := r.listAll(20)
	if fmt.Sprint(sizes) != "[20 20 5]" {
		t.Errorf("after the deletion the pages hold %v rows, want [20 20 5]", sizes)
	}
	if strings.Join(ids, ",") != strings.Join(want, ",") {
		t.Errorf("the readable bookmarks are not newest bookmarked first without repeats or gaps:\n got %v\nwant %v", ids, want)
	}
	// A page that is entirely hidden rows still finds the readable ones.
	if ids, _ := r.listAll(1); strings.Join(ids, ",") != strings.Join(want, ",") {
		t.Errorf("one row per page lost or repeated a bookmark: got %d rows, want %d", len(ids), len(want))
	}

	// A message of the deleted channel can't be bookmarked, and its bookmark
	// can still be removed.
	r.expect(http.MethodPut, r.bookmarks()+"/"+doomed[0], r.handle, nil, http.StatusNotFound)
	for _, id := range doomed[:2] {
		for i := 0; i < 2; i++ {
			if status := r.status(http.MethodDelete, r.bookmarks()+"/"+id, r.handle, nil); status != http.StatusNoContent {
				t.Errorf("DELETE of a bookmark in a deleted channel: %d, want 204", status)
			}
		}
	}

	// The purge removes the rest of the doomed channel's bookmarks and keeps
	// every other one.
	db := r.database("ro")
	count := func(query string, args ...any) int {
		var n int
		if err := db.QueryRow(query, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	deadline := time.Now().Add(60 * time.Second)
	for count(`SELECT count(*) FROM message_bookmarks WHERE message_id IN (?,?,?,?,?)`, anyIDs(doomed)...) != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("the purge left bookmarks of the deleted channel's messages")
		}
		time.Sleep(200 * time.Millisecond)
	}
	if n := count(`SELECT count(*) FROM message_bookmarks WHERE member_id=?`, r.member); n != len(live) {
		t.Errorf("after the purge the member has %d bookmark rows, want the %d of the live channel", n, len(live))
	}
}

// While a deleted channel's rows are still stored, the list, PUT and DELETE
// already treat them as gone. The deletion marker is written with the room
// running, which keeps the purge from starting; a restart then resumes it.
func TestExternalBookmarkHiddenRowsAreGoneBeforeThePurge(t *testing.T) {
	r := newBookmarkRoom(t, "bookmark-hidden")
	doomedChannel, _ := r.createChannel("bookmark-hidden-doomed")
	// The bookmarks are made first, so the marker is the only change below.
	live, doomed := r.mixedBookmarks(doomedChannel)
	rw := r.database("rwc")
	if _, err := rw.Exec(`INSERT INTO channel_deletions(channel_id,started_at_us) VALUES(?,?)`, doomedChannel, time.Now().UnixMicro()); err != nil {
		t.Fatal(err)
	}
	stored := func() int {
		var n int
		if err := rw.QueryRow(`SELECT count(*) FROM message_bookmarks WHERE message_id IN (?,?,?,?,?)`, anyIDs(doomed)...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := stored(); n != len(doomed) {
		t.Fatalf("%d of the doomed bookmarks are stored after the marker, want %d", n, len(doomed))
	}
	want := make([]string, 0, len(live))
	for i := len(live) - 1; i >= 0; i-- {
		want = append(want, live[i])
	}
	// Page sizes are part of the answer: filtering after the limit gives short
	// pages, and a spurious cursor gives a trailing empty page.
	ones := make([]int, len(live))
	for i := range ones {
		ones[i] = 1
	}
	for _, check := range []struct {
		limit int
		sizes string
	}{{20, "[20 20 5]"}, {1, fmt.Sprint(ones)}} {
		ids, sizes := r.listAll(check.limit)
		if strings.Join(ids, ",") != strings.Join(want, ",") {
			t.Errorf("limit %d lists hidden rows or loses live ones: got %d rows, want %d live", check.limit, len(ids), len(want))
		}
		if fmt.Sprint(sizes) != check.sizes {
			t.Errorf("limit %d reads in pages %v, want %s", check.limit, sizes, check.sizes)
		}
	}
	r.expect(http.MethodPut, r.bookmarks()+"/"+doomed[0], r.handle, nil, http.StatusNotFound)
	for _, id := range doomed[:2] {
		for i := 0; i < 2; i++ {
			if status := r.status(http.MethodDelete, r.bookmarks()+"/"+id, r.handle, nil); status != http.StatusNoContent {
				t.Errorf("DELETE of a stored bookmark in a deleted channel: %d, want 204", status)
			}
		}
	}
	if n := stored(); n != len(doomed)-2 {
		t.Errorf("%d doomed bookmarks are stored after two DELETEs, want %d", n, len(doomed)-2)
	}

	// Release: a restart resumes the unfinished deletion and removes the rest.
	r.harness.run(t, r.project, "stop")
	rw.Close()
	r.restart()
	ro := r.database("ro")
	deadline := time.Now().Add(60 * time.Second)
	for {
		var n int
		if err := ro.QueryRow(`SELECT count(*) FROM message_bookmarks WHERE message_id IN (?,?,?,?,?)`, anyIDs(doomed)...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the resumed purge left %d bookmarks of the deleted channel", n)
		}
		time.Sleep(200 * time.Millisecond)
	}
	if ids, _ := r.listAll(20); strings.Join(ids, ",") != strings.Join(want, ",") {
		t.Errorf("after the purge the list changed: got %d rows, want %d", len(ids), len(want))
	}
}

func anyIDs(ids []string) []any {
	result := make([]any, len(ids))
	for i, id := range ids {
		result[i] = id
	}
	return result
}

// Bookmarks with the same time are ordered by message ID, descending, and a
// cursor in the middle of them neither repeats nor skips one. A message in
// another member's private mail can't be bookmarked, and its owner can.
func TestExternalBookmarkTiesAndPrivateMail(t *testing.T) {
	r := newBookmarkRoom(t, "bookmark-ties")
	var ids []string
	for i := 0; i < 4; i++ {
		id := r.send(r.channel)
		r.expect(http.MethodPut, r.bookmarks()+"/"+id, r.handle, nil, http.StatusOK)
		ids = append(ids, id)
	}
	mailChannel, mailMessage := bookmarkID(t, "chn"), bookmarkID(t, "msg")

	r.harness.run(t, r.project, "stop")
	db := r.database("rwc")
	if _, err := db.Exec(`UPDATE message_bookmarks SET bookmarked_at_us=1700000000000000 WHERE member_id=?`, r.member); err != nil {
		t.Fatal(err)
	}
	var system string
	if err := db.QueryRow(`SELECT member_id FROM members WHERE kind='system'`).Scan(&system); err != nil || system == "" {
		t.Fatalf("no system member: %v", err)
	}
	now := time.Now().UnixMicro()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	var sequence int64
	steps := []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO channels(channel_id,name,is_global,status,revision,created_at_us,updated_at_us,kind,private_member_id) VALUES (?,?,0,'active',1,?,?,'private_mail',?)`,
			[]any{mailChannel, "private-bookmarks", now, now, r.member}},
		{`INSERT INTO channel_cohort_members(channel_id,member_id,added_at_us) VALUES (?,?,?)`, []any{mailChannel, r.member, now}},
	}
	for _, step := range steps {
		if _, err := tx.Exec(step.sql, step.args...); err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
	}
	if err := tx.QueryRow(`SELECT next FROM project_sequence WHERE singleton=1`).Scan(&sequence); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	for _, step := range []struct {
		sql  string
		args []any
	}{
		{`UPDATE project_sequence SET next=next+1 WHERE singleton=1`, nil},
		{`INSERT INTO durable_events(sequence,event_id,event_type,schema_version,committed_at_us,actor_role,actor_member_id,affected_entity_type,affected_entity_id,operation,payload_json,target_member_id)
		VALUES (?,?,'message.accepted',1,?,'system',NULL,'message',?,'message.create',?,?)`,
			[]any{sequence, bookmarkID(t, "evt"), now, mailMessage, `{"recipient_member_ids":["` + r.member + `"]}`, r.member}},
		{`INSERT INTO messages(message_id,accepted_sequence,sender_member_id,channel_id,content_format,content_text,priority,created_at_us) VALUES (?,?,?,?,'text/plain',?,'normal',?)`,
			[]any{mailMessage, sequence, system, mailChannel, "Teamup mail for the person", now}},
		{`INSERT INTO message_recipients(message_id,recipient_member_id,accepted_sequence) VALUES (?,?,?)`, []any{mailMessage, r.member, sequence}},
	} {
		if _, err := tx.Exec(step.sql, step.args...); err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	db.Close()
	r.restart()

	want := append([]string(nil), ids...)
	sort.Sort(sort.Reverse(sort.StringSlice(want)))
	for _, limit := range []int{4, 3, 1} {
		got, _ := r.listAll(limit)
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("limit %d: bookmarks that share a time should read by message ID descending:\n got %v\nwant %v", limit, got, want)
		}
	}

	// Private mail: the owner reads and can bookmark it; another member can't.
	r.expect(http.MethodPut, "/v1/members/"+r.agentID+"/bookmarks/"+mailMessage, r.agent, nil, http.StatusNotFound)
	// The seeded mail is a real private mail: its owner reads it by ID.
	r.expect(http.MethodGet, "/v1/messages/"+mailMessage, r.handle, nil, http.StatusOK)
	r.expect(http.MethodPut, r.bookmarks()+"/"+mailMessage, r.handle, nil, http.StatusOK)
	got, _ := r.listAll(20)
	if len(got) != 5 {
		t.Errorf("the owner's list holds %d bookmarks, want 5 with the private mail", len(got))
	}
	agentList := r.expect(http.MethodGet, "/v1/members/"+r.agentID+"/bookmarks", r.agent, nil, http.StatusOK)
	if rows := agentList["bookmarks"].([]any); len(rows) != 0 {
		t.Errorf("the agent's own list shows %d bookmarks, want none", len(rows))
	}
}
