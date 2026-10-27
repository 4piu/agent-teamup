//go:build acceptance

package p3storage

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
	socket := f.socketQuiet()
	if socket == "" {
		return sentMessage{}, fmt.Errorf("post: no running room")
	}
	payload := map[string]any{"channel_id": channel, "recipient_member_ids": []string{to}, "content": map[string]any{"format": "text/plain", "text": text}}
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
	req.Header.Set("Idempotency-Key", fmt.Sprintf("p3-m-%d", time.Now().UnixNano()))
	resp, err := (&http.Client{Transport: transport, Timeout: actionTimeout}).Do(req)
	if err != nil {
		return sentMessage{}, fmt.Errorf("send %q: %w", text, err)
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
	}
	_ = json.Unmarshal(data, &out)
	if resp.StatusCode != http.StatusCreated || out.Message.ID == "" {
		return sentMessage{}, fmt.Errorf("send %q: %d %s", text, resp.StatusCode, data)
	}
	m := sentMessage{ID: out.Message.ID}
	for _, a := range out.Message.Attachments {
		m.Attachments = append(m.Attachments, a.ID)
	}
	return m, nil
}

// messageTexts lists the stored message texts oldest first.
func (f *fixture) messageTexts(handle string) []string {
	f.t.Helper()
	var out struct {
		Messages []struct {
			Content struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"messages"`
	}
	r := f.do(http.MethodGet, "/v1/messages?limit=500", handle, nil)
	r.decode(f.t, &out)
	var texts []string
	for _, m := range out.Messages {
		texts = append(texts, m.Content.Text)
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

var sha64 = regexp.MustCompile(`^[0-9a-f]{64}$`)

// checkManifest verifies the backup manifest. The file name and entry layout
// are NOT pinned by the contract (blocker M1): it reads manifest.json at the
// backup root, requires a consistency section, and treats every object with a
// relative path and a 64-hex sha256 as a file entry.
func checkManifest(t *testing.T, dir string) (entries int, missing []string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatalf("backup has no manifest.json (manifest name is blocker M1): %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("manifest.json is not a JSON object: %v", err)
	}
	if _, ok := doc["consistency"]; !ok {
		t.Fatalf("manifest has no consistency section: %s", data)
	}
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			rel, _ := x["path"].(string)
			sum, _ := x["sha256"].(string)
			if rel != "" && (sha64.MatchString(sum) || x["missing"] == true || x["status"] == "missing") {
				if x["missing"] == true || x["status"] == "missing" {
					missing = append(missing, rel)
				} else {
					got, err := fileSHA(filepath.Join(dir, filepath.FromSlash(rel)))
					if err != nil || got != sum {
						t.Fatalf("manifest entry %s: file sha256 %s (%v), manifest %s", rel, got, err, sum)
					}
				}
				entries++
			}
			for _, child := range x {
				walk(child)
			}
		case []any:
			for _, child := range x {
				walk(child)
			}
		}
	}
	walk(doc)
	if entries == 0 {
		t.Fatalf("manifest lists no file entries with path and sha256 (layout is blocker M1): %s", data)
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
