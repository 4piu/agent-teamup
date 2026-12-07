//go:build acceptance

package p2config

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectorprotocol"
)

// This file is the host-side half of the room-configuration fixture: an operator HTTP client
// over the room's unix socket, and a frame ledger that reads the room's
// /v1/events stream the way a scripted idle consumer would. No model, native
// app, credential or live room is involved.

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

// socket returns the running room's socket, or "" when no room is running.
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

func (f *fixture) serverUp() bool { return f.socket() != "" }

func (f *fixture) up() { f.t.Helper(); f.must("start") }

// restart stops the room and starts it again from the files on disk.
func (f *fixture) restart() {
	f.t.Helper()
	f.must("stop")
	if f.serverUp() {
		f.t.Fatal("room still running after stop")
	}
	f.up()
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
	return f.doAtSocket(socket, method, path, handle, body)
}

func (f *fixture) doAtSocket(socket, method, path, handle string, body any) apiResult {
	f.t.Helper()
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
		req.Header.Set("Idempotency-Key", fmt.Sprintf("config-%d-%d", time.Now().UnixNano(), atomic.AddUint64(&requestCounter, 1)))
	}
	client := &http.Client{Transport: transport, Timeout: actionTimeout}
	response, err := client.Do(req)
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
	result := f.do(http.MethodPost, "/v1/sessions/operator", "", map[string]any{
		"attach_human":       false,
		"connector_protocol": connectorprotocol.Current(),
	})
	var session struct {
		Handle string `json:"session_handle"`
	}
	result.decode(f.t, &session)
	if result.Status != http.StatusOK && result.Status != http.StatusCreated || session.Handle == "" {
		f.t.Fatalf("operator bootstrap: %d %s", result.Status, result.Body)
	}
	return session.Handle
}

type configEntry struct {
	Key                string `json:"key"`
	Saved, Running     any
	Default            any  `json:"default"`
	StartOnly          bool `json:"start_only"`
	AppliesAtNextStart bool `json:"applies_at_next_start"`
}

type configDocument struct {
	Revision  string                     `json:"revision"`
	Entries   []configEntry              `json:"entries"`
	Problems  []string                   `json:"problems"`
	Templates json.RawMessage            `json:"templates"`
	Plugins   map[string]json.RawMessage `json:"plugins"`
}

func (d configDocument) entry(t *testing.T, key string) configEntry {
	t.Helper()
	for _, e := range d.Entries {
		if e.Key == key {
			return e
		}
	}
	t.Fatalf("configuration has no entry %q", key)
	return configEntry{}
}

func (f *fixture) doc(handle string) configDocument {
	f.t.Helper()
	r := f.do(http.MethodGet, "/v1/config", handle, nil)
	if r.Status != http.StatusOK {
		f.t.Fatalf("GET /v1/config: %d %s", r.Status, r.Body)
	}
	var d configDocument
	r.decode(f.t, &d)
	return d
}

func (f *fixture) put(handle, section, revision string, values map[string]any) apiResult {
	f.t.Helper()
	return f.do(http.MethodPut, "/v1/config/"+section, handle, map[string]any{"expected_revision": revision, "values": values})
}

func (f *fixture) reloadRoute(handle string) (outcome string, lines, problems []string) {
	f.t.Helper()
	r := f.do(http.MethodPost, "/v1/config:reload", handle, nil)
	var body struct {
		Outcome  string   `json:"outcome"`
		Lines    []string `json:"lines"`
		Problems []string `json:"problems"`
	}
	r.decode(f.t, &body)
	if r.Status != http.StatusOK {
		f.t.Fatalf("POST /v1/config:reload: %d %s", r.Status, r.Body)
	}
	return body.Outcome, body.Lines, body.Problems
}

// --- files -----------------------------------------------------------------

// resetConfig leaves only a settings.json so the predecessor
// config.json and the instruction init wrote are removed first.
func (f *fixture) resetConfig(settings string) {
	f.t.Helper()
	_ = os.Remove(filepath.Join(f.project, ".teamup", "config.json"))
	if err := os.RemoveAll(f.configDir()); err != nil {
		f.t.Fatal(err)
	}
	if err := os.MkdirAll(f.configDir(), 0o700); err != nil {
		f.t.Fatal(err)
	}
	f.writeConfig("settings.json", settings)
}

func (f *fixture) configPath(rel string) string {
	return filepath.Join(f.configDir(), filepath.FromSlash(rel))
}

