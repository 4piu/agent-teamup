package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/settings"
)

type testFile struct {
	name, contentType string
	data              []byte
}

// multipartSend builds a send body: the message part, then each file part.
func multipartSend(t *testing.T, message string, files ...testFile) (string, string) {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	header := textproto.MIMEHeader{}
	header.Set("Content-Disposition", `form-data; name="message"`)
	header.Set("Content-Type", "application/json")
	part, err := writer.CreatePart(header)
	if err != nil {
		t.Fatal(err)
	}
	part.Write([]byte(message))
	for _, file := range files {
		header := textproto.MIMEHeader{}
		// RFC 2231 carries any name exactly, control characters included.
		header.Set("Content-Disposition", `form-data; name="file"; filename*=UTF-8''`+url.PathEscape(file.name))
		if file.contentType != "" {
			header.Set("Content-Type", file.contentType)
		}
		part, err := writer.CreatePart(header)
		if err != nil {
			t.Fatal(err)
		}
		part.Write(file.data)
	}
	writer.Close()
	return body.String(), writer.FormDataContentType()
}

func sendFiles(f mailboxAPIFixture, handle, key, text string, files ...testFile) *httptest.ResponseRecorder {
	f.api.t.Helper()
	message := fmt.Sprintf(`{"channel_id":%q,"recipient_member_ids":[%q],"content":{"format":"text/plain","text":%q}}`, f.channelID, f.agentMember, text)
	body, contentType := multipartSend(f.api.t, message, files...)
	return f.api.request(http.MethodPost, "/v1/messages", body, handle, map[string]string{"Idempotency-Key": key, "Content-Type": contentType})
}

func attachmentDir(f mailboxAPIFixture) string {
	return filepath.Join(filepath.Dir(f.api.store.Path()), "attachments")
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	return names
}

// withSettings serves the same room through a repository reopened with
// other settings, as a restart after a config change would.
func withSettings(t *testing.T, f mailboxAPIFixture, change func(*settings.Settings)) mailboxAPIFixture {
	t.Helper()
	policy := settings.Defaults()
	change(&policy)
	repository, err := chat.New(context.Background(), f.api.store, f.api.sessions, chat.Config{Settings: &policy})
	if err != nil {
		t.Fatal(err)
	}
	server, err := New(Config{Repository: repository, AgentBootstrap: AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil })})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	server.Register(mux)
	api := *f.api
	api.handler, api.repo, api.server = mux, repository, server
	f.api = &api
	// A restart ends every session; the operator signs in again.
	f.operator, _ = bootstrapOperator(t, f.api, true)
	return f
}

var (
	pngBytes = []byte("\x89PNG\r\n\x1a\nnot really an image")
	logBytes = []byte("line one\nline two\n")
)

