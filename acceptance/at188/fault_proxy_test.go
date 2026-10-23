//go:build acceptance && linux

package at188

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Public fault topology, with no product hook or mocked server:
// shipping connector -> isolated abstract endpoint -> pathname Unix relay ->
// real server's ordinary abstract endpoint. Pathname Unix sockets are shared
// through the bind mount; abstract endpoints are isolated by network namespace.
// Runtime descriptors, health identity and peer UID verification stay enabled.
type wireObservation struct{ Path, Handle, Revision string }
type responseGate struct {
	served   chan wireObservation
	servedAt time.Time
	release  chan struct{}
	once     sync.Once
}

func (g *responseGate) open() { g.once.Do(func() { close(g.release) }) }

type faultProxy struct {
	mu         sync.Mutex
	mode       string
	gate       *responseGate
	handles    map[string]string
	events     chan wireObservation
	badHandles map[string]bool
	badCommits []wireObservation
	trace      *os.File
}

func (p *faultProxy) record(v any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	b, _ := json.Marshal(v)
	_, _ = p.trace.Write(append(b, '\n'))
}
func (p *faultProxy) corrupt(mode string) { p.mu.Lock(); p.mode = mode; p.mu.Unlock() }
func (p *faultProxy) holdNextInbox() *responseGate {
	p.mu.Lock()
	defer p.mu.Unlock()
	g := &responseGate{served: make(chan wireObservation, 1), release: make(chan struct{})}
	p.gate = g
	return g
}
func (p *faultProxy) modify(response *http.Response) error {
	req := response.Request
	handle := strings.TrimPrefix(req.Header.Get("Authorization"), "TeamupSession ")
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil
	}
	path := req.URL.Path
	if path == "/v1/sessions/agent" {
		raw, e := io.ReadAll(response.Body)
		if e != nil {
			return e
		}
		_ = response.Body.Close()
		var body map[string]any
		if e = json.Unmarshal(raw, &body); e != nil {
			return e
		}
		session, _ := body["session_handle"].(string)
		revision := ""
		if s, ok := body["settings"].(map[string]any); ok {
			revision, _ = s["revision"].(string)
		}
		p.mu.Lock()
		mode := p.mode
		p.handles[session] = revision
		if mode != "" {
			p.badHandles[session] = true
		}
		p.mu.Unlock()
		p.record(map[string]any{"kind": "real_bootstrap_served", "session": session, "revision": revision, "fault": mode})
		switch mode {
		case "missing":
			delete(body, "settings")
		case "malformed":
			body["settings"] = map[string]any{"revision": 123, "values": []any{}}
		case "range":
			s, ok := body["settings"].(map[string]any)
			if !ok {
				return fmt.Errorf("fixture: real server omitted settings before range injection")
			}
			values, ok := s["values"].(map[string]any)
			if !ok {
				return fmt.Errorf("fixture: real server returned malformed settings")
			}
			values["max_tool_result_bytes"] = float64(1)
			ints := map[string]int64{}
			for k, v := range values {
				number, ok := v.(float64)
				if !ok {
					return fmt.Errorf("fixture: nonnumeric real setting %s", k)
				}
				ints[k] = int64(number)
			}
			s["revision"] = digest(ints)
		case "hash":
			s, ok := body["settings"].(map[string]any)
			if !ok {
				return fmt.Errorf("fixture: real server omitted settings before hash injection")
			}
			s["revision"] = strings.Repeat("0", 64)
		}
		if mode != "" {
			raw, e = json.Marshal(body)
			if e != nil {
				return e
			}
		}
		response.Body = io.NopCloser(bytes.NewReader(raw))
		response.ContentLength = int64(len(raw))
		response.Header.Set("Content-Length", fmt.Sprint(len(raw)))
		return nil
	}
	p.mu.Lock()
	revision := p.handles[handle]
	var gate *responseGate
	if strings.HasSuffix(path, "/inbox") && p.gate != nil {
		gate = p.gate
		p.gate = nil
	}
	p.mu.Unlock()
	if path == "/v1/events" {
		observation := wireObservation{path, handle, revision}
		p.mu.Lock()
		if p.badHandles[handle] {
			p.badCommits = append(p.badCommits, observation)
		}
		p.mu.Unlock()
		p.record(map[string]any{"kind": "committed_session_events_request", "observation": observation})
		select {
		case p.events <- observation:
		default:
		}
	}
	if gate != nil {
		// Fully receive and close the successful upstream body before announcing
		// the gate. A later server restart cannot turn this into a failed read.
		raw, e := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if e != nil {
			return e
		}
		observation := wireObservation{path, handle, revision}
		p.record(map[string]any{"kind": "successful_response_held", "observation": observation, "bytes": len(raw)})
		gate.servedAt = time.Now()
		gate.served <- observation
		select {
		case <-gate.release:
		case <-req.Context().Done():
			return fmt.Errorf("fixture: held response expired before release: %w", req.Context().Err())
		}
		p.record(map[string]any{"kind": "successful_response_released", "observation": observation})
		response.Body = io.NopCloser(bytes.NewReader(raw))
		response.ContentLength = int64(len(raw))
		response.Header.Set("Content-Length", fmt.Sprint(len(raw)))
	}
	return nil
}

