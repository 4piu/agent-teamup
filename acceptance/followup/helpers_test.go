//go:build acceptance

package followup

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/textproto"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

func (f *fixture) repoRoot() string {
	out, err := exec.Command("git", "-C", ".", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		f.t.Fatalf("locate repository root: %v", err)
	}
	return strings.TrimSpace(string(out))
}

// goBuildTagged is goBuild with a build tag.
func (f *fixture) goBuildTagged(dir, output, target, tag string) {
	f.t.Helper()
	cmd := exec.Command("go", "build", "-tags", tag, "-o", output, target)
	cmd.Dir = filepath.Join(f.repoRoot(), dir)
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOPROXY=off", "GOSUMDB=off", "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		f.t.Fatalf("build %s/%s: %v\n%s", dir, target, err, out)
	}
}

// goBuild builds target (relative to dir, a directory inside the repository).
func (f *fixture) goBuild(dir, output, target string) {
	f.t.Helper()
	cmd := exec.Command("go", "build", "-o", output, target)
	cmd.Dir = filepath.Join(f.repoRoot(), dir)
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOPROXY=off", "GOSUMDB=off", "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		f.t.Fatalf("build %s/%s: %v\n%s", dir, target, err, out)
	}
}

// sender is the operator session that may send (attach_human).
func (f *fixture) sender() string {
	f.t.Helper()
	r := f.do(http.MethodPost, "/v1/sessions/operator", "", protocolField(map[string]any{"attach_human": true}))
	var s struct {
		Handle string `json:"session_handle"`
	}
	r.decode(f.t, &s)
	if s.Handle == "" {
		f.t.Fatalf("operator (human) bootstrap: %d %s", r.Status, r.Body)
	}
	return s.Handle
}

type sentMessage struct {
	ID          string
	Attachments []string
}

// post sends one message as handle, with an optional attached file.
func (f *fixture) post(handle, channel, to, text string, file []byte) sentMessage {
	f.t.Helper()
	m, err := f.postErr(handle, channel, to, text, file)
	if err != nil {
		f.t.Fatal(err)
	}
	return m
}

// postErr is post without touching the test, so goroutines may use it.
func (f *fixture) postErr(handle, channel, to, text string, file []byte) (sentMessage, error) {
	return f.postPriority(handle, channel, to, text, file, "")
}

// postPriority is postErr with an explicit priority ("" keeps the default).
func (f *fixture) postPriority(handle, channel, to, text string, file []byte, priority string) (sentMessage, error) {
	m, status, _, body, err := f.postAttempt(handle, channel, to, text, file, priority)
	if err != nil {
		return sentMessage{}, err
	}
	if status != http.StatusCreated || m.ID == "" {
		return sentMessage{}, fmt.Errorf("send %q: %d %s", text, status, body)
	}
	return m, nil
}

