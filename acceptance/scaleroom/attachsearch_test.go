//go:build acceptance

package scaleroom

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

// ATTACHSEARCH (owner's path): a room built and filled at the BASE
// core, stopped, given the Method's hand step (the candidate's embedded
// 0049 bytes in one transaction plus its ledger row), then started on the
// CANDIDATE core. A file name sent before the install is found; so is one
// sent after; and again after a restart. History and attachments are unchanged.
//
// Inputs: SR_BASE_BINARY + SR_BASE_SHA256 (the core at main 16549d72),
// SR_BINARY + SR_EXPECTED_SHA256 (the candidate), SR_MIGRATION_SQL (the
// Candidate's internal/storage/migrations/0049_attachment_search.sql).
func TestOwnerPathHandStep(t *testing.T) {
	base, baseSHA, sqlPath := os.Getenv("SR_BASE_BINARY"), os.Getenv("SR_BASE_SHA256"), os.Getenv("SR_MIGRATION_SQL")
	if base == "" || baseSHA == "" || sqlPath == "" {
		t.Skip("SR_BASE_BINARY, SR_BASE_SHA256 and SR_MIGRATION_SQL not set: attachment search migration needs a base and a candidate core")
	}
	candidate, candidateSHA := binary, os.Getenv("SR_EXPECTED_SHA256")
	binary = base
	os.Setenv("SR_EXPECTED_SHA256", baseSHA)
	f := newFixture(t)
	binary = candidate
	os.Setenv("SR_EXPECTED_SHA256", candidateSHA)

	f.up()
	person := f.sender()
	ch := f.channelID(person)
	agent := f.enroll("sr-as-agent", "SR AS Agent")
	before := []sentMessage{
		f.postFiles(person, ch, agent, "quarterly numbers", "Q3 report.pdf"),
		f.postFiles(person, ch, agent, "see attached", "Résumé final.docx"),
		f.postFiles(person, ch, agent, "budget", "notes.v2.tar.gz", "old report.pdf"),
		f.postFiles(person, ch, agent, "plain words only"),
	}
	if r := f.do(http.MethodDelete, "/v1/attachments/"+before[2].Attachments[1], person, nil); r.Status/100 != 2 {
		t.Fatalf("remove a file: %d %s", r.Status, r.Body)
	}
	// On the base a file name finds nothing: the premise of the whole
	if ids := f.searchIDs(person, "report"); len(ids) != 0 {
		t.Fatalf("base core found a message by file name: %v", ids)
	}
	history := f.messageTexts(person)
	f.down()

	// The hand step: the migration file's bytes, then the ledger row, one transaction.
	raw, err := os.ReadFile(sqlPath)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	db := f.openDB("rwc")
	var count0 int64
	if err := db.QueryRow(`SELECT count(*) FROM message_attachments`).Scan(&count0); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(string(raw)); err != nil {
		t.Fatalf("hand migration: %v", err)
	}
	if _, err := tx.Exec(`INSERT INTO schema_migrations(migration_number, migration_name, checksum_sha256, applied_at_us) VALUES (49, '0049_attachment_search.sql', ?, ?)`, sum[:], time.Now().UnixMicro()); err != nil {
		t.Fatalf("ledger row: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	db.Close()

	f.installSelectedCore() // the candidate
	f.up()                  // the room starts: its ledger check accepts 0049
	person = f.sender()

	check := func(stage string) {
		t.Helper()
		for query, want := range map[string][]string{
			"report":  {before[0].ID, before[2].ID}, // the removed file's name still finds its message
			"resume":  {before[1].ID},
			"gz":      {before[2].ID},
			"numbers": {before[0].ID},
		} {
			got := f.searchIDs(person, query)
			if !sameSet(got, want) {
				t.Fatalf("%s: search %q found %v, want %v", stage, query, got, want)
			}
		}
		if got := f.messageTexts(person); strings.Join(got, "|") != strings.Join(history, "|") {
			t.Fatalf("%s: history changed: %v", stage, got)
		}
	}
	check("after the hand step")
	// search_files for the pre-install message names the matched file.
	if files := f.searchFiles(person, "resume", before[1].ID); len(files) != 1 || files[0] != before[1].Attachments[0] {
		t.Fatalf("search_files for resume: %v, want %v", files, before[1].Attachments)
	}
	var count1 int64
	db = f.openDB("ro")
	_ = db.QueryRow(`SELECT count(*) FROM message_attachments`).Scan(&count1)
	db.Close()
	if count1 != count0 {
		t.Fatalf("attachments changed: %d -> %d", count0, count1)
	}

	// A file sent after the install is found by its name.
	fresh := f.postFiles(person, ch, agent, "after the install", "Launch plan v3.pdf")
	if got := f.searchIDs(person, "launch"); !sameSet(got, []string{fresh.ID}) {
		t.Fatalf("new file: search launch found %v, want %v", got, fresh.ID)
	}
	if got := f.searchIDs(person, "plan pdf"); !sameSet(got, []string{fresh.ID}) {
		t.Fatalf("new file: search 'plan pdf' found %v", got)
	}

	f.restart()
	person = f.sender()
	for query, want := range map[string][]string{"launch": {fresh.ID}, "report": {before[0].ID, before[2].ID}, "resume": {before[1].ID}} {
		if got := f.searchIDs(person, query); !sameSet(got, want) {
			t.Fatalf("after restart: search %q found %v, want %v", query, got, want)
		}
	}
}

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	seen := map[string]bool{}
	for _, x := range a {
		seen[x] = true
	}
	for _, x := range b {
		if !seen[x] {
			return false
		}
	}
	return true
}

// postFiles sends one message with each name as its own "file" part.
func (f *fixture) postFiles(handle, channel, to, text string, names ...string) sentMessage {
	f.t.Helper()
	payload := map[string]any{"channel_id": channel, "recipient_member_ids": []string{to}, "content": map[string]any{"format": "text/plain", "text": text}}
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	header := textproto.MIMEHeader{}
	header.Set("Content-Disposition", `form-data; name="message"`)
	header.Set("Content-Type", "application/json")
	part, _ := w.CreatePart(header)
	_ = json.NewEncoder(part).Encode(payload)
	for _, name := range names {
		fw, _ := w.CreateFormFile("file", name)
		_, _ = fw.Write([]byte("content of " + name))
	}
	_ = w.Close()
	if len(names) == 0 {
		body.Reset()
		_ = json.NewEncoder(&body).Encode(payload)
	}
	contentType := "application/json"
	if len(names) > 0 {
		contentType = w.FormDataContentType()
	}
	socket := f.socket()
	transport := f.transport(socket)
	defer transport.CloseIdleConnections()
	req, _ := http.NewRequest(http.MethodPost, "http://teamup.local/v1/messages", &body)
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Authorization", "TeamupSession "+handle)
	req.Header.Set("Idempotency-Key", fmt.Sprintf("as-m-%d", time.Now().UnixNano()))
	resp, err := (&http.Client{Transport: transport, Timeout: actionTimeout}).Do(req)
	if err != nil {
		f.t.Fatalf("send %q: %v", text, err)
	}
	defer resp.Body.Close()
	var out struct {
		Message struct {
			ID          string `json:"id"`
			Attachments []struct {
				ID string `json:"id"`
			} `json:"attachments"`
		} `json:"message"`
	}
	data, _ := io.ReadAll(resp.Body)
	_ = json.Unmarshal(data, &out)
	if resp.StatusCode != http.StatusCreated || out.Message.ID == "" {
		f.t.Fatalf("send %q: %d %s", text, resp.StatusCode, data)
	}
	m := sentMessage{ID: out.Message.ID}
	for _, a := range out.Message.Attachments {
		m.Attachments = append(m.Attachments, a.ID)
	}
	return m
}

func (f *fixture) searchDoc(handle, q string) []struct {
	ID          string `json:"id"`
	SearchFiles []struct {
		AttachmentID string `json:"attachment_id"`
	} `json:"search_files"`
} {
	f.t.Helper()
	r := f.do(http.MethodGet, "/v1/messages?q="+url.QueryEscape(q), handle, nil)
	if r.Status != http.StatusOK {
		f.t.Fatalf("search %q: %d %s", q, r.Status, r.Body)
	}
	var out struct {
		Messages []struct {
			ID          string `json:"id"`
			SearchFiles []struct {
				AttachmentID string `json:"attachment_id"`
			} `json:"search_files"`
		} `json:"messages"`
	}
	r.decode(f.t, &out)
	return out.Messages
}

func (f *fixture) searchIDs(handle, q string) []string {
	var ids []string
	for _, m := range f.searchDoc(handle, q) {
		ids = append(ids, m.ID)
	}
	return ids
}

func (f *fixture) searchFiles(handle, q, id string) []string {
	var out []string
	for _, m := range f.searchDoc(handle, q) {
		if m.ID == id {
			for _, file := range m.SearchFiles {
				out = append(out, file.AttachmentID)
			}
		}
	}
	return out
}

var _ = fmt.Sprint