func (r *room) faultProxy() *faultProxy {
	t := r.t
	t.Helper()
	r.retainEvidence = true
	_, endpoint := r.status()
	path := filepath.Join(r.root, "relay.sock")
	listener, e := net.Listen("unix", path)
	if e != nil {
		t.Fatal(e)
	}
	trace, e := os.OpenFile(filepath.Join(r.root, "wire.ndjson"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		t.Fatal(e)
	}
	p := &faultProxy{handles: map[string]string{}, badHandles: map[string]bool{}, events: make(chan wireObservation, 128), trace: trace}
	transport := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", endpoint)
	}}
	target, _ := url.Parse("http://teamup.local")
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = transport
	proxy.ModifyResponse = p.modify
	proxy.FlushInterval = -1
	server := &http.Server{Handler: proxy, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close(); _ = listener.Close(); transport.CloseIdleConnections(); _ = trace.Close() })

	// The test binary is the proxy executable, copied into the owned bind root.
	// No repository or product code is built/edited at fixture runtime.
	self, e := os.Executable()
	if e != nil {
		t.Fatal(e)
	}
	data, e := os.ReadFile(self)
	if e != nil {
		t.Fatal(e)
	}
	child := filepath.Join(r.root, "proxy-child")
	writeFixture(t, child, data, 0700)
	ready := filepath.Join(r.root, "proxy.ready")
	args := []string{"--die-with-parent", "--unshare-net", "--unshare-user", "--unshare-ipc", "--uid", fmt.Sprint(os.Geteuid()), "--gid", fmt.Sprint(os.Getegid()), "--tmpfs", "/", "--ro-bind", "/usr", "/usr", "--symlink", "usr/lib", "/lib", "--symlink", "usr/lib64", "/lib64", "--symlink", "usr/bin", "/bin", "--symlink", "usr/bin", "/sbin", "--ro-bind", "/etc", "/etc", "--proc", "/proc", "--dev", "/dev", "--bind", r.root, r.root, "--chdir", r.path, child, "-test.run=^TestAT188ProxyChild$", "-test.v"}
	cmd := exec.Command("bwrap", args...)
	cmd.Env = append(append([]string{}, r.env...), "AT188_PROXY_CHILD=1", "AT188_PROXY_ENDPOINT="+endpoint, "AT188_PROXY_RELAY="+path, "AT188_PROXY_READY="+ready)
	log, e := os.Create(filepath.Join(r.root, "proxy-child.stderr"))
	if e != nil {
		t.Fatal(e)
	}
	cmd.Stdout = log
	cmd.Stderr = log
	if e = cmd.Start(); e != nil {
		t.Fatal(e)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	pid := 0
	t.Cleanup(func() {
		if pid > 1 {
			if executable, e := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid)); e == nil && executable == child {
				process, e := os.FindProcess(pid)
				if e == nil {
					_ = process.Kill()
				}
			}
		}
		_ = cmd.Process.Kill()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("owned proxy child did not exit")
		}
		_ = log.Close()
	})
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if b, e := os.ReadFile(ready); e == nil {
			_, _ = fmt.Sscan(string(b), &pid)
			break
		}
		select {
		case e := <-done:
			done <- e
			b, _ := os.ReadFile(log.Name())
			t.Fatalf("FIXTURE: namespace proxy exited: %v %s", e, b)
		default:
		}
		time.Sleep(25 * time.Millisecond)
	}
	if pid <= 1 {
		t.Fatal("FIXTURE: namespace proxy never published its PID")
	}
	r.connectorPrefix = []string{"nsenter", "--preserve-credentials", "--user", "--net", "--ipc", "--mount", "-t", fmt.Sprint(pid), "--", "sh", "-c", `cd "$1" && shift && exec "$@"`, "sh", r.path}
	return p
}

