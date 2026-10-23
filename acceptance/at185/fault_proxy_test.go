//go:build acceptance

package at185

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
	"sync/atomic"
	"testing"
	"time"
)

// Adapted from the tester-owned AT-188 fault topology. A shipping connector
// reaches its ordinary abstract Unix endpoint in an isolated network namespace;
// the owned endpoint relays via a pathname socket to the real scratch server.
// Peer UID and runtime identity checks stay enabled. No product seam is added.
type responseGate struct {
	path       string
	afterInbox int32
	served     chan string
	release    chan struct{}
	once       sync.Once
}

func (g *responseGate) open() { g.once.Do(func() { close(g.release) }) }

type faultProxy struct {
	mu                  sync.Mutex
	gate                *responseGate
	reads               atomic.Int32
	rejectFirst         bool
	transformInbox      func([]byte) ([]byte, error)
	dropAckReply        bool
	blockAgentBootstrap bool
	blockedBootstraps   atomic.Int32
	agentHandle         string // private in-memory credential; never included in traces
	trace               *os.File
}

func (p *faultProxy) rejectBlockedBootstrap(w http.ResponseWriter, req *http.Request) bool {
	p.mu.Lock()
	blocked := p.blockAgentBootstrap
	p.mu.Unlock()
	if !blocked || req.Method != "POST" || req.URL.Path != "/v1/sessions/agent" {
		return false
	}
	p.blockedBootstraps.Add(1)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = io.WriteString(w, `{"error":{"code":"temporarily_unavailable","message":"controlled retired-session reattach barrier"}}`)
	return true
}

func (p *faultProxy) record(kind, path string, size int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	data, _ := json.Marshal(map[string]any{"kind": kind, "path": path, "bytes": size, "time": time.Now().UTC().Format(time.RFC3339Nano)})
	_, _ = p.trace.Write(append(data, '\n'))
}

func (p *faultProxy) hold(path string, afterInbox bool) *responseGate {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.gate != nil {
		panic("AT185 fixture: overlapping response gates")
	}
	g := &responseGate{path: path, served: make(chan string, 1), release: make(chan struct{})}
	if afterInbox {
		g.afterInbox = p.reads.Load() + 1
	}
	p.gate = g
	return g
}

func (p *faultProxy) sessionHandle(t *testing.T) string {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.agentHandle == "" {
		t.Fatal("FIXTURE: real connector session handle not observed")
	}
	return p.agentHandle
}

func (p *faultProxy) modify(response *http.Response) error {
	req := response.Request
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil
	}
	path := req.URL.Path
	if req.Method == "POST" && strings.HasSuffix(path, "/inbox:acknowledge") {
		p.mu.Lock()
		drop := p.dropAckReply
		p.dropAckReply = false
		p.mu.Unlock()
		if drop {
			raw, err := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if err != nil {
				return err
			}
			p.record("successful_ack_response_dropped", path, len(raw))
			return fmt.Errorf("controlled loss after real acknowledgement committed")
		}
	}
	if path == "/v1/sessions/agent" {
		raw, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil {
			return err
		}
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			return err
		}
		handle, _ := body["session_handle"].(string)
		p.mu.Lock()
		p.agentHandle = handle
		p.mu.Unlock()
		response.Body = io.NopCloser(bytes.NewReader(raw))
		response.ContentLength = int64(len(raw))
		response.Header.Set("Content-Length", fmt.Sprint(len(raw)))
		return nil
	}
	if req.Method != "GET" {
		return nil
	}
	if strings.HasSuffix(path, "/inbox") {
		n := p.reads.Add(1)
		p.mu.Lock()
		transform := p.transformInbox
		p.transformInbox = nil
		p.mu.Unlock()
		if transform != nil {
			raw, err := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if err != nil {
				return err
			}
			raw, err = transform(raw)
			if err != nil {
				return err
			}
			response.Body = io.NopCloser(bytes.NewReader(raw))
			response.ContentLength = int64(len(raw))
			response.Header.Set("Content-Length", fmt.Sprint(len(raw)))
			p.record("real_inbox_response_fault_injected", path, len(raw))
		}
		if p.rejectFirst && n == 1 {
			_ = response.Body.Close()
			raw := []byte(`{"error":{"code":"temporarily_unavailable","message":"controlled AT185 read refusal"}}`)
			response.StatusCode = http.StatusServiceUnavailable
			response.Status = "503 Service Unavailable"
			response.Body = io.NopCloser(bytes.NewReader(raw))
			response.ContentLength = int64(len(raw))
			response.Header.Set("Content-Length", fmt.Sprint(len(raw)))
			p.record("inbox_refusal_injected", path, len(raw))
			return nil
		}
	}
	p.mu.Lock()
	var gate *responseGate
	if p.gate != nil && (p.gate.path == path || p.gate.path == "*/inbox" && strings.HasSuffix(path, "/inbox")) && p.reads.Load() >= p.gate.afterInbox {
		gate = p.gate
		p.gate = nil
	}
	p.mu.Unlock()
	if gate == nil {
		return nil
	}
	// Read and close the entire successful upstream response before signaling.
	// Only timing changes: release forwards the original status, headers/body.
	raw, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		return err
	}
	p.record("successful_response_held", path, len(raw))
	gate.served <- string(raw)
	select {
	case <-gate.release:
	case <-req.Context().Done():
		p.record("held_response_cancelled", path, len(raw))
		return fmt.Errorf("held successful response cancelled before release: %w", req.Context().Err())
	}
	p.record("successful_response_released", path, len(raw))
	response.Body = io.NopCloser(bytes.NewReader(raw))
	response.ContentLength = int64(len(raw))
	response.Header.Set("Content-Length", fmt.Sprint(len(raw)))
	return nil
}

