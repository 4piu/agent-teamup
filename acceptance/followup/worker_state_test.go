//go:build acceptance

package followup

// These cases reuse the maintained followup real-server harness at 637cf04a.
// No models, native apps, installed owner room, or predecessor inbox protocol.
import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type liveActor struct{ id, subject, handle string }
type liveReply struct {
	status int
	header http.Header
	body   []byte
}

func (f *fixture) liveRequest(method, path, handle string, body []byte, revision string) liveReply {
	f.t.Helper()
	tr := f.transport(f.socketQuiet())
	defer tr.CloseIdleConnections()
	req, err := http.NewRequest(method, "http://teamup.local"+path, bytes.NewReader(body))
	if err != nil {
		f.t.Fatal(err)
	}
	req.Header.Set("Authorization", "TeamupSession "+handle)
	req.Header.Set("Content-Type", "application/json")
	if revision != "" {
		req.Header.Set("Teamup-Revision", revision)
	}
	req.Header.Set("Idempotency-Key", fmt.Sprintf("state-%d", time.Now().UnixNano()))
	resp, err := (&http.Client{Transport: tr, Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		return liveReply{status: 0, body: []byte(err.Error())}
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return liveReply{status: 0, body: []byte(err.Error())}
	}
	return liveReply{resp.StatusCode, resp.Header.Clone(), b}
}
func liveVerify(t *testing.T, r liveReply, status int, code, prefix string) {
	t.Helper()
	var e struct {
		Error struct {
			Code string `json:"code"`
		}
	}
	_ = json.Unmarshal(r.body, &e)
	if r.status == 0 {
		t.Fatalf("SETUP_FAILURE: transport failed: %s", r.body)
	}
	if r.status != status || (code != "" && e.Error.Code != code) {
		t.Fatalf("%s: want HTTP %d %s; got HTTP %d %s", prefix, status, code, r.status, r.body)
	}
}
func liveCheck(t *testing.T, r liveReply, status int, code string) {
	t.Helper()
	liveVerify(t, r, status, code, "PRODUCT_FAILURE")
}
func liveSetupCheck(t *testing.T, r liveReply, status int, code string) {
	t.Helper()
	liveVerify(t, r, status, code, "SETUP_FAILURE")
}
func (f *fixture) liveReconnect(a liveActor) liveActor {
	f.t.Helper()
	c := f.connect(a.subject, a.subject, nil)
	if c.Handle == "" {
		f.t.Fatalf("SETUP_FAILURE: reconnect: %d %s", c.Result.Status, c.Result.Body)
	}
	a.handle = c.Handle
	return a
}
func (f *fixture) liveActor(name string) liveActor {
	f.t.Helper()
	id := f.enroll(name, name)
	c := f.connect(name, name, nil)
	if c.Handle == "" {
		f.t.Fatalf("SETUP_FAILURE: bootstrap %s: %d %s", name, c.Result.Status, c.Result.Body)
	}
	return liveActor{id, name, c.Handle}
}
func liveRoom(t *testing.T) (*fixture, string) {
	t.Helper()
	f := newFixture(t)
	f.up()
	return f, f.sender()
}
func (a liveActor) record() string           { return "/v1/members/" + a.id + "/client-record" }
func (a liveActor) messages() string         { return "/v1/members/" + a.id + "/messages" }
func (f *fixture) liveGet(a liveActor) liveReply { return f.liveRequest("GET", a.record(), a.handle, nil, "") }
func (f *fixture) livePut(a liveActor, body []byte, revision string) liveReply {
	return f.liveRequest("PUT", a.record(), a.handle, body, revision)
}
func liveRevision(t *testing.T, r liveReply, n int) {
	t.Helper()
	if r.header.Get("Teamup-Revision") != strconv.Itoa(n) {
		t.Fatalf("want revision %d got headers %v body %s", n, r.header, r.body)
	}
}
func liveSame(t *testing.T, a, b liveReply) {
	t.Helper()
	if a.status != b.status || a.header.Get("Teamup-Revision") != b.header.Get("Teamup-Revision") || !bytes.Equal(a.body, b.body) {
		t.Fatalf("record changed: before=%+v after=%+v", a, b)
	}
}

func TestWorkerStateSelfOnly(t *testing.T) {
	f, _ := liveRoom(t)
	a := f.liveActor("a")
	b := f.liveActor("b")
	liveCheck(t, f.livePut(b, []byte(`{"b":1}`), "0"), 204, "")
	before := f.liveGet(b)
	liveCheck(t, f.livePut(a, []byte(`{"a":1}`), "0"), 204, "")
	liveCheck(t, f.liveGet(a), 200, "")
	for _, method := range []string{"GET", "PUT"} {
		liveCheck(t, f.liveRequest(method, b.record(), a.handle, []byte(`{}`), "1"), 404, "not_found")
	}
	liveSame(t, before, f.liveGet(b))
}
func TestWorkerStateRawRoundTrip(t *testing.T) {
	f, _ := liveRoom(t)
	a := f.liveActor("raw")
	body := []byte(" { \"z\" : 2, \"a\": \"\\u263a\" }\n")
	liveCheck(t, f.livePut(a, body, "0"), 204, "")
	r := f.liveGet(a)
	liveCheck(t, r, 200, "")
	liveRevision(t, r, 1)
	if !bytes.Equal(r.body, body) || r.header.Get("Content-Type") != "application/json" {
		t.Fatalf("raw roundtrip/content-type differs: %s %q", r.header, r.body)
	}
}
func TestWorkerStateCAS(t *testing.T) {
	f, _ := liveRoom(t)
	a := f.liveActor("cas")
	r := f.liveGet(a)
	liveCheck(t, r, 204, "")
	liveRevision(t, r, 0)
	r = f.livePut(a, []byte(`{"n":1}`), "0")
	liveCheck(t, r, 204, "")
	liveRevision(t, r, 1)
	before := f.liveGet(a)
	r = f.livePut(a, []byte(`{"stale":true}`), "0")
	liveCheck(t, r, 409, "revision_conflict")
	liveRevision(t, r, 1)
	liveSame(t, before, f.liveGet(a))
	// The start barrier sends two writes with the exact same last-read revision.
	start := make(chan struct{})
	out := make(chan liveReply, 2)
	var wg sync.WaitGroup
	for _, body := range []string{`{"winner":"a"}`, `{"winner":"b"}`} {
		wg.Add(1)
		go func(b string) { defer wg.Done(); <-start; out <- f.livePut(a, []byte(b), "1") }(body)
	}
	close(start)
	wg.Wait()
	close(out)
	counts := map[int]int{}
	for r := range out {
		counts[r.status]++
		liveRevision(t, r, 2)
		if r.status == 409 {
			liveCheck(t, r, 409, "revision_conflict")
		}
	}
	if counts[204] != 1 || counts[409] != 1 {
		t.Fatalf("concurrent CAS wants one204 one409: %v", counts)
	}
	r = f.liveGet(a)
	liveRevision(t, r, 2)
	if string(r.body) != `{"winner":"a"}` && string(r.body) != `{"winner":"b"}` {
		t.Fatalf("torn CAS body: %s", r.body)
	}
}
func TestWorkerStateInvalidJSON(t *testing.T) {
	f, _ := liveRoom(t)
	a := f.liveActor("invalid")
	liveCheck(t, f.livePut(a, []byte(`{"ok":true}`), "0"), 204, "")
	before := f.liveGet(a)
	liveCheck(t, f.livePut(a, []byte(`{"broken":`), "1"), 400, "invalid_request")
	liveSame(t, before, f.liveGet(a))
}
func TestWorkerStateReplaced(t *testing.T) {
	f, _ := liveRoom(t)
	a := f.liveActor("replace")
	body := []byte(`{"stable":1}`)
	liveCheck(t, f.livePut(a, body, "0"), 204, "")
	old := a
	c := f.connect(a.subject, a.subject, nil)
	if c.Handle == "" {
		t.Fatalf("SETUP_FAILURE: reconnect: %s", c.Result.Body)
	}
	a.handle = c.Handle
	for _, m := range []string{"GET", "PUT"} {
		liveCheck(t, f.liveRequest(m, old.record(), old.handle, []byte(`{}`), "1"), 401, "replaced")
	}
	r := f.liveGet(a)
	liveCheck(t, r, 200, "")
	liveRevision(t, r, 1)
	if !bytes.Equal(body, r.body) {
		t.Fatal("replacement changed record")
	}
}
func TestWorkerStateLifecycle(t *testing.T) {
	f, h := liveRoom(t)
	a := f.liveActor("life")
	r := f.liveGet(a)
	liveCheck(t, r, 204, "")
	liveRevision(t, r, 0)
	liveCheck(t, f.livePut(a, []byte(`{"persist":1}`), "0"), 204, "")
	before := f.liveGet(a)
	f.restart()
	a = f.liveReconnect(a)
	liveSame(t, before, f.liveGet(a))
	h = f.sender()
	m := f.member(h, a.id)
	r = f.liveJSON("POST", "/v1/members/"+a.id+":dismiss", f.operator(), map[string]any{"expected_revision": m.Revision, "confirm": true, "options": map[string]any{"delete_native_session": false}, "idempotency_key": "dismiss-worker"})
	if r.status != 200 && r.status != 202 {
		t.Fatalf("SETUP_FAILURE: fixture dismissal: %d %s", r.status, r.body)
	}
	// Authentication rejects the dismissed handle before route dispatch.
	liveCheck(t, f.liveGet(a), 401, "")
	f.liveDismissalRows(a.id)
}

// method: VACUUM INTO provides a consistent standalone copy.
// Open both the source and the copy read-only; inspect lifecycle state only
// on the copy, without bypassing the dismissed handle's authentication.
func (f *fixture) liveDismissalRows(member string) {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	livePath := filepath.Join(f.teamup(), "data", "room.sqlite3")
	copyPath := filepath.Join(f.root, "dismissal-room-copy.sqlite3")
	readonly := func(path string) string { return (&url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}).String() }
	source, err := sql.Open("sqlite", readonly(livePath))
	if err != nil {
		f.t.Fatalf("SETUP_FAILURE: open snapshot source: %v", err)
	}
	if _, err = source.ExecContext(ctx, "VACUUM INTO ?", copyPath); err != nil {
		_ = source.Close()
		f.t.Fatalf("SETUP_FAILURE: VACUUM INTO owned copy: %v", err)
	}
	if err = source.Close(); err != nil {
		f.t.Fatalf("SETUP_FAILURE: close snapshot source: %v", err)
	}
	copyDB, err := sql.Open("sqlite", readonly(copyPath))
	if err != nil {
		f.t.Fatalf("SETUP_FAILURE: open read-only copy: %v", err)
	}
	defer copyDB.Close()
	var records, members int
	if err = copyDB.QueryRowContext(ctx, "SELECT count(*) FROM client_records WHERE member_id = ?", member).Scan(&records); err != nil {
		f.t.Fatalf("PRODUCT_FAILURE: inspect client_records on copy: %v", err)
	}
	if err = copyDB.QueryRowContext(ctx, "SELECT count(*) FROM members WHERE member_id = ?", member).Scan(&members); err != nil {
		f.t.Fatalf("PRODUCT_FAILURE: inspect members on copy: %v", err)
	}
	proof := map[string]any{"method": "VACUUM INTO, read-only SQL on copy", "copy": copyPath, "sha256": sha256File(f.t, copyPath), "member_id": member, "client_records_rows": records, "members_rows": members}
	data, err := json.MarshalIndent(proof, "", "  ")
	if err != nil {
		f.t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(f.root, "dismissal-sql-proof.json"), data, 0o600); err != nil {
		f.t.Fatalf("SETUP_FAILURE: save SQL proof: %v", err)
	}
	f.t.Logf("Stopped worker SQL proof: %s", data)
	// The copy and its proof are kept by default, outside the fixture that a
	// passing run removes: in FU_EVIDENCE_DIR, else <scratch>/evidence.
	dir := os.Getenv("FU_EVIDENCE_DIR")
	if dir == "" {
		dir = filepath.Join(scratchParent(), "evidence")
	}
	{
		keep := filepath.Join(dir, strings.ReplaceAll(f.t.Name(), "/", "_"))
		if err := os.MkdirAll(keep, 0o700); err != nil {
			f.t.Fatalf("SETUP_FAILURE: evidence dir: %v", err)
		}
		for _, name := range []string{"dismissal-room-copy.sqlite3", "dismissal-sql-proof.json"} {
			b, err := os.ReadFile(filepath.Join(f.root, name))
			if err == nil {
				err = os.WriteFile(filepath.Join(keep, name), b, 0o600)
			}
			if err != nil {
				f.t.Fatalf("SETUP_FAILURE: keep %s: %v", name, err)
			}
		}
		f.t.Logf("Stopped worker SQL evidence kept in %s", keep)
	}
	if records != 0 || members != 1 {
		f.t.Fatalf("PRODUCT_FAILURE: dismissal copy has client_records=%d members=%d; want 0 and 1", records, members)
	}
}
func TestWorkerStateBounds(t *testing.T) {
	f, _ := liveRoom(t)
	a := f.liveActor("bounds")
	for i, n := range []int{65535, 65536} {
		body := []byte("{" + strings.Repeat(" ", n-2) + "}")
		r := f.livePut(a, body, strconv.Itoa(i))
		liveCheck(t, r, 204, "")
		liveRevision(t, r, i+1)
		if !bytes.Equal(f.liveGet(a).body, body) {
			t.Fatalf("boundary %d changed bytes", n)
		}
	}
	before := f.liveGet(a)
	liveCheck(t, f.livePut(a, []byte("{"+strings.Repeat(" ", 65535)+"}"), "2"), 413, "record_too_large")
	liveSame(t, before, f.liveGet(a))
}
func (f *fixture) liveJSON(method, path, handle string, body any) liveReply {
	f.t.Helper()
	var b []byte
	if body != nil {
		var e error
		b, e = json.Marshal(body)
		if e != nil {
			f.t.Fatal(e)
		}
	}
	return f.liveRequest(method, path, handle, b, "")
}
func (f *fixture) liveSend(handle, channel string, recipients []string, text, priority string) string {
	f.t.Helper()
	r := f.liveJSON("POST", "/v1/messages", handle, map[string]any{"channel_id": channel, "recipient_member_ids": recipients, "content": map[string]any{"format": "text/plain", "text": text}, "priority": priority})
	liveSetupCheck(f.t, r, 201, "")
	var d struct {
		Message struct {
			ID string `json:"id"`
		}
	}
	if json.Unmarshal(r.body, &d) != nil || d.Message.ID == "" {
		f.t.Fatalf("SETUP_FAILURE: fixture send: %s", r.body)
	}
	return d.Message.ID
}
func TestWorkerStateOpaque(t *testing.T) {
	f, h := liveRoom(t)
	a := f.liveActor("opaque")
	b := f.liveActor("other")
	ch := f.channelID(h)
	id := f.liveSend(h, ch, []string{a.id}, "must stay queued", "normal")
	paths := []string{a.messages() + "?after_sequence=0&limit=100", a.messages() + ":summary?after_sequence=0", "/v1/messages/" + id, b.record()}
	before := make([]liveReply, len(paths))
	for i, p := range paths {
		handle := a.handle
		if p == b.record() {
			handle = b.handle
		}
		before[i] = f.liveRequest("GET", p, handle, nil, "")
	}
	body := []byte(`{"state":"landed","handing_over":true,"bogus_ids":["msg_unknown"],"delivered_through":9223372036854775807}`)
	liveCheck(t, f.livePut(a, body, "0"), 204, "")
	if !bytes.Equal(f.liveGet(a).body, body) {
		t.Fatal("opaque record interpreted")
	}
	for i, p := range paths {
		handle := a.handle
		if p == b.record() {
			handle = b.handle
		}
		liveSame(t, before[i], f.liveRequest("GET", p, handle, nil, ""))
	}
}