// This subprocess test is entered only by the owned bubblewrap launcher.
func TestAT188ProxyChild(t *testing.T) {
	if os.Getenv("AT188_PROXY_CHILD") != "1" {
		return
	}
	endpoint := os.Getenv("AT188_PROXY_ENDPOINT")
	relay := os.Getenv("AT188_PROXY_RELAY")
	listener, e := net.Listen("unix", endpoint)
	if e != nil {
		t.Fatal(e)
	}
	defer listener.Close()
	transport := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", relay)
	}}
	target, _ := url.Parse("http://teamup.local")
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = transport
	proxy.FlushInterval = -1
	if e = os.WriteFile(os.Getenv("AT188_PROXY_READY"), []byte(fmt.Sprint(os.Getpid())), 0600); e != nil {
		t.Fatal(e)
	}
	if e = http.Serve(listener, proxy); e != nil {
		t.Fatal(e)
	}
}

// Necessary bounded infrastructure preflight if a slot is later granted:
// real core + shipping connector through both relay hops, no feature assertion.
func TestFaultProxyTopologyPreflight(t *testing.T) {
	r := newRoom(t)
	p := r.faultProxy()
	h := r.join("18800010-0000-4000-8000-000000000010", true)
	h.inbox()
	select {
	case event := <-p.events:
		if event.Handle == "" {
			t.Fatal("FIXTURE: namespace relay omitted real session identity")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("FIXTURE: no real connector live-events traffic traversed proxy")
	}
}

func (p *faultProxy) waitCommittedRevision(t *testing.T, revision string) {
	t.Helper()
	timer := time.NewTimer(8 * time.Second)
	defer timer.Stop()
	for {
		select {
		case event := <-p.events:
			if event.Handle != "" && event.Revision == revision {
				return
			}
		case <-timer.C:
			t.Fatalf("FIXTURE: did not observe successful live-events request using newly bootstrapped revision %s", revision)
		}
	}
}
func rawClaude(h *host, name string, args map[string]any) (string, bool) {
	h.t.Helper()
	copy := map[string]any{"session_id": h.id}
	for k, v := range args {
		copy[k] = v
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	result, e := h.session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: copy})
	if e != nil {
		return e.Error(), true
	}
	if result == nil {
		return "missing MCP result", true
	}
	var parts []string
	for _, part := range result.Content {
		if part, ok := part.(*mcp.TextContent); ok {
			parts = append(parts, part.Text)
		}
	}
	return strings.Join(parts, "\n"), result.IsError
}

