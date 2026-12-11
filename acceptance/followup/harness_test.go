//go:build acceptance

// Package followup exercises follow-up behavior against the exact core build.
// The harness starts core directly, outside the entry installer.
package followup

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/4piu/agent-teamup/testenv"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/coreinstall"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

const actionTimeout = 10 * time.Second

var binary string

func TestMain(m *testing.M) {
	testenv.ScrubHostHarness()
	binary = os.Getenv("FU_BINARY")
	if !filepath.IsAbs(binary) {
		fmt.Fprintln(os.Stderr, "FU_BINARY must name the absolute exact teamup-core build under test")
		os.Exit(2)
	}
	if info, err := os.Stat(binary); err != nil || !info.Mode().IsRegular() {
		fmt.Fprintf(os.Stderr, "FU_BINARY is not a regular file: %v\n", err)
		os.Exit(2)
	}
	os.Exit(m.Run())
}

func scratchParent() string {
	if root := os.Getenv("FU_SCRATCH"); root != "" {
		return root
	}
	return "/home/foo/Documents/Project/teamup-work/scratch/followup-tests"
}

type fixture struct {
	t             *testing.T
	root, project string
	env           []string
	sockOnce      sync.Once
	sockCache     string
}

func newFixture(t *testing.T) *fixture {
	return newFixtureAt(t, "project")
}

func newFixtureAt(t *testing.T, relativeProject string) *fixture {
	return newFixtureAtMode(t, relativeProject, 0o700)
}

// newFixtureAtMode creates the case folder and the project folder at folderMode
// (0775 is the shared-folder setup people use).
func newFixtureAtMode(t *testing.T, relativeProject string, folderMode os.FileMode) *fixture {
	t.Helper()
	if err := os.MkdirAll(scratchParent(), 0o700); err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp(scratchParent(), "case-")
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, root: root, project: filepath.Join(root, relativeProject)}
	if err := os.Chmod(root, folderMode); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{f.project, filepath.Join(root, "home"), filepath.Join(root, "run")} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(f.project, folderMode); err != nil {
		t.Fatal(err)
	}
	// Managed launch credentials belong to the fixture's own children. In
	// particular, a missing-variable case must not inherit its worker's value.
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "TEAMUP_MANAGED_") {
			f.env = append(f.env, entry)
		}
	}
	f.env = append(f.env,
		"HOME="+filepath.Join(root, "home"),
		"XDG_CONFIG_HOME="+filepath.Join(root, "config"),
		"XDG_DATA_HOME="+filepath.Join(root, "data"),
		"XDG_STATE_HOME="+filepath.Join(root, "state"),
		"XDG_RUNTIME_DIR="+filepath.Join(root, "run"),
		"TMPDIR="+root,
		"TEAMUP_ENABLE_TEST_COMMANDS=1",
	)
	t.Cleanup(func() {
		_, _, _ = f.run("stop", "--force")
		if !t.Failed() && os.Getenv("FU_KEEP") == "" {
			_ = os.RemoveAll(root)
		} else {
			t.Logf("retained room scratch evidence: %s", root)
		}
	})
	f.must("init", f.project)
	f.installSelectedCore()
	return f
}

func (f *fixture) teamup() string { return filepath.Join(f.project, ".teamup") }

// selectedCore finds the installed core wherever the layout under test puts
// it, so a layout move is reported by the folder layout case and not by every case's setup.
func (f *fixture) selectedCore() string {
	for _, rel := range []string{"programs/core/teamup-core", "bin/teamup-core"} {
		path := filepath.Join(f.teamup(), filepath.FromSlash(rel))
		if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() {
			return path
		}
	}
	return ""
}

