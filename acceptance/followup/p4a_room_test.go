//go:build acceptance

package followup

// P4a-1 slice acceptance: notes 2b9c3dbd, contract A28/A29.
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

type p4Actor struct{ id, subject, handle string }
type p4Reply struct {
	status int
	header http.Header
	body   []byte
}

func (f *fixture) p4Request(method, path, handle string, body []byte, revision string) p4Reply {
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
	req.Header.Set("Idempotency-Key", fmt.Sprintf("p4a-%d", time.Now().UnixNano()))
	resp, err := (&http.Client{Transport: tr, Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		return p4Reply{status: 0, body: []byte(err.Error())}
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return p4Reply{status: 0, body: []byte(err.Error())}
	}
	return p4Reply{resp.StatusCode, resp.Header.Clone(), b}
}
func p4Verify(t *testing.T, r p4Reply, status int, code, prefix string) {
	t.Helper()
	var e struct {
		Error struct {
			Code string `json:"code"`
		}
	}
	_ = json.Unmarshal(r.body, &e)
	if r.status == 0 {
		t.Fatalf("P4A_SETUP_FAILURE: transport failed: %s", r.body)
	}
	if r.status != status || (code != "" && e.Error.Code != code) {
		t.Fatalf("%s: want HTTP %d %s; got HTTP %d %s", prefix, status, code, r.status, r.body)
	}
}
func p4Check(t *testing.T, r p4Reply, status int, code string) {
	t.Helper()
	p4Verify(t, r, status, code, "P4A_PRODUCT_FAILURE")
}
func p4SetupCheck(t *testing.T, r p4Reply, status int, code string) {
	t.Helper()
	p4Verify(t, r, status, code, "P4A_SETUP_FAILURE")
}
func (f *fixture) p4Reconnect(a p4Actor) p4Actor {
	f.t.Helper()
	c := f.connect(a.subject, a.subject, nil)
	if c.Handle == "" {
		f.t.Fatalf("P4A_SETUP_FAILURE: reconnect: %d %s", c.Result.Status, c.Result.Body)
	}
	a.handle = c.Handle
	return a
}
func (f *fixture) p4Actor(name string) p4Actor {
	f.t.Helper()
	id := f.enroll(name, name)
	c := f.connect(name, name, nil)
	if c.Handle == "" {
		f.t.Fatalf("P4A_SETUP_FAILURE: bootstrap %s: %d %s", name, c.Result.Status, c.Result.Body)
	}
	return p4Actor{id, name, c.Handle}
}
func p4Room(t *testing.T) (*fixture, string) {
	t.Helper()
	f := newFixture(t)
	f.up()
	return f, f.sender()
}
func (a p4Actor) record() string           { return "/v1/members/" + a.id + "/client-record" }
func (a p4Actor) messages() string         { return "/v1/members/" + a.id + "/messages" }
func (f *fixture) p4Get(a p4Actor) p4Reply { return f.p4Request("GET", a.record(), a.handle, nil, "") }
func (f *fixture) p4Put(a p4Actor, body []byte, revision string) p4Reply {
	return f.p4Request("PUT", a.record(), a.handle, body, revision)
}
func p4Revision(t *testing.T, r p4Reply, n int) {
	t.Helper()
	if r.header.Get("Teamup-Revision") != strconv.Itoa(n) {
		t.Fatalf("want revision %d got headers %v body %s", n, r.header, r.body)
	}
}
func p4Same(t *testing.T, a, b p4Reply) {
	t.Helper()
	if a.status != b.status || a.header.Get("Teamup-Revision") != b.header.Get("Teamup-Revision") || !bytes.Equal(a.body, b.body) {
		t.Fatalf("record changed: before=%+v after=%+v", a, b)
	}
}

func TestP4aC24aSelfOnly(t *testing.T) {
	f, _ := p4Room(t)
	a := f.p4Actor("a")
	b := f.p4Actor("b")
	p4Check(t, f.p4Put(b, []byte(`{"b":1}`), "0"), 204, "")
	before := f.p4Get(b)
	p4Check(t, f.p4Put(a, []byte(`{"a":1}`), "0"), 204, "")
	p4Check(t, f.p4Get(a), 200, "")
	for _, method := range []string{"GET", "PUT"} {
		p4Check(t, f.p4Request(method, b.record(), a.handle, []byte(`{}`), "1"), 404, "not_found")
	}
	p4Same(t, before, f.p4Get(b))
}
func TestP4aC24bRawRoundTrip(t *testing.T) {
	f, _ := p4Room(t)
	a := f.p4Actor("raw")
	body := []byte(" { \"z\" : 2, \"a\": \"\\u263a\" }\n")
	p4Check(t, f.p4Put(a, body, "0"), 204, "")
	r := f.p4Get(a)
	p4Check(t, r, 200, "")
	p4Revision(t, r, 1)
	if !bytes.Equal(r.body, body) || r.header.Get("Content-Type") != "application/json" {
		t.Fatalf("raw roundtrip/content-type differs: %s %q", r.header, r.body)
	}
}
func TestP4aC24cCAS(t *testing.T) {
	f, _ := p4Room(t)
	a := f.p4Actor("cas")
	r := f.p4Get(a)
	p4Check(t, r, 204, "")
	p4Revision(t, r, 0)
	r = f.p4Put(a, []byte(`{"n":1}`), "0")
	p4Check(t, r, 204, "")
	p4Revision(t, r, 1)
	before := f.p4Get(a)
	r = f.p4Put(a, []byte(`{"stale":true}`), "0")
	p4Check(t, r, 409, "revision_conflict")
	p4Revision(t, r, 1)
	p4Same(t, before, f.p4Get(a))
	// The start barrier sends two writes with the exact same last-read revision.
	start := make(chan struct{})
	out := make(chan p4Reply, 2)
	var wg sync.WaitGroup
	for _, body := range []string{`{"winner":"a"}`, `{"winner":"b"}`} {
		wg.Add(1)
		go func(b string) { defer wg.Done(); <-start; out <- f.p4Put(a, []byte(b), "1") }(body)
	}
	close(start)
	wg.Wait()
	close(out)
	counts := map[int]int{}
	for r := range out {
		counts[r.status]++
		p4Revision(t, r, 2)
		if r.status == 409 {
			p4Check(t, r, 409, "revision_conflict")
		}
	}
	if counts[204] != 1 || counts[409] != 1 {
		t.Fatalf("concurrent CAS wants one204 one409: %v", counts)
	}
	r = f.p4Get(a)
	p4Revision(t, r, 2)
	if string(r.body) != `{"winner":"a"}` && string(r.body) != `{"winner":"b"}` {
		t.Fatalf("torn CAS body: %s", r.body)
	}
}
func TestP4aC24dInvalidJSON(t *testing.T) {
	f, _ := p4Room(t)
	a := f.p4Actor("invalid")
	p4Check(t, f.p4Put(a, []byte(`{"ok":true}`), "0"), 204, "")
	before := f.p4Get(a)
	p4Check(t, f.p4Put(a, []byte(`{"broken":`), "1"), 400, "invalid_request")
	p4Same(t, before, f.p4Get(a))
}
func TestP4aC24eReplaced(t *testing.T) {
	f, _ := p4Room(t)
	a := f.p4Actor("replace")
	body := []byte(`{"stable":1}`)
	p4Check(t, f.p4Put(a, body, "0"), 204, "")
	old := a
	c := f.connect(a.subject, a.subject, nil)
	if c.Handle == "" {
		t.Fatalf("P4A_SETUP_FAILURE: reconnect: %s", c.Result.Body)
	}
	a.handle = c.Handle
	for _, m := range []string{"GET", "PUT"} {
		p4Check(t, f.p4Request(m, old.record(), old.handle, []byte(`{}`), "1"), 401, "replaced")
	}
	r := f.p4Get(a)
	p4Check(t, r, 200, "")
	p4Revision(t, r, 1)
	if !bytes.Equal(body, r.body) {
		t.Fatal("replacement changed record")
	}
}
func TestP4aC24fLifecycle(t *testing.T) {
	f, h := p4Room(t)
	a := f.p4Actor("life")
	r := f.p4Get(a)
	p4Check(t, r, 204, "")
	p4Revision(t, r, 0)
	p4Check(t, f.p4Put(a, []byte(`{"persist":1}`), "0"), 204, "")
	before := f.p4Get(a)
	f.restart()
	a = f.p4Reconnect(a)
	p4Same(t, before, f.p4Get(a))
	h = f.sender()
	m := f.member(h, a.id)
	r = f.p4JSON("POST", "/v1/members/"+a.id+":dismiss", f.operator(), map[string]any{"expected_revision": m.Revision, "confirm": true, "options": map[string]any{"delete_native_session": false}, "idempotency_key": "p4-dismiss"})
	if r.status != 200 && r.status != 202 {
		t.Fatalf("P4A_SETUP_FAILURE: fixture dismissal: %d %s", r.status, r.body)
	}
	// A30: authentication rejects the dismissed handle before route dispatch.
	p4Check(t, f.p4Get(a), 401, "")
	f.p4DismissalRows(a.id)
}

// A30/FUC-10 method: VACUUM INTO provides a consistent standalone copy.
// Open both the source and the copy read-only; inspect lifecycle state only
// on the copy, without bypassing the dismissed handle's authentication.
func (f *fixture) p4DismissalRows(member string) {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	livePath := filepath.Join(f.teamup(), "data", "room.sqlite3")
	copyPath := filepath.Join(f.root, "dismissal-room-copy.sqlite3")
	readonly := func(path string) string { return (&url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}).String() }
	source, err := sql.Open("sqlite", readonly(livePath))
	if err != nil {
		f.t.Fatalf("P4A_SETUP_FAILURE: open snapshot source: %v", err)
	}
	if _, err = source.ExecContext(ctx, "VACUUM INTO ?", copyPath); err != nil {
		_ = source.Close()
		f.t.Fatalf("P4A_SETUP_FAILURE: VACUUM INTO owned copy: %v", err)
	}
	if err = source.Close(); err != nil {
		f.t.Fatalf("P4A_SETUP_FAILURE: close snapshot source: %v", err)
	}
	copyDB, err := sql.Open("sqlite", readonly(copyPath))
	if err != nil {
		f.t.Fatalf("P4A_SETUP_FAILURE: open read-only copy: %v", err)
	}
	defer copyDB.Close()
	var records, members int
	if err = copyDB.QueryRowContext(ctx, "SELECT count(*) FROM client_records WHERE member_id = ?", member).Scan(&records); err != nil {
		f.t.Fatalf("P4A_PRODUCT_FAILURE: inspect client_records on copy: %v", err)
	}
	if err = copyDB.QueryRowContext(ctx, "SELECT count(*) FROM members WHERE member_id = ?", member).Scan(&members); err != nil {
		f.t.Fatalf("P4A_PRODUCT_FAILURE: inspect members on copy: %v", err)
	}
	proof := map[string]any{"method": "VACUUM INTO, read-only SQL on copy", "copy": copyPath, "sha256": sha256File(f.t, copyPath), "member_id": member, "client_records_rows": records, "members_rows": members}
	data, err := json.MarshalIndent(proof, "", "  ")
	if err != nil {
		f.t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(f.root, "dismissal-sql-proof.json"), data, 0o600); err != nil {
		f.t.Fatalf("P4A_SETUP_FAILURE: save SQL proof: %v", err)
	}
	f.t.Logf("A30 C-24f SQL proof: %s", data)
	// The copy and its proof are kept by default, outside the fixture that a
	// passing run removes: in FU_EVIDENCE_DIR, else <scratch>/evidence.
	dir := os.Getenv("FU_EVIDENCE_DIR")
	if dir == "" {
		dir = filepath.Join(scratchParent(), "evidence")
	}
	{
		keep := filepath.Join(dir, strings.ReplaceAll(f.t.Name(), "/", "_"))
		if err := os.MkdirAll(keep, 0o700); err != nil {
			f.t.Fatalf("P4A_SETUP_FAILURE: evidence dir: %v", err)
		}
		for _, name := range []string{"dismissal-room-copy.sqlite3", "dismissal-sql-proof.json"} {
			b, err := os.ReadFile(filepath.Join(f.root, name))
			if err == nil {
				err = os.WriteFile(filepath.Join(keep, name), b, 0o600)
			}
			if err != nil {
				f.t.Fatalf("P4A_SETUP_FAILURE: keep %s: %v", name, err)
			}
		}
		f.t.Logf("A30 C-24f SQL evidence kept in %s", keep)
	}
	if records != 0 || members != 1 {
		f.t.Fatalf("P4A_PRODUCT_FAILURE: dismissal copy has client_records=%d members=%d; want 0 and 1", records, members)
	}
}
func TestP4aC24gBounds(t *testing.T) {
	f, _ := p4Room(t)
	a := f.p4Actor("bounds")
	for i, n := range []int{65535, 65536} {
		body := []byte("{" + strings.Repeat(" ", n-2) + "}")
		r := f.p4Put(a, body, strconv.Itoa(i))
		p4Check(t, r, 204, "")
		p4Revision(t, r, i+1)
		if !bytes.Equal(f.p4Get(a).body, body) {
			t.Fatalf("boundary %d changed bytes", n)
		}
	}
	before := f.p4Get(a)
	p4Check(t, f.p4Put(a, []byte("{"+strings.Repeat(" ", 65535)+"}"), "2"), 413, "record_too_large")
	p4Same(t, before, f.p4Get(a))
}
func (f *fixture) p4JSON(method, path, handle string, body any) p4Reply {
	f.t.Helper()
	var b []byte
	if body != nil {
		var e error
		b, e = json.Marshal(body)
		if e != nil {
			f.t.Fatal(e)
		}
	}
	return f.p4Request(method, path, handle, b, "")
}
func (f *fixture) p4Send(handle, channel string, recipients []string, text, priority string) string {
	f.t.Helper()
	r := f.p4JSON("POST", "/v1/messages", handle, map[string]any{"channel_id": channel, "recipient_member_ids": recipients, "content": map[string]any{"format": "text/plain", "text": text}, "priority": priority})
	p4SetupCheck(f.t, r, 201, "")
	var d struct {
		Message struct {
			ID string `json:"id"`
		}
	}
	if json.Unmarshal(r.body, &d) != nil || d.Message.ID == "" {
		f.t.Fatalf("P4A_SETUP_FAILURE: fixture send: %s", r.body)
	}
	return d.Message.ID
}
func TestP4aC24hOpaque(t *testing.T) {
	f, h := p4Room(t)
	a := f.p4Actor("opaque")
	b := f.p4Actor("other")
	ch := f.channelID(h)
	id := f.p4Send(h, ch, []string{a.id}, "must stay queued", "normal")
	paths := []string{a.messages() + "?after_sequence=0&limit=100", a.messages() + ":summary?after_sequence=0", "/v1/messages/" + id, b.record()}
	before := make([]p4Reply, len(paths))
	for i, p := range paths {
		handle := a.handle
		if p == b.record() {
			handle = b.handle
		}
		before[i] = f.p4Request("GET", p, handle, nil, "")
	}
	body := []byte(`{"state":"landed","handing_over":true,"bogus_ids":["msg_unknown"],"delivered_through":9223372036854775807}`)
	p4Check(t, f.p4Put(a, body, "0"), 204, "")
	if !bytes.Equal(f.p4Get(a).body, body) {
		t.Fatal("opaque record interpreted")
	}
	for i, p := range paths {
		handle := a.handle
		if p == b.record() {
			handle = b.handle
		}
		p4Same(t, before[i], f.p4Request("GET", p, handle, nil, ""))
	}
}