func TestServedOldResponseKeepsItsImmutableSettingsAfterNewCommit(t *testing.T) {
	r := newRoom(t)
	p := r.faultProxy()
	h := r.join("18800008-0000-4000-8000-000000000008", true)
	for i := 0; i < 30; i++ {
		r.send(h.member, fmt.Sprintf("AT188_HELD_%02d_%s", i, strings.Repeat("h", 700)), "low")
		time.Sleep(time.Second)
	}
	before := h.inbox()
	if len(before) <= 8192 {
		t.Fatalf("FIXTURE: old page did not exceed new budget: %d", len(before))
	}
	initial := r.inspect()
	gate := p.holdNextInbox()
	defer gate.open()
	type result struct {
		text   string
		failed bool
	}
	done := make(chan result, 1)
	go func() {
		text, failed := rawClaude(h, "inbox", map[string]any{"limit": 100, "after_sequence": 0})
		done <- result{text, failed}
	}()
	select {
	case served := <-gate.served:
		if served.Revision != initial.Effective.Revision {
			t.Fatalf("FIXTURE: held response was not served by generation N: %+v", served)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("FIXTURE: old real-server response was not fully served and held")
	}
	r.set(map[string]any{"max_tool_result_bytes": 8192})
	pending := r.inspect()
	if pending.Saved.Revision == nil {
		t.Fatal("FIXTURE: saved revision absent")
	}
	r.restart()
	// A successful new-session live-events request is emitted by the shipping
	// connector only after its bootstrap/snapshot commit; bootstrap arrival alone
	// is deliberately insufficient. The private trace records both session IDs.
	p.waitCommittedRevision(t, *pending.Saved.Revision)
	if time.Since(gate.servedAt) >= 8*time.Second {
		t.Fatal("FIXTURE: held body approached the existing 10s request deadline; safe timeout is not immutable-generation proof")
	}
	gate.open()
	select {
	case old := <-done:
		if old.failed {
			if strings.TrimSpace(old.text) == "" || strings.Contains(old.text, "AT188_HELD_") {
				t.Fatalf("old generation failed without a clean visible failure: %s", old.text)
			}
			t.Logf("old served generation failed safely after replacement: %s", old.text)
		} else if len(old.text) <= 8192 {
			t.Fatalf("OLD_RESPONSE_USED_LATEST_SETTINGS: generation N's served page was rendered with N+1's smaller budget (%d bytes)", len(old.text))
		}
	case <-time.After(10 * time.Second):
		t.Fatal("released old response never completed")
	}
	if newer := h.inbox(); len(newer) > 8192 {
		t.Fatalf("new operation did not use N+1: %d bytes", len(newer))
	}
}

func TestFaultedBootstrapNeverSucceedsWithOldOrDefaultSettings(t *testing.T) {
	for _, mode := range []string{"missing", "malformed", "range", "hash"} {
		t.Run(mode, func(t *testing.T) {
			r := newRoom(t)
			p := r.faultProxy()
			h := r.join("18800009-0000-4000-8000-000000000009", true)
			id := r.send(h.member, "AT188_BOOTSTRAP_MUST_NOT_LEAK_OLD_SUCCESS", "low")
			h.inbox()
			p.corrupt(mode)
			r.set(map[string]any{"max_tool_result_bytes": 8192})
			r.restart()
			text, failed := rawClaude(h, "inbox", map[string]any{"limit": 100})
			if !failed || !strings.Contains(text, "The Teamup server sent settings this connector can't use. Update Teamup and reconnect.") || strings.Contains(text, id) {
				t.Fatalf("invalid %s snapshot produced a success/default/old snapshot or wrong visible error: failed=%v text=%s", mode, failed, text)
			}
			p.mu.Lock()
			bad := append([]wireObservation{}, p.badCommits...)
			p.mu.Unlock()
			if len(bad) != 0 {
				t.Fatalf("invalid bootstrap was committed by the real connector: %+v", bad)
			}
			p.corrupt("")
			wanted := r.inspect().Effective.Revision
			p.waitCommittedRevision(t, wanted)
			p.mu.Lock()
			bad = append([]wireObservation{}, p.badCommits...)
			p.mu.Unlock()
			if len(bad) != 0 {
				t.Fatalf("faulted bootstrap committed during recovery: %+v", bad)
			}
			containsAll(t, h.inbox(), id)
		})
	}
}