// installSelectedCore uses the core installer directly, not the shipping entry
// manager, and verifies the selected bytes against the authorized artifact.
func (f *fixture) installSelectedCore() {
	f.t.Helper()
	digest, err := toolchain.SHA256File(binary)
	if err != nil {
		f.t.Fatal(err)
	}
	expected := os.Getenv("FU_EXPECTED_SHA256")
	if expected == "" {
		f.t.Fatal("FU_EXPECTED_SHA256 must pin the authorized artifact")
	}
	if digest != expected {
		f.t.Fatalf("FU_BINARY SHA-256 %s, expected authorized artifact %s", digest, expected)
	}
	sourceIdentity, err := toolchain.ProbeCore(binary)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := coreinstall.Install(coreinstall.Options{
		ProjectRoot: f.project, BinaryPath: binary, ExpectedSHA256: expected,
		SourceKind: "local", CallerDir: f.project,
	}); err != nil {
		f.t.Fatalf("select exact core: %v", err)
	}
	selected := f.selectedCore()
	if selected == "" {
		f.t.Fatal("fixture precondition: the installer left no core under programs/core or bin")
	}
	if err := toolchain.VerifyCore(f.project, selected); err != nil {
		f.t.Fatalf("verify selected core and toolchain record: %v", err)
	}
	selectedDigest, err := toolchain.SHA256File(selected)
	if err != nil {
		f.t.Fatal(err)
	}
	selectedIdentity, err := toolchain.ProbeCore(selected)
	if err != nil {
		f.t.Fatal(err)
	}
	if selectedDigest != digest || selectedIdentity != sourceIdentity {
		f.t.Fatalf("selected core changed identity: source sha=%s identity=%+v; selected sha=%s identity=%+v", digest, sourceIdentity, selectedDigest, selectedIdentity)
	}
	f.t.Logf("fixture precondition: selected core=%s sha256=%s version=%s commit=%s", selected, selectedDigest, selectedIdentity.Version, selectedIdentity.Commit)
}

func (f *fixture) executable() string {
	if path := f.selectedCore(); path != "" {
		return path
	}
	return binary
}

func (f *fixture) run(args ...string) (stdout, stderr string, code int) {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), actionTimeout)
	defer cancel()
	executable := f.executable()
	cmd := exec.CommandContext(ctx, executable, args...)
	cmd.Dir, cmd.Env = f.project, f.env
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		f.t.Fatalf("Room action exceeded %s: %s %s", actionTimeout, executable, strings.Join(args, " "))
	}
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		code = exit.ExitCode()
	case err != nil:
		f.t.Fatalf("run %s %v: %v", executable, args, err)
	}
	return out.String(), errOut.String(), code
}

func (f *fixture) must(args ...string) string {
	f.t.Helper()
	out, errOut, code := f.run(args...)
	if code != 0 {
		f.t.Fatalf("%s %v exited %d\nstdout:\n%s\nstderr:\n%s", f.executable(), args, code, out, errOut)
	}
	return out + errOut
}

func (f *fixture) up()   { f.t.Helper(); f.must("start") }
func (f *fixture) down() { f.t.Helper(); f.must("stop") }

// --- HTTP over the room's unix socket ---------------------------------------

var requestCounter uint64

type apiResult struct {
	Status int
	Body   []byte
}

func (r apiResult) text() string { return string(r.Body) }

func (r apiResult) decode(t *testing.T, target any) {
	t.Helper()
	if err := json.Unmarshal(r.Body, target); err != nil {
		t.Fatalf("decode %d response: %v\n%s", r.Status, err, r.Body)
	}
}

// errorCode is the error.code of a refusal body, "" for any other body.
func (r apiResult) errorCode() string {
	var e struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(r.Body, &e)
	return e.Error.Code
}

// errorMessage is error.message of a refusal body, "" for any other body.
func (r apiResult) errorMessage() string {
	var e struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(r.Body, &e)
	return e.Error.Message
}

func (f *fixture) socket() string {
	out, _, code := f.run("status", "--json")
	if code != 0 {
		return ""
	}
	var status struct {
		SocketPath string `json:"socket_path"`
	}
	if json.Unmarshal([]byte(out), &status) != nil || status.SocketPath == "" {
		return ""
	}
	conn, err := net.DialTimeout("unix", status.SocketPath, time.Second)
	if err != nil {
		return ""
	}
	_ = conn.Close()
	return status.SocketPath
}

func (f *fixture) transport(socket string) *http.Transport {
	return &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
}