func (f *fixture) writeConfig(rel, content string) {
	f.t.Helper()
	path := f.configPath(rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) readConfig(rel string) string {
	f.t.Helper()
	data, err := os.ReadFile(f.configPath(rel))
	if err != nil {
		f.t.Fatal(err)
	}
	return string(data)
}

func (f *fixture) configExists(rel string) bool {
	_, err := os.Lstat(f.configPath(rel))
	return err == nil
}

func (f *fixture) mode(rel string) os.FileMode {
	f.t.Helper()
	info, err := os.Stat(f.configPath(rel))
	if err != nil {
		f.t.Fatal(err)
	}
	return info.Mode().Perm()
}

// snapshot returns every file under the configuration folder keyed by
// relative path, with its mode, for byte-identity checks.
func (f *fixture) snapshot() map[string]string {
	f.t.Helper()
	out := map[string]string{}
	_ = filepath.Walk(f.configDir(), func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		data, _ := os.ReadFile(path)
		rel, _ := filepath.Rel(f.configDir(), path)
		out[filepath.ToSlash(rel)] = info.Mode().Perm().String() + ":" + string(data)
		return nil
	})
	return out
}

func sameSnapshot(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func notRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("permission-based case cannot be exercised as root")
	}
}

// --- frame ledger ----------------------------------------------------------

type frame struct {
	Event, Data string
	At          time.Time
}

// ledger records every frame of one /v1/events stream. It is the scripted
// consumer's received-frame count: config.changed durable events, and any
// mailbox.wake frame. That frame type is no longer sent. The count stays as the
// check that config events never bring back a frame that starts a turn.
type ledger struct {
	mu     sync.Mutex
	frames []frame
	cancel context.CancelFunc
	done   chan struct{}
}

func (f *fixture) openLedger(handle string) *ledger {
	f.t.Helper()
	socket := f.socket()
	if socket == "" {
		f.t.Fatal("ledger: no running room")
	}
	ctx, cancel := context.WithCancel(context.Background())
	l := &ledger{cancel: cancel, done: make(chan struct{})}
	transport := f.transport(socket)
	var snap struct {
		Through int64 `json:"through_sequence"`
	}
	f.do(http.MethodGet, "/v1/snapshot", handle, nil).decode(f.t, &snap)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://teamup.local/v1/events?after_sequence=%d", snap.Through), nil)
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
		var event string
		var data []string
		for scanner.Scan() {
			line := scanner.Text()
			switch {
			case line == "":
				if event != "" || len(data) > 0 {
					l.mu.Lock()
					l.frames = append(l.frames, frame{Event: event, Data: strings.Join(data, "\n"), At: time.Now()})
					l.mu.Unlock()
				}
				event, data = "", nil
			case strings.HasPrefix(line, "event:"):
				event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			case strings.HasPrefix(line, "data:"):
				data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
			}
		}
	}()
	f.t.Cleanup(func() { cancel(); <-l.done })
	// The first frame is live.snapshot; wait for it so a mark is meaningful.
	f.waitFor(5*time.Second, func() bool { return l.count("live.snapshot") > 0 }, "live.snapshot on /v1/events")
	return l
}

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

// configChanged counts durable config.changed frames.
func (l *ledger) configChanged() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, fr := range l.frames {
		if fr.Event == "durable.event" && strings.Contains(fr.Data, `"config.changed"`) {
			n++
		}
	}
	return n
}

// turnStarts counts frames that started a model turn without mail. The count must stay zero.
func (l *ledger) turnStarts() int { return l.count("mailbox.wake") }

func (l *ledger) lastConfigChanged() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := len(l.frames) - 1; i >= 0; i-- {
		if l.frames[i].Event == "durable.event" && strings.Contains(l.frames[i].Data, `"config.changed"`) {
			return l.frames[i].Data
		}
	}
	return ""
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
	f.t.Fatalf("%s: not observed within %s", what, limit)
}

// expectChanges waits for exactly want new config.changed frames since base,
// then holds for hold to prove no extra frame and no turn start follows.
func (f *fixture) expectChanges(l *ledger, base, want int, hold time.Duration) {
	f.t.Helper()
	if want > 0 {
		f.waitFor(actionTimeout, func() bool { return l.configChanged() >= base+want }, "config.changed frame")
	}
	time.Sleep(hold)
	if got := l.configChanged() - base; got != want {
		f.t.Fatalf("scripted consumer received %d config.changed frames, want %d", got, want)
	}
	if n := l.turnStarts(); n != 0 {
		f.t.Fatalf("a frame that starts a model turn arrived: %d mailbox.wake frames", n)
	}
}

// noTurnWindow is the contract's 20 s wait for a frame that starts a turn.
const noTurnWindow = 20 * time.Second

func killByPID(t *testing.T, pid int) {
	t.Helper()
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
}