// postAttempt makes exactly one send request and reports its HTTP status, the
// room's retry_after_ms when it refused with rate_limited, and the raw body.
func (f *fixture) postAttempt(handle, channel, to, text string, file []byte, priority string) (m sentMessage, status int, retryAfter time.Duration, raw string, err error) {
	socket := f.socketQuiet()
	if socket == "" {
		return m, 0, 0, "", fmt.Errorf("post: no running room")
	}
	payload := map[string]any{"channel_id": channel, "recipient_member_ids": []string{to}, "content": map[string]any{"format": "text/plain", "text": text}}
	if priority != "" {
		payload["priority"] = priority
	}
	var body bytes.Buffer
	contentType := "application/json"
	if file == nil {
		_ = json.NewEncoder(&body).Encode(payload)
	} else {
		w := multipart.NewWriter(&body)
		header := textproto.MIMEHeader{}
		header.Set("Content-Disposition", `form-data; name="message"`)
		header.Set("Content-Type", "application/json")
		part, _ := w.CreatePart(header)
		_ = json.NewEncoder(part).Encode(payload)
		fw, _ := w.CreateFormFile("file", "p3.bin")
		_, _ = fw.Write(file)
		_ = w.Close()
		contentType = w.FormDataContentType()
	}
	transport := f.transport(socket)
	defer transport.CloseIdleConnections()
	req, _ := http.NewRequest(http.MethodPost, "http://teamup.local/v1/messages", &body)
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Authorization", "TeamupSession "+handle)
	req.Header.Set("Idempotency-Key", fmt.Sprintf("fu-m-%d", time.Now().UnixNano()))
	resp, err := (&http.Client{Transport: transport, Timeout: actionTimeout}).Do(req)
	if err != nil {
		return m, 0, 0, "", fmt.Errorf("send %q: %w", text, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	var out struct {
		Message struct {
			ID          string `json:"id"`
			Attachments []struct {
				ID string `json:"id"`
			} `json:"attachments"`
		} `json:"message"`
		Error struct {
			Details struct {
				RetryAfterMS int `json:"retry_after_ms"`
			} `json:"details"`
		} `json:"error"`
	}
	_ = json.Unmarshal(data, &out)
	m = sentMessage{ID: out.Message.ID}
	for _, a := range out.Message.Attachments {
		m.Attachments = append(m.Attachments, a.ID)
	}
	return m, resp.StatusCode, time.Duration(out.Error.Details.RetryAfterMS) * time.Millisecond, string(data), nil
}

type listedMessage struct {
	ID   string
	Seq  int64
	Text string
}

// listMessages reads the whole message history with an accepted page size
// (1-100) and pages forward by after_sequence (route facts, exact product
// ec7c0a0e: GET /v1/messages?limit=N&after_sequence=S, answer
// {"messages":[...],"has_more":bool}, each message carrying accepted_sequence;
// forward paging uses the last accepted_sequence). It follows has_more to the
// end and fails the test on any non-200 answer, parse error, missing has_more,
// page larger than the page size, a page that does not move forward, or a
// has_more page that is not full, or a message ID that appears twice. It returns
// the messages, the raw text of every page, and the number of NON-EMPTY pages.
func (f *fixture) listMessages(handle string, pageSize int) ([]listedMessage, string, int) {
	f.t.Helper()
	var all []listedMessage
	var raw strings.Builder
	cursor := int64(0)
	seenIDs := map[string]bool{}
	nonEmpty := 0
	for page := 1; page <= 500; page++ {
		path := fmt.Sprintf("/v1/messages?limit=%d&after_sequence=%d", pageSize, cursor)
		r := f.do(http.MethodGet, path, handle, nil)
		fmt.Fprintf(&raw, "GET %s\nHTTP %d, %d bytes\n\n%s\n\n", path, r.Status, len(r.Body), r.Body)
		if r.Status != http.StatusOK {
			f.t.Fatalf("message list page %d (%s): HTTP %d %s", page, path, r.Status, r.Body)
		}
		var out struct {
			Messages []struct {
				ID      string `json:"id"`
				Seq     int64  `json:"accepted_sequence"`
				Content struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"messages"`
			HasMore *bool `json:"has_more"`
		}
		if err := json.Unmarshal(r.Body, &out); err != nil {
			f.t.Fatalf("message list page %d does not decode: %v\n%s", page, err, r.Body)
		}
		if out.HasMore == nil {
			f.t.Fatalf("message list page %d has no has_more field:\n%s", page, r.Body)
		}
		if len(out.Messages) > pageSize {
			f.t.Fatalf("message list page %d holds %d messages, more than the page size %d", page, len(out.Messages), pageSize)
		}
		if len(out.Messages) > 0 {
			nonEmpty++
		}
		for _, m := range out.Messages {
			if seenIDs[m.ID] {
				f.t.Fatalf("message list page %d repeats message %s", page, m.ID)
			}
			seenIDs[m.ID] = true
			if m.ID == "" || m.Seq <= cursor {
				f.t.Fatalf("message list page %d does not move forward: id %q sequence %d after cursor %d", page, m.ID, m.Seq, cursor)
			}
			cursor = m.Seq
			all = append(all, listedMessage{ID: m.ID, Seq: m.Seq, Text: m.Content.Text})
		}
		if !*out.HasMore {
			return all, raw.String(), nonEmpty
		}
		if len(out.Messages) != pageSize {
			f.t.Fatalf("message list page %d says has_more but holds %d of %d messages", page, len(out.Messages), pageSize)
		}
	}
	f.t.Fatal("message list did not end within 500 pages")
	return nil, "", 0
}

// messageTexts lists the stored message texts oldest first.
func (f *fixture) messageTexts(handle string) []string {
	f.t.Helper()
	list, _, _ := f.listMessages(handle, 100)
	var texts []string
	for _, m := range list {
		texts = append(texts, m.Text)
	}
	return texts
}

// through is the room's current sequence W.
func (f *fixture) through(handle string) int64 {
	f.t.Helper()
	var s struct {
		Through int64 `json:"through_sequence"`
	}
	f.do(http.MethodGet, "/v1/snapshot", handle, nil).decode(f.t, &s)
	return s.Through
}

func (f *fixture) setConnectionTimeout(handle string, ms int) {
	f.t.Helper()
	var doc struct {
		Revision string `json:"revision"`
	}
	f.do(http.MethodGet, "/v1/config", handle, nil).decode(f.t, &doc)
	r := f.do(http.MethodPut, "/v1/config/settings", handle, map[string]any{"expected_revision": doc.Revision, "values": map[string]any{"connection_timeout_ms": ms}})
	if r.Status != http.StatusOK {
		f.t.Fatalf("set connection_timeout_ms %d: %d %s", ms, r.Status, r.Body)
	}
}

func (f *fixture) member(handle, id string) memberView {
	f.t.Helper()
	for _, m := range f.members(handle) {
		if m.ID == id {
			return m
		}
	}
	f.t.Fatalf("member %s not listed", id)
	return memberView{}
}

// connectOrFatal enrolls and connects a scripted agent.
func (f *fixture) connectOrFatal(subject, name string) (memberID string, c connection) {
	f.t.Helper()
	memberID = f.enroll(subject, name)
	c = f.connect(subject, name, nil)
	if c.Handle == "" {
		f.t.Fatalf("fixture precondition: %s could not connect: %d %s", name, c.Result.Status, c.Result.Body)
	}
	return memberID, c
}

// --- fault proxy ------------------------------------------------------------

// proxy is a byte pump between a client socket and the room socket. blackhole
// silently drops traffic in both directions, like a network that went away.
type proxy struct {
	path     string
	ln       net.Listener
	upstream string
	mu       sync.Mutex
	hole     bool
	conns    []net.Conn
}

func (f *fixture) newProxy(name string) *proxy {
	f.t.Helper()
	up := f.socket()
	if up == "" {
		f.t.Fatal("proxy: no running room")
	}
	path := filepath.Join(f.root, name+".sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		f.t.Fatal(err)
	}
	p := &proxy{path: path, ln: ln, upstream: up}
	go p.serve()
	f.t.Cleanup(func() { p.close() })
	return p
}

func (p *proxy) serve() {
	for {
		c, err := p.ln.Accept()
		if err != nil {
			return
		}
		u, err := net.Dial("unix", p.upstream)
		if err != nil {
			_ = c.Close()
			continue
		}
		p.mu.Lock()
		p.conns = append(p.conns, c, u)
		p.mu.Unlock()
		go p.pump(c, u)
		go p.pump(u, c)
	}
}

func (p *proxy) pump(from, to net.Conn) {
	buf := make([]byte, 32<<10)
	for {
		n, err := from.Read(buf)
		if n > 0 {
			p.mu.Lock()
			drop := p.hole
			p.mu.Unlock()
			if !drop {
				if _, werr := to.Write(buf[:n]); werr != nil {
					return
				}
			}
		}
		if err != nil {
			return
		}
	}
}

func (p *proxy) blackhole(on bool) { p.mu.Lock(); p.hole = on; p.mu.Unlock() }

func (p *proxy) close() {
	_ = p.ln.Close()
	p.mu.Lock()
	for _, c := range p.conns {
		_ = c.Close()
	}
	p.mu.Unlock()
}

// --- backup helpers -----------------------------------------------------------

var backedUp = regexp.MustCompile(`Backed up to (\S+?)\.(?:\s|$)`)

// backup runs `teamup backup` and returns its output, exit code and printed path.
func (f *fixture) backup(args ...string) (out string, code int, path string) {
	f.t.Helper()
	o, e, c := f.run(append([]string{"backup"}, args...)...)
	out = o + e
	if m := backedUp.FindStringSubmatch(out); m != nil {
		path = strings.TrimSuffix(m[1], ",")
	}
	return out, c, path
}

func fileSHA(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

type manifestFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
	Status string `json:"status"`
}

type manifestDoc struct {
	FormatVersion int            `json:"format_version"`
	CreatedAt     string         `json:"created_at"`
	ProjectID     string         `json:"project_id"`
	Consistency   string         `json:"consistency"`
	Files         []manifestFile `json:"files"`
}

// checkManifest verifies manifest.json at the top of a backup folder against
// contract A10 M1 and returns the number of entries and the paths marked
// missing. Every ok entry must exist with the stated SHA-256 and size; every
// missing entry must be absent.
func checkManifest(t *testing.T, dir, projectID string) (entries int, missing []string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatalf("backup has no manifest.json: %v", err)
	}
	var doc manifestDoc
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("manifest.json does not decode: %v\n%s", err, data)
	}
	if doc.FormatVersion != 1 || doc.ProjectID != projectID || doc.Consistency == "" || len(doc.Files) == 0 {
		t.Fatalf("manifest header wrong (want format_version 1, project_id %s, a consistency text, files): %.400s", projectID, data)
	}
	if _, err := time.Parse(time.RFC3339, doc.CreatedAt); err != nil {
		t.Fatalf("manifest created_at %q is not RFC 3339: %v", doc.CreatedAt, err)
	}
	for _, e := range doc.Files {
		path := filepath.Join(dir, filepath.FromSlash(e.Path))
		switch e.Status {
		case "ok":
			sum, err := fileSHA(path)
			info, serr := os.Stat(path)
			if err != nil || serr != nil || sum != e.SHA256 || info.Size() != e.Bytes {
				t.Fatalf("manifest entry %s: file sha256 %s (%v) size %v, manifest %s / %d", e.Path, sum, err, info, e.SHA256, e.Bytes)
			}
		case "missing":
			if _, err := os.Lstat(path); err == nil {
				t.Fatalf("manifest marks %s missing but the file is in the backup", e.Path)
			}
			missing = append(missing, e.Path)
		default:
			t.Fatalf("manifest entry %s has status %q, want ok or missing", e.Path, e.Status)
		}
		entries++
	}
	return entries, missing
}

// restoreInto copies a backup folder over a fresh project's .teamup, the
// manual restore of contract D2. The manifest is the backup's own and is not
// copied into the project.
func restoreInto(t *testing.T, backupDir, teamup string) {
	t.Helper()
	err := filepath.Walk(backupDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(backupDir, path)
		if rel == "." || rel == "manifest.json" {
			return nil
		}
		dst := filepath.Join(teamup, rel)
		if info.IsDir() {
			return os.MkdirAll(dst, 0o700)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return err
		}
		return os.WriteFile(dst, data, 0o600)
	})
	if err != nil {
		t.Fatalf("restore copy: %v", err)
	}
}

var backupFolderName = regexp.MustCompile(`^\d{8}T\d{6}\.\d{3}Z$`)

// env2 reads one variable of the fixture's isolated environment.
func (f *fixture) env2(key string) string {
	for i := len(f.env) - 1; i >= 0; i-- {
		if strings.HasPrefix(f.env[i], key+"=") {
			return strings.TrimPrefix(f.env[i], key+"=")
		}
	}
	return ""
}

// doQuiet is a GET that never touches the test, for watcher goroutines.
func (f *fixture) doQuiet(method, path, handle string) []byte {
	socket := f.socketQuiet()
	if socket == "" {
		return nil
	}
	transport := f.transport(socket)
	defer transport.CloseIdleConnections()
	req, _ := http.NewRequest(method, "http://teamup.local"+path, nil)
	req.Header.Set("Authorization", "TeamupSession "+handle)
	resp, err := (&http.Client{Transport: transport, Timeout: actionTimeout}).Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return data
}

// socketQuiet is socket without f.run's fatal paths; it uses the status file
// the first lookup found.
func (f *fixture) socketQuiet() string {
	f.sockOnce.Do(func() { f.sockCache = f.socket() })
	return f.sockCache
}

func notRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("permission-based case cannot be exercised as root")
	}
}

// restart stops the room and starts it again from the files on disk.
func (f *fixture) restart() {
	f.t.Helper()
	f.down()
	f.sockOnce = sync.Once{}
	f.up()
}

func (l *ledger) frameCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.frames)
}

// execIn runs a command in the project with the isolated environment.
func execIn(f *fixture, name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Dir, cmd.Env = f.project, f.env
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%v\n%s", err, out)
	}
	return nil
}

func sha256Bytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// dump writes every frame the stream received, with arrival time, event name,
// SSE id and the first 600 bytes of data, then how the stream ended.
func (l *ledger) dump(path string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var b strings.Builder
	for i, fr := range l.frames {
		fmt.Fprintf(&b, "%03d %s event=%s id=%s data=%s\n", i, fr.At.Format("15:04:05.000000"), fr.Event, fr.ID, fr.Data)
	}
	if l.endAt.IsZero() {
		fmt.Fprintf(&b, "stream still open at dump; HTTP status %d; %d frames\n", l.status, len(l.frames))
	} else {
		fmt.Fprintf(&b, "stream ended by the server at %s; HTTP status %d; %d frames\n", l.endAt.Format("15:04:05.000000"), l.status, len(l.frames))
	}
	_ = os.WriteFile(path, []byte(b.String()), 0o600)
}

// sendLog records every send attempt of the background senders, one line per
// attempt, and counts attempts by outcome so a manifest can state them exactly.
type sendLog struct {
	mu                         sync.Mutex
	lines                      []string
	attempts, created, limited int
	other                      []string
	createdAt                  []time.Time
}

func (s *sendLog) add(sender int, text string, attempt int, at time.Time, status int, id string, retry time.Duration, raw string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.attempts++
	stamp := at.Format("15:04:05.000000")
	switch {
	case err != nil:
		s.other = append(s.other, err.Error())
		s.lines = append(s.lines, fmt.Sprintf("%s sender=%d msg=%s attempt=%d TRANSPORT-ERROR %v", stamp, sender, text, attempt, err))
	case status == http.StatusCreated:
		s.created++
		s.createdAt = append(s.createdAt, at)
		s.lines = append(s.lines, fmt.Sprintf("%s sender=%d msg=%s attempt=%d status=201 id=%s", stamp, sender, text, attempt, id))
	case status == http.StatusTooManyRequests:
		s.limited++
		s.lines = append(s.lines, fmt.Sprintf("%s sender=%d msg=%s attempt=%d status=429 retry_after_ms=%d", stamp, sender, text, attempt, retry/time.Millisecond))
	default:
		s.other = append(s.other, fmt.Sprintf("%d %s", status, raw))
		s.lines = append(s.lines, fmt.Sprintf("%s sender=%d msg=%s attempt=%d status=%d body=%s", stamp, sender, text, attempt, status, raw))
	}
}

// createdIn counts successful sends whose request began in [from, to].
func (s *sendLog) createdIn(from, to time.Time) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, at := range s.createdAt {
		if !at.Before(from) && !at.After(to) {
			n++
		}
	}
	return n
}

func (s *sendLog) dump(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	summary := fmt.Sprintf("# attempts=%d created=%d rate_limited=%d other=%d\n", s.attempts, s.created, s.limited, len(s.other))
	_ = os.WriteFile(path, []byte(summary+strings.Join(s.lines, "\n")+"\n"), 0o600)
}