func (f *fixture) do(method, path, handle string, body any) apiResult {
	f.t.Helper()
	socket := f.socket()
	if socket == "" {
		f.t.Fatalf("%s %s: no running room", method, path)
	}
	transport := f.transport(socket)
	defer transport.CloseIdleConnections()
	var data []byte
	if body != nil {
		var err error
		if data, err = json.Marshal(body); err != nil {
			f.t.Fatal(err)
		}
	}
	req, err := http.NewRequest(method, "http://teamup.local"+path, bytes.NewReader(data))
	if err != nil {
		f.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if handle != "" {
		req.Header.Set("Authorization", "TeamupSession "+handle)
	}
	if method != http.MethodGet {
		req.Header.Set("Idempotency-Key", fmt.Sprintf("fu-%d-%d", time.Now().UnixNano(), atomic.AddUint64(&requestCounter, 1)))
	}
	response, err := (&http.Client{Transport: transport, Timeout: actionTimeout}).Do(req)
	if err != nil {
		f.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	out, err := io.ReadAll(response.Body)
	if err != nil {
		f.t.Fatal(err)
	}
	return apiResult{Status: response.StatusCode, Body: out}
}

func (f *fixture) operator() string {
	f.t.Helper()
	result := f.do(http.MethodPost, "/v1/sessions/operator", "", protocolField(map[string]any{"attach_human": false}))
	var session struct {
		Handle string `json:"session_handle"`
	}
	result.decode(f.t, &session)
	if result.Status != http.StatusOK && result.Status != http.StatusCreated || session.Handle == "" {
		f.t.Fatalf("operator bootstrap: %d %s", result.Status, result.Body)
	}
	return session.Handle
}

type memberView struct {
	ID          string  `json:"id"`
	Kind        string  `json:"kind"`
	Name        string  `json:"display_name"`
	Presence    string  `json:"presence"`
	LastOnline  *string `json:"last_online_at"`
	Revision    int     `json:"revision"`
	Membership  string  `json:"membership"`
	HumanStatus *struct {
		State string `json:"state"`
	} `json:"human_status"`
}

func (f *fixture) members(handle string) []memberView {
	f.t.Helper()
	var out struct {
		Members []memberView `json:"members"`
	}
	r := f.do(http.MethodGet, "/v1/members", handle, nil)
	r.decode(f.t, &out)
	return out.Members
}

func (f *fixture) channelID(handle string) string {
	f.t.Helper()
	var out struct {
		Channels []struct {
			ID string `json:"id"`
		} `json:"channels"`
	}
	f.do(http.MethodGet, "/v1/channels", handle, nil).decode(f.t, &out)
	if len(out.Channels) == 0 {
		f.t.Fatal("room has no channel")
	}
	return out.Channels[0].ID
}

// sendCLI sends as the operator through the CLI; a raw operator API session
// may not send.
func (f *fixture) sendCLI(channel, to, text string) (string, int) {
	f.t.Helper()
	out, errOut, code := f.run("send", "--channel", channel, "--to", to, "--text", text, "--priority", "normal", "--json")
	return out + errOut, code
}

// --- scripted agent connection ----------------------------------------------

// protocolField adds connector_protocol, the JSON integer 1 in this release
//. FU_CONNECTOR_PROTOCOL=none sends no field, which the baseline
// build needs because it rejects unknown fields.
func protocolField(body map[string]any) map[string]any {
	if os.Getenv("FU_CONNECTOR_PROTOCOL") != "none" {
		body["connector_protocol"] = 1
	}
	return body
}

func agentBody(subject, name string) map[string]any {
	return map[string]any{
		"adapter_id": "fu-scripted", "adapter_version": "1",
		"subject_namespace": "fixture", "subject_value": subject, "display_name": name,
	}
}

type connection struct {
	Result       apiResult
	Handle       string
	ConnectionID string
}

// enroll joins the scripted agent (enrollment only) and returns the member id.
func (f *fixture) enroll(subject, name string) string {
	f.t.Helper()
	body := protocolField(agentBody(subject, name))
	body["idempotency_key"] = "fu-join-" + subject
	r := f.do(http.MethodPost, "/v1/sessions/agent:join", "", body)
	var joined struct {
		Outcome string      `json:"outcome"`
		Member  *memberView `json:"member"`
	}
	r.decode(f.t, &joined)
	if r.Status != http.StatusOK || joined.Outcome != "enrolled" || joined.Member == nil {
		f.t.Fatalf("fixture precondition: join %s: %d %s", subject, r.Status, r.Body)
	}
	return joined.Member.ID
}

// connect is one bootstrap attempt for an enrolled scripted agent.
func (f *fixture) connect(subject, name string, extra map[string]any) connection {
	f.t.Helper()
	body := protocolField(agentBody(subject, name))
	for k, v := range extra {
		body[k] = v
	}
	r := f.do(http.MethodPost, "/v1/sessions/agent", "", body)
	var parsed struct {
		Handle       string `json:"session_handle"`
		ConnectionID string `json:"connection_id"`
		Session      struct {
			ConnectionID string `json:"connection_id"`
		} `json:"session"`
	}
	_ = json.Unmarshal(r.Body, &parsed)
	c := connection{Result: r, Handle: parsed.Handle, ConnectionID: parsed.ConnectionID}
	if c.ConnectionID == "" {
		c.ConnectionID = parsed.Session.ConnectionID
	}
	return c
}

// --- stream ledger -----------------------------------------------------------

type frame struct {
	Event, Data, ID string
	At              time.Time
}

// ledger records every frame of one /v1/events stream and when it ended.
type ledger struct {
	mu     sync.Mutex
	frames []frame
	status int
	cancel context.CancelFunc
	done   chan struct{}
	endAt  time.Time
}

func (f *fixture) openLedger(handle string, after int64) *ledger {
	f.t.Helper()
	return f.openLedgerAt(f.socket(), handle, after, true)
}

// openLedgerAt opens /v1/events on an explicit socket (for example a fault
// proxy). after < 0 sends no after_sequence at all.
func (f *fixture) openLedgerAt(socket, handle string, after int64, cleanup bool) *ledger {
	f.t.Helper()
	if socket == "" {
		f.t.Fatal("ledger: no running room")
	}
	ctx, cancel := context.WithCancel(context.Background())
	l := &ledger{cancel: cancel, done: make(chan struct{})}
	transport := f.transport(socket)
	url := "http://teamup.local/v1/events"
	if after >= 0 {
		url += fmt.Sprintf("?after_sequence=%d", after)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		cancel()
		f.t.Fatal(err)
	}
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Authorization", "TeamupSession "+handle)
	response, err := (&http.Client{Transport: transport}).Do(req)
	if err != nil {
		cancel()
		f.t.Fatalf("open /v1/events: %v", err)
	}
	l.status = response.StatusCode
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(response.Body)
		cancel()
		f.t.Fatalf("open /v1/events: %d %s", response.StatusCode, body)
	}
	go func() {
		defer close(l.done)
		defer response.Body.Close()
		defer transport.CloseIdleConnections()
		scanner := bufio.NewScanner(response.Body)
		scanner.Buffer(make([]byte, 64<<10), 4<<20)
		var event, id string
		var data []string
		for scanner.Scan() {
			line := scanner.Text()
			switch {
			case line == "":
				if event != "" || len(data) > 0 {
					l.mu.Lock()
					l.frames = append(l.frames, frame{Event: event, Data: strings.Join(data, "\n"), ID: id, At: time.Now()})
					l.mu.Unlock()
				}
				event, id, data = "", "", nil
			case strings.HasPrefix(line, "id:"):
				id = strings.TrimSpace(strings.TrimPrefix(line, "id:"))
			case strings.HasPrefix(line, "event:"):
				event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			case strings.HasPrefix(line, "data:"):
				data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
			}
		}
		l.mu.Lock()
		l.endAt = time.Now()
		l.mu.Unlock()
	}()
	if cleanup {
		f.t.Cleanup(func() { cancel(); <-l.done })
	}
	return l
}

// stop closes the client side of the stream.
func (l *ledger) stop() { l.cancel(); <-l.done }

func (l *ledger) count(event string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, fr := range l.frames {
		if fr.Event == event {
			n++
		}
	}
	return n
}

// text is every received frame, for evidence and substring oracles.
func (l *ledger) text() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var b strings.Builder
	for _, fr := range l.frames {
		fmt.Fprintf(&b, "%s event=%s data=%s\n", fr.At.Format("15:04:05.000"), fr.Event, fr.Data)
	}
	return b.String()
}

// ended reports whether the server closed the stream.
func (l *ledger) ended() (time.Time, bool) {
	select {
	case <-l.done:
		l.mu.Lock()
		defer l.mu.Unlock()
		return l.endAt, true
	default:
		return time.Time{}, false
	}
}

func (f *fixture) waitFor(limit time.Duration, ok func() bool, what string) {
	f.t.Helper()
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	f.t.Fatalf("timed out after %s waiting for %s", limit, what)
}

// --- files -------------------------------------------------------------------

func sha256File(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// topLevel lists the names directly under dir, sorted, with a / on folders.
func topLevel(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() {
			name += "/"
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