func TestMultipartSendStoresFilesAndReadsThemBack(t *testing.T) {
	f := newMailboxAPIFixture(t)
	r := sendFiles(f, f.operator, "attach-1", "see files",
		testFile{"screen shot.png", "image/png", pngBytes}, testFile{"server.log", "", logBytes})
	if r.Code != http.StatusCreated {
		t.Fatalf("send=%d %s", r.Code, r.Body.String())
	}
	assertContractSchema(t, "/components/schemas/MessageAdmissionResponse", r.Body.Bytes())
	var sent messageAdmissionDocument
	decodeResponse(t, r, &sent)
	got := sent.Message.Attachments
	if len(got) != 2 || got[0].FileName != "screen shot.png" || got[0].MediaType != "image/png" ||
		got[1].FileName != "server.log" || got[1].MediaType != "application/octet-stream" ||
		got[1].SizeBytes != int64(len(logBytes)) || got[0].Removed {
		t.Fatalf("attachments=%+v", got)
	}
	digest := sha256.Sum256(pngBytes)
	if got[0].SHA256 != hex.EncodeToString(digest[:]) {
		t.Fatalf("sha256=%s", got[0].SHA256)
	}
	if names := dirNames(t, attachmentDir(f)); len(names) != 2 || names[0] == names[1] {
		t.Fatalf("stored files=%v", names)
	}
	for _, tc := range []struct {
		index               int
		contentType, inline string
		data                []byte
	}{
		{0, "image/png", "inline; filename*=UTF-8''screen%20shot.png", pngBytes},
		{1, "text/plain; charset=utf-8", "inline; filename*=UTF-8''server.log", logBytes},
	} {
		read := f.api.request(http.MethodGet, "/v1/attachments/"+got[tc.index].ID, "", f.agentHandle, nil)
		if read.Code != http.StatusOK || !bytes.Equal(read.Body.Bytes(), tc.data) ||
			read.Header().Get("Content-Type") != tc.contentType || read.Header().Get("Content-Disposition") != tc.inline ||
			read.Header().Get("X-Content-Type-Options") != "nosniff" || read.Header().Get("ETag") != `"`+got[tc.index].SHA256+`"` {
			t.Fatalf("read %d=%d %v %q", tc.index, read.Code, read.Header(), read.Body.String())
		}
	}
	message := f.api.request(http.MethodGet, "/v1/messages/"+sent.Message.ID, "", f.agentHandle, nil)
	var stored messageDocument
	decodeResponse(t, message, &stored)
	if len(stored.Attachments) != 2 || stored.Attachments[1].ID != got[1].ID {
		t.Fatalf("stored=%+v", stored.Attachments)
	}
	// Anything not shown in the browser downloads, HTML and SVG included.
	r = sendFiles(f, f.operator, "attach-html", "", testFile{"page.html", "text/html", []byte("<script>1</script>")},
		testFile{"logo.svg", "image/svg+xml", []byte("<svg/>")})
	if r.Code != http.StatusCreated {
		t.Fatalf("send=%d %s", r.Code, r.Body.String())
	}
	decodeResponse(t, r, &sent)
	for _, item := range sent.Message.Attachments {
		read := f.api.request(http.MethodGet, "/v1/attachments/"+item.ID, "", f.operator, nil)
		if !strings.HasPrefix(read.Header().Get("Content-Disposition"), "attachment; ") || read.Header().Get("Content-Type") != item.MediaType {
			t.Fatalf("download %s: %v", item.FileName, read.Header())
		}
	}
}

func TestMultipartReplayComparesFilesAndStoresNothing(t *testing.T) {
	f := newMailboxAPIFixture(t)
	files := []testFile{{"a.png", "image/png", pngBytes}, {"b.log", "text/plain", logBytes}}
	first := sendFiles(f, f.operator, "replay-1", "x", files...)
	if first.Code != http.StatusCreated {
		t.Fatalf("send=%d %s", first.Code, first.Body.String())
	}
	var original messageAdmissionDocument
	decodeResponse(t, first, &original)
	before := dirNames(t, attachmentDir(f))
	// Lowering both limits never breaks an exact replay.
	lowered := withSettings(t, f, func(s *settings.Settings) { s.MaxAttachmentBytes, s.MaxMessageAttachments = 1, 1 })
	again := sendFiles(lowered, lowered.operator, "replay-1", "x", files...)
	var replayed messageAdmissionDocument
	decodeResponse(t, again, &replayed)
	if again.Code != http.StatusOK || !replayed.Replayed || replayed.Message.ID != original.Message.ID ||
		replayed.Message.Attachments[1].ID != original.Message.Attachments[1].ID {
		t.Fatalf("replay=%d %s", again.Code, again.Body.String())
	}
	for name, attempt := range map[string][]testFile{
		"changed bytes": {files[0], {"b.log", "text/plain", []byte("line one\nline 2!\n")}},
		"longer body":   {files[0], {"b.log", "text/plain", append(append([]byte{}, logBytes...), 'x')}},
		"renamed":       {files[0], {"c.log", "text/plain", logBytes}},
		"extra file":    {files[0], files[1], files[1]},
		"missing file":  {files[0]},
	} {
		r := sendFiles(lowered, lowered.operator, "replay-1", "x", attempt...)
		if r.Code != http.StatusConflict || !strings.Contains(r.Body.String(), "idempotency_conflict") {
			t.Fatalf("%s: %d %s", name, r.Code, r.Body.String())
		}
	}
	if after := dirNames(t, attachmentDir(f)); strings.Join(after, ",") != strings.Join(before, ",") {
		t.Fatalf("replays stored files: before=%v after=%v", before, after)
	}
}