func (r *room) faultProxy() *faultProxy {
	t := r.t
	t.Helper()
	r.retainEvidence = true
	_, endpoint := r.status()
	path := filepath.Join(r.root, "relay.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	trace, err := os.OpenFile(filepath.Join(r.root, "wire.ndjson"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		_ = listener.Close()
		t.Fatal(err)
	}
	p := &faultProxy{trace: trace}
	transport := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", endpoint)
	}}
	target, _ := url.Parse("http://teamup.local")
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = transport
	proxy.ModifyResponse = p.modify
	proxy.FlushInterval = -1
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !p.rejectBlockedBootstrap(w, req) {
			proxy.ServeHTTP(w, req)
		}
	}), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() {
		p.mu.Lock()
		gate := p.gate
		p.gate = nil
		p.mu.Unlock()
		if gate != nil {
			gate.open()
		}
		_ = server.Close()
		_ = listener.Close()
		transport.CloseIdleConnections()
		_ = trace.Close()
	})
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(r.root, "proxy-child")
	writeFixture(t, child, data, 0700)
	ready := filepath.Join(r.root, "proxy.ready")
	args := []string{"--die-with-parent", "--unshare-net", "--unshare-user", "--unshare-ipc", "--uid", fmt.Sprint(os.Geteuid()), "--gid", fmt.Sprint(os.Getegid()), "--tmpfs", "/", "--ro-bind", "/usr", "/usr", "--symlink", "usr/lib", "/lib", "--symlink", "usr/lib64", "/lib64", "--symlink", "usr/bin", "/bin", "--symlink", "usr/bin", "/sbin", "--ro-bind", "/etc", "/etc", "--proc", "/proc", "--dev", "/dev", "--bind", r.root, r.root, "--chdir", r.path, child, "-test.run=^TestAT185ProxyChild$", "-test.v"}
	cmd := exec.Command("bwrap", args...)
	cmd.Env = append(append([]string{}, r.env...), "AT185_PROXY_CHILD=1", "AT185_PROXY_ENDPOINT="+endpoint, "AT185_PROXY_RELAY="+path, "AT185_PROXY_READY="+ready)
	log, err := os.Create(filepath.Join(r.root, "proxy-child.stderr"))
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout = log
	cmd.Stderr = log
	if err = cmd.Start(); err != nil {
		_ = log.Close()
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	pid := 0
	t.Cleanup(func() {
		if pid > 1 {
			if executable, e := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid)); e == nil && executable == child {
				if process, e := os.FindProcess(pid); e == nil {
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
		t.Fatal("FIXTURE: namespace proxy never published PID")
	}
	r.connectorPrefix = []string{"nsenter", "--preserve-credentials", "--user", "--net", "--ipc", "--mount", "-t", fmt.Sprint(pid), "--", "sh", "-c", `cd "$1" && shift && exec "$@"`, "sh", r.path}
	return p
}

func TestAT185ProxyChild(t *testing.T) {
	if os.Getenv("AT185_PROXY_CHILD") != "1" {
		return
	}
	listener, err := net.Listen("unix", os.Getenv("AT185_PROXY_ENDPOINT"))
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	transport := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", os.Getenv("AT185_PROXY_RELAY"))
	}}
	target, _ := url.Parse("http://teamup.local")
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = transport
	proxy.FlushInterval = -1
	if err = os.WriteFile(os.Getenv("AT185_PROXY_READY"), []byte(fmt.Sprint(os.Getpid())), 0600); err != nil {
		t.Fatal(err)
	}
	if err = http.Serve(listener, proxy); err != nil {
		t.Fatal(err)
	}
}

func awaitGate(t *testing.T, g *responseGate) string {
	t.Helper()
	select {
	case body := <-g.served:
		return body
	case <-time.After(5 * time.Second):
		t.Fatal("FIXTURE: real successful response never reached held-response barrier")
	}
	return ""
}