func TestMultipartLimitsAndShapeLeaveNoFiles(t *testing.T) {
	f := newMailboxAPIFixture(t)
	small := withSettings(t, f, func(s *settings.Settings) { s.MaxAttachmentBytes, s.MaxMessageAttachments = 8, 2 })
	type refusal struct {
		Error struct {
			Code    string         `json:"code"`
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	for name, tc := range map[string]struct {
		files   []testFile
		setting string
		size    float64
	}{
		"too large": {[]testFile{{"a.txt", "", []byte("123456789")}}, "max_attachment_bytes", 9},
		"too many":  {[]testFile{{"a.txt", "", []byte("1")}, {"b.txt", "", []byte("2")}, {"c.txt", "", []byte("3")}}, "max_message_attachments", 3},
	} {
		r := sendFiles(small, small.operator, "limit-"+strings.ReplaceAll(name, " ", "-"), "x", tc.files...)
		var value refusal
		decodeResponse(t, r, &value)
		if r.Code != http.StatusBadRequest || value.Error.Details["setting"] != tc.setting || value.Error.Details["size"] != tc.size {
			t.Fatalf("%s: %d %s", name, r.Code, r.Body.String())
		}
	}
	// At the limits exactly, and with empty text: admitted.
	if r := sendFiles(small, small.operator, "limit-at", "", testFile{"a.txt", "", []byte("12345678")}, testFile{"b.txt", "", nil}); r.Code != http.StatusCreated {
		t.Fatalf("at limits=%d %s", r.Code, r.Body.String())
	}
	for name, file := range map[string]testFile{
		"slash in name":   {"dir/a.txt", "", []byte("x")},
		"control in name": {"a\x01.txt", "", []byte("x")},
		"bad media type":  {"a.txt", "text", []byte("x")},
	} {
		if r := sendFiles(small, small.operator, "shape-"+strings.ReplaceAll(name, " ", "-"), "x", file); r.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", name, r.Code, r.Body.String())
		}
	}
	if r := sendFiles(small, small.operator, "shape-no-files", "x"); r.Code != http.StatusBadRequest {
		t.Fatalf("no files: %d %s", r.Code, r.Body.String())
	}
	// A file part first, or a second message part, is refused.
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, _ := writer.CreateFormFile("file", "a.txt")
	part.Write([]byte("x"))
	writer.Close()
	if r := small.api.request(http.MethodPost, "/v1/messages", body.String(), small.operator, map[string]string{"Idempotency-Key": "shape-order", "Content-Type": writer.FormDataContentType()}); r.Code != http.StatusBadRequest {
		t.Fatalf("file first: %d %s", r.Code, r.Body.String())
	}
	// Empty text without a file stays invalid.
	empty := fmt.Sprintf(`{"channel_id":%q,"recipient_member_ids":[%q],"content":{"format":"text/plain","text":""}}`, f.channelID, f.agentMember)
	if r := small.api.request(http.MethodPost, "/v1/messages", empty, small.operator, map[string]string{"Idempotency-Key": "shape-empty"}); r.Code != http.StatusBadRequest {
		t.Fatalf("empty json: %d %s", r.Code, r.Body.String())
	}
	for _, name := range dirNames(t, attachmentDir(f)) {
		if strings.HasPrefix(name, ".incoming-") {
			t.Fatalf("refused sends left %s", name)
		}
	}
	if names := dirNames(t, attachmentDir(f)); len(names) != 2 {
		t.Fatalf("only the admitted send's files remain: %v", names)
	}
}

func TestAttachmentListRemoveAndRead(t *testing.T) {
	f := newMailboxAPIFixture(t)
	for index, size := range []int{5, 30, 30, 10} {
		r := sendFiles(f, f.operator, fmt.Sprintf("list-%d", index), "x", testFile{fmt.Sprintf("f%d.txt", index), "", bytes.Repeat([]byte("x"), size)})
		if r.Code != http.StatusCreated {
			t.Fatalf("send=%d %s", r.Code, r.Body.String())
		}
	}
	type page struct {
		Attachments []attachmentEntryDocument `json:"attachments"`
		NextCursor  *string                   `json:"next_cursor"`
		TotalBytes  string                    `json:"total_bytes"`
		TotalCount  int64                     `json:"total_count"`
	}
	list := func(query string) (int, page) {
		r := f.api.request(http.MethodGet, "/v1/attachments?"+query, "", f.operator, nil)
		var value page
		if r.Code == http.StatusOK {
			decodeResponse(t, r, &value)
		}
		return r.Code, value
	}
	var sizes []int64
	var cursor string
	for {
		query := "order=size&limit=1"
		if cursor != "" {
			query += "&cursor=" + cursor
		}
		code, value := list(query)
		if code != http.StatusOK || value.TotalBytes != "75" || value.TotalCount != 4 || len(value.Attachments) != 1 {
			t.Fatalf("page=%d %+v", code, value)
		}
		sizes = append(sizes, value.Attachments[0].SizeBytes)
		if value.NextCursor == nil {
			break
		}
		cursor = *value.NextCursor
	}
	if fmt.Sprint(sizes) != "[30 30 10 5]" {
		t.Fatalf("size order=%v", sizes)
	}
	if code, _ := list("order=newest&cursor=" + cursor); code != http.StatusBadRequest {
		t.Fatalf("cursor reused across orders: %d", code)
	}
	_, newest := list("order=newest&channel_id=" + f.channelID)
	if len(newest.Attachments) != 4 || newest.Attachments[0].FileName != "f3.txt" {
		t.Fatalf("newest=%+v", newest)
	}
	if r := f.api.request(http.MethodGet, "/v1/attachments?order=size", "", f.agentHandle, nil); r.Code != http.StatusForbidden {
		t.Fatalf("agent list=%d", r.Code)
	}
	target := newest.Attachments[0]
	if r := f.api.request(http.MethodDelete, "/v1/attachments/"+target.ID, "", f.agentHandle, nil); r.Code != http.StatusForbidden {
		t.Fatalf("agent remove=%d %s", r.Code, r.Body.String())
	}
	for range 2 { // removal is final and repeatable
		r := f.api.request(http.MethodDelete, "/v1/attachments/"+target.ID, "", f.operator, nil)
		var removed struct {
			Attachment attachmentEntryDocument `json:"attachment"`
		}
		decodeResponse(t, r, &removed)
		if r.Code != http.StatusOK || !removed.Attachment.Removed || removed.Attachment.MessageID != target.MessageID {
			t.Fatalf("remove=%d %s", r.Code, r.Body.String())
		}
	}
	if _, err := os.Stat(filepath.Join(attachmentDir(f), target.ID)); !os.IsNotExist(err) {
		t.Fatalf("removed file still present: %v", err)
	}
	if r := f.api.request(http.MethodGet, "/v1/attachments/"+target.ID, "", f.operator, nil); r.Code != http.StatusGone || !strings.Contains(r.Body.String(), "attachment_removed") {
		t.Fatalf("read removed=%d %s", r.Code, r.Body.String())
	}
	message := f.api.request(http.MethodGet, "/v1/messages/"+target.MessageID, "", f.operator, nil)
	var stored messageDocument
	decodeResponse(t, message, &stored)
	if len(stored.Attachments) != 1 || !stored.Attachments[0].Removed {
		t.Fatalf("message after removal=%+v", stored.Attachments)
	}
	if _, after := list("order=size"); after.TotalCount != 3 || after.TotalBytes != "65" {
		t.Fatalf("totals after removal=%+v", after)
	}
	// A current row without its file reads as missing, not as removed.
	missing := newest.Attachments[1]
	os.Remove(filepath.Join(attachmentDir(f), missing.ID))
	if r := f.api.request(http.MethodGet, "/v1/attachments/"+missing.ID, "", f.operator, nil); r.Code != http.StatusNotFound || !strings.Contains(r.Body.String(), "attachment_file_missing") {
		t.Fatalf("read missing=%d %s", r.Code, r.Body.String())
	}
	_ = session.RoleOperator
	_ = json.Valid
}

// A browser's FormData sends the JSON message Blob with filename="blob"; the
// message part's filename means nothing. A part with any
// Content-Transfer-Encoding is refused, never decoded.
func TestMultipartMessagePartFilenameAndTransferEncoding(t *testing.T) {
	f := newMailboxAPIFixture(t)
	message := fmt.Sprintf(`{"channel_id":%q,"recipient_member_ids":[%q],"content":{"format":"text/plain","text":"x"}}`, f.channelID, f.agentMember)
	build := func(fileHeader textproto.MIMEHeader) (string, string) {
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		header := textproto.MIMEHeader{}
		header.Set("Content-Disposition", `form-data; name="message"; filename="blob"`)
		header.Set("Content-Type", "application/json")
		part, _ := writer.CreatePart(header)
		part.Write([]byte(message))
		part, _ = writer.CreatePart(fileHeader)
		part.Write([]byte("a=3Db"))
		writer.Close()
		return body.String(), writer.FormDataContentType()
	}
	plain := textproto.MIMEHeader{}
	plain.Set("Content-Disposition", `form-data; name="file"; filename="a.txt"`)
	body, contentType := build(plain)
	if r := f.api.request(http.MethodPost, "/v1/messages", body, f.operator, map[string]string{"Idempotency-Key": "blob-name", "Content-Type": contentType}); r.Code != http.StatusCreated {
		t.Fatalf("blob-named message part: %d %s", r.Code, r.Body.String())
	}
	encoded := textproto.MIMEHeader{}
	encoded.Set("Content-Disposition", `form-data; name="file"; filename="a.txt"`)
	encoded.Set("Content-Transfer-Encoding", "quoted-printable")
	body, contentType = build(encoded)
	if r := f.api.request(http.MethodPost, "/v1/messages", body, f.operator, map[string]string{"Idempotency-Key": "qp-file", "Content-Type": contentType}); r.Code != http.StatusBadRequest || !strings.Contains(r.Body.String(), "Content-Transfer-Encoding") {
		t.Fatalf("quoted-printable part: %d %s", r.Code, r.Body.String())
	}
}

func TestAttachmentPDFResponseAndRange(t *testing.T) {
	f := newMailboxAPIFixture(t)
	data := []byte("%PDF-1.7\npreview test\n")
	files := []testFile{
		{"report.PDF", "application/octet-stream", data},
		{"report.bin", "Application/PDF; version=1.7", data},
		{"report.html", "text/html", []byte("<p>report</p>")},
		{"report.pdf", "image/png", pngBytes},
		{"report.log", "application/pdf", data},
	}
	response := sendFiles(f, f.operator, "preview-files", "", files...)
	if response.Code != http.StatusCreated {
		t.Fatalf("send = %d %s", response.Code, response.Body)
	}
	var sent messageAdmissionDocument
	decodeResponse(t, response, &sent)
	if len(sent.Message.Attachments) != len(files) {
		t.Fatalf("sent %d attachments, want %d", len(sent.Message.Attachments), len(files))
	}
	for index, want := range []struct{ mediaType, disposition string }{
		{"application/pdf", "inline"},
		{"application/pdf", "inline"},
		{"text/html", "attachment"},
		{"image/png", "inline"},
		{"text/plain; charset=utf-8", "inline"},
	} {
		file := files[index]
		t.Run(file.name, func(t *testing.T) {
			path := "/v1/attachments/" + sent.Message.Attachments[index].ID
			read := f.api.request(http.MethodGet, path, "", f.operator, nil)
			disposition := want.disposition + "; filename*=UTF-8''" + file.name
			if read.Code != http.StatusOK || read.Header().Get("Content-Type") != want.mediaType ||
				read.Header().Get("Content-Disposition") != disposition || !bytes.Equal(read.Body.Bytes(), file.data) {
				t.Fatalf("read = %d %v %q", read.Code, read.Header(), read.Body)
			}
		})
	}
	t.Run("range", func(t *testing.T) {
		path := "/v1/attachments/" + sent.Message.Attachments[0].ID
		read := f.api.request(http.MethodGet, path, "", f.operator, map[string]string{"Range": "bytes=0-7"})
		if read.Code != http.StatusPartialContent || read.Header().Get("Content-Type") != "application/pdf" ||
			read.Header().Get("Content-Range") != fmt.Sprintf("bytes 0-7/%d", len(data)) ||
			!bytes.Equal(read.Body.Bytes(), data[:8]) {
			t.Fatalf("range = %d %v %q", read.Code, read.Header(), read.Body)
		}
	})
}
