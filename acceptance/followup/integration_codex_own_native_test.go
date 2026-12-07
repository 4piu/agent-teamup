//go:build acceptance

package followup

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/pelletier/go-toml/v2"
)

// The native app server creates/persists the owned thread and consumes the
// real `codex queue` output. The MCP caller below is an explicitly controlled
// test client at the product boundary, not a fabricated native hook. No rollout
// or native activity record is manufactured. Only inference is loopback.
type ownCodexNative struct {
	*ownOC
	native   *exec.Cmd
	in       io.WriteCloser
	frames   chan map[string]any
	serial   int
	mcp      *mcp.ClientSession
	mcpCmd   *exec.Cmd
	mu       sync.Mutex
	requests [][]byte
	release  chan struct{}
	queueBin string
}

func (c *ownCodexNative) rpc(method string, params any) map[string]any {
	c.f.t.Helper()
	c.serial++
	id := c.serial
	b, _ := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
	if _, err := c.in.Write(append(b, '\n')); err != nil {
		c.f.t.Fatal(err)
	}
	deadline := time.NewTimer(15 * time.Second)
	defer deadline.Stop()
	for {
		select {
		case f, ok := <-c.frames:
			if !ok {
				c.f.t.Fatalf("native app server exited during %s", method)
			}
			if f["id"] == float64(id) {
				if e := f["error"]; e != nil {
					c.f.t.Fatalf("native %s: %v", method, e)
				}
				r, _ := f["result"].(map[string]any)
				return r
			}
		case <-deadline.C:
			c.f.t.Fatalf("native %s timeout", method)
		}
	}
}

func newOwnCodexNative(t *testing.T, delay string) *ownCodexNative {
	return newOwnCodexNativeAt(t, delay, "project")
}

func newOwnCodexNativeAt(t *testing.T, delay, relativeProject string) *ownCodexNative {
	t.Helper()
	f := newFixtureAt(t, relativeProject)
	f.writeCfg("settings.json", settingsJSON("normal_delay_ms", delay, "fetch_interval_ms", "2000"))
	f.up()
	c := &ownCodexNative{ownOC: &ownOC{f: f, operator: f.operator()}, frames: make(chan map[string]any, 1024)}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(io.LimitReader(r.Body, 4<<20))
		c.mu.Lock()
		c.requests = append(c.requests, b)
		n := len(c.requests)
		release := c.release
		_ = os.WriteFile(filepath.Join(f.root, fmt.Sprintf("provider-request-%d.json", n)), b, 0600)
		c.mu.Unlock()
		if !strings.HasSuffix(r.URL.Path, "/responses") || n > 8 {
			http.Error(w, "owned provider unexpected request", 400)
			return
		}
		if release != nil {
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, v := range []string{
			`{"type":"response.created","response":{"id":"resp_owned","object":"response","status":"in_progress","output":[]}}`,
			`{"type":"response.output_item.added","output_index":0,"item":{"id":"msg_owned","type":"message","status":"in_progress","role":"assistant","content":[]}}`,
			`{"type":"response.content_part.added","item_id":"msg_owned","output_index":0,"content_index":0,"part":{"type":"output_text","text":"","annotations":[]}}`,
			`{"type":"response.output_text.delta","item_id":"msg_owned","output_index":0,"content_index":0,"delta":"Owned fixture complete."}`,
			`{"type":"response.output_item.done","output_index":0,"item":{"id":"msg_owned","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"Owned fixture complete.","annotations":[]}]}}`,
			`{"type":"response.completed","response":{"id":"resp_owned","object":"response","status":"completed","output":[{"id":"msg_owned","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"Owned fixture complete.","annotations":[]}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
		} {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", v)
		}
	}))
	t.Cleanup(provider.Close)
	var config struct {
		MCP map[string]any `toml:"mcp_servers"`
	}
	ownerConfig, err := os.ReadFile("/home/foo/.codex/config.toml")
	if err != nil {
		t.Fatal(err)
	}
	if err := toml.Unmarshal(ownerConfig, &config); err != nil {
		t.Fatal(err)
	}
	args := []string{"app-server", "--listen", "stdio://"}
	for name := range config.MCP {
		args = append(args, "-c", "mcp_servers."+name+".enabled=false")
	}
	args = append(args, "-c", `model_provider="owned_native"`, "-c", `model="gpt-5.6-luna"`, "-c", `model_providers.owned_native={name="Owned loopback",base_url="`+provider.URL+`/v1",env_key="OWNED_NATIVE_API_KEY",wire_api="responses",requires_openai_auth=false}`, "-c", `approval_policy="never"`, "-c", `sandbox_mode="read-only"`, "-c", "projects."+strconvQuote(f.project)+`.trust_level="trusted"`)
	var env []string
	for _, entry := range os.Environ() {
		k, _, _ := strings.Cut(entry, "=")
		if !strings.HasPrefix(k, "TEAMUP_") && !strings.HasPrefix(k, "CODEX_") && !strings.HasPrefix(k, "OPENAI_") {
			env = append(env, entry)
		}
	}
	env = append(env, "HOME=/home/foo", "CODEX_HOME=/home/foo/.codex", "OWNED_NATIVE_API_KEY=owned-loopback-only")
	c.native = exec.Command("/home/foo/.local/bin/codex", args...)
	c.native.Dir = f.project
	c.native.Env = env
	c.in, err = c.native.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := c.native.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr, err := os.Create(filepath.Join(f.root, "native-stderr.log"))
	if err != nil {
		t.Fatal(err)
	}
	c.native.Stderr = stderr
	trace, err := os.Create(filepath.Join(f.root, "native-events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.native.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		defer close(c.frames)
		s := bufio.NewScanner(stdout)
		s.Buffer(make([]byte, 65536), 8<<20)
		for s.Scan() {
			raw := append([]byte(nil), s.Bytes()...)
			_, _ = trace.Write(append(raw, '\n'))
			var v map[string]any
			if json.Unmarshal(raw, &v) == nil {
				c.frames <- v
			}
		}
	}()
	t.Cleanup(func() {
		defer func() {
			_ = c.in.Close()
			_ = c.native.Process.Kill()
			_ = c.native.Wait()
			_ = stderr.Close()
			_ = trace.Close()
		}()
		if c.mcp != nil {
			_ = c.mcp.Close()
		}
		if c.session != "" {
			c.rpc("thread/archive", map[string]any{"threadId": c.session})
			c.rpc("thread/delete", map[string]any{"threadId": c.session})
		}
	})
	c.rpc("initialize", map[string]any{"clientInfo": map[string]any{"name": "owned-native-integration", "version": "1"}, "capabilities": map[string]any{"experimentalApi": true}})
	_, _ = c.in.Write([]byte("{\"method\":\"initialized\",\"params\":{}}\n"))
	created := c.rpc("thread/start", map[string]any{"cwd": f.project, "ephemeral": false, "model": "gpt-5.6-luna", "modelProvider": "owned_native", "approvalPolicy": "never", "sandbox": "read-only", "sessionStartSource": "startup", "baseInstructions": "Return the fixed response without tools."})
	thread, _ := created["thread"].(map[string]any)
	c.session, _ = thread["id"].(string)
	if c.session == "" {
		t.Fatalf("native did not create a thread: %v", created)
	}
	_ = os.WriteFile(filepath.Join(f.root, "owned-native-thread.json"), []byte(strconvQuote(c.session)), 0600)
	// The current app server flushes its new root rollout after the first
	// user turn. Initialize only our fresh thread before binding the connector.
	c.rpc("turn/start", map[string]any{"threadId": c.session, "input": []any{map[string]any{"type": "text", "text": "Owned initialization. Return the fixed response without tools."}}, "effort": "low"})
	f.waitFor(10*time.Second, func() bool {
		b, _ := os.ReadFile(filepath.Join(f.root, "native-events.jsonl"))
		path, _ := thread["path"].(string)
		_, err := os.Stat(path)
		return err == nil && strings.Contains(string(b), `"method":"turn/completed"`)
	}, "native initialized conversation persisted and idle")
	// Use actual owner HOME for the installed native queue and its real rollout.
	f.env = append(f.env, "CODEX_HOME=/home/foo/.codex")
	// Transparent process/fault proxy: every request still executes the real
	// installed queue, with unmodified arguments and output. It can hold the
	// actual result after native acceptance to expose the boundary.
	proxy := `#!/usr/bin/python3
import os,pathlib,sys,subprocess,json,time
root=pathlib.Path(__file__).parent
parent=os.getppid()
result=subprocess.run(['/home/foo/.local/bin/codex',*sys.argv[1:]],capture_output=True)
with (root/'queue-calls.jsonl').open('a') as f:f.write(json.dumps({'time_ns':time.time_ns(),'args':sys.argv[1:],'exit':result.returncode,'stdout':result.stdout.decode(),'stderr':result.stderr.decode()})+'\n')
while (root/'hold-queue-result').exists() and os.getppid()==parent:time.sleep(.01)
if os.getppid()!=parent:sys.exit(89)
sys.stdout.buffer.write(result.stdout);sys.stderr.buffer.write(result.stderr);sys.exit(result.returncode)
`
	c.queueBin = filepath.Join(f.root, "native-queue-proxy")
	if err := os.WriteFile(c.queueBin, []byte(proxy), 0700); err != nil {
		t.Fatal(err)
	}
	joined := f.do("POST", "/v1/sessions/agent:join", "", protocolField(map[string]any{"adapter_id": "teamup.codex", "adapter_version": "1", "subject_namespace": "codex", "subject_value": c.session, "display_name": "Owned native Codex", "description": "Owned native queue integration", "idempotency_key": "own-codex-join"}))
	var enrolled struct{ Member struct{ ID string } }
	joined.decode(t, &enrolled)
	c.member = enrolled.Member.ID
	if joined.Status != 200 || c.member == "" {
		t.Fatalf("deliberate native enrollment: %d %s", joined.Status, joined.Body)
	}
	c.startMCP()
	t.Logf("actual native Codex owned root%s; controlled MCP test-client boundary, real queue executable; loopback inference only", c.session)
	return c
}

func strconvQuote(s string) string { b, _ := json.Marshal(s); return string(b) }

func (c *ownCodexNative) startMCP() {
	t := c.f.t
	cmd := exec.Command(c.f.executable(), "connector", "codex", "mcp", "--codex-bin", c.queueBin, "--expected-room-id", c.f.projectID())
	cmd.Dir = c.f.project
	cmd.Env = append(c.f.env, "HOME=/home/foo", "CODEX_HOME=/home/foo/.codex")
	log, err := os.OpenFile(filepath.Join(c.f.root, "mcp-stderr.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = log
	t.Cleanup(func() { _ = log.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "explicit-controlled-native-queue-peer", Version: "1"}, nil)
	s, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c.mcp, c.mcpCmd = s, cmd
	name, args := "join", map[string]any{"session_id": c.session, "idempotency_key": "owned-codex-enroll"}
	if c.member != "" {
		name = "attach"
		args = map[string]any{"native_subject": c.session, "source": "resume"}
	}
	r, err := s.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args, Meta: mcp.Meta{"threadId": c.session}})
	if err != nil || r.IsError {
		var text []string
		if r != nil {
			for _, p := range r.Content {
				if v, ok := p.(*mcp.TextContent); ok {
					text = append(text, v.Text)
				}
			}
		}
		t.Fatalf("controlled native queue boundary %s: %v %s", name, err, strings.Join(text, "\n"))
	}
	if c.member == "" {
		c.f.waitFor(5*time.Second, func() bool {
			for _, m := range c.f.members(c.operator) {
				if m.Kind == "agent" {
					c.member = m.ID
					return m.Presence == "online"
				}
			}
			return false
		}, "owned native subject enrolled and attached")
	}
}

func (c *ownCodexNative) queue() []map[string]any {
	r := c.rpc("thread/queue/list", map[string]any{"threadId": c.session, "limit": 100})
	var out []map[string]any
	for _, v := range r["data"].([]any) {
		m, _ := v.(map[string]any)
		out = append(out, m)
	}
	return out
}

func (c *ownCodexNative) queueText() []string {
	var out []string
	for _, q := range c.queue() {
		raw, _ := json.Marshal(q)
		out = append(out, string(raw))
	}
	return out
}

func (c *ownCodexNative) killMCP() {
	t := c.f.t
	pid := c.mcpCmd.Process.Pid
	exe, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
	if err != nil || exe != c.f.selectedCore() {
		t.Fatalf("owned MCP identity before kill: %s %v", exe, err)
	}
	if err := c.mcpCmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = c.mcp.Close()
	c.mcp = nil
}

func TestIntegrationCodexOwnNativeUrgentFlushesWaitingMail(t *testing.T) {
	c := newOwnCodexNative(t, "60000")
	f := c.f
	a := f.post(f.sender(), f.channelID(c.operator), c.member, "codex-stopped-waiting", nil)
	time.Sleep(100 * time.Millisecond)
	if len(c.queue()) != 0 {
		t.Fatal("normal mail landed before urgent")
	}
	start := time.Now()
	b, err := f.postPriority(f.sender(), f.channelID(c.operator), c.member, "codex-interrupting-urgent", nil, "urgent")
	if err != nil {
		t.Fatal(err)
	}
	var text string
	f.waitFor(3*time.Second, func() bool {
		q := c.queueText()
		if len(q) == 1 {
			text = q[0]
			return strings.Contains(text, b.ID)
		}
		return false
	}, "actual native urgent queue flush")
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("urgent flush%s", elapsed)
	}
	if strings.Count(text, a.ID) != 1 || strings.Count(text, b.ID) != 1 {
		t.Fatal("urgent omitted or duplicated whole IDs")
	}
	f.waitFor(3*time.Second, func() bool { return c.seen(a.ID) && c.seen(b.ID) }, "native urgent receipt Seen/noack")
	time.Sleep(time.Second)
	if len(c.queue()) != 1 {
		t.Fatal("extra urgent queue input")
	}
	t.Logf("native queue flush%s, normal+urgent whole ordered mail, Seen/noack", time.Since(start)-time.Second)
}

func TestIntegrationCodexOwnNativeRecoversAfterConnectorLoss(t *testing.T) {
	c := newOwnCodexNative(t, "4000")
	f := c.f
	a := f.post(f.sender(), f.channelID(c.operator), c.member, "codex-queue-first", nil)
	b := f.post(f.sender(), f.channelID(c.operator), c.member, "codex-queue-second", nil)
	if len(c.queue()) != 0 {
		t.Fatal("handover before the owner-run process was killed")
	}
	c.killMCP()
	c.startMCP()
	f.waitFor(10*time.Second, func() bool {
		q := c.queueText()
		return len(q) == 1 && strings.Count(q[0], a.ID) == 1 && strings.Count(q[0], b.ID) == 1
	}, "same native conversation gets waiting mail once")
	f.waitFor(3*time.Second, func() bool { return c.seen(a.ID) && c.seen(b.ID) }, "native resumed receipt Seen/noack")
	time.Sleep(2 * time.Second)
	if len(c.queue()) != 1 {
		t.Fatal("extra native queue item after the owner-run process was killed")
	}
	t.Log("actual owned MCP killed before handover; same native conversation/member reattached; each waiting mail once")
}

func TestIntegrationCodexOwnNativeRefusedHandoverDoesNotMarkSeen(t *testing.T) {
	c := newOwnCodexNative(t, "0")
	f := c.f
	if err := os.WriteFile(filepath.Join(f.root, "hold-queue-result"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	a := f.post(f.sender(), f.channelID(c.operator), c.member, "codex-recover-uncertain", nil)
	var first string
	f.waitFor(5*time.Second, func() bool {
		q := c.queueText()
		if len(q) == 1 {
			first = q[0]
			return strings.Contains(first, a.ID)
		}
		return false
	}, "real native queue accepted but stdout withheld from core")
	if c.seen(a.ID) {
		t.Fatal("Seen before native queue result reached core")
	}
	c.killMCP()
	if err := os.Remove(filepath.Join(f.root, "hold-queue-result")); err != nil {
		t.Fatal(err)
	}
	c.startMCP()
	f.waitFor(10*time.Second, func() bool {
		q := c.queueText()
		if len(q) != 2 {
			return false
		}
		return q[0] != q[1] && strings.Count(q[0], a.ID) == 1 && strings.Count(q[1], a.ID) == 1
	}, "exactly one uncertain replay under a new batch ID")
	f.waitFor(3*time.Second, func() bool { return c.seen(a.ID) }, "native replay receipt Seen/noack")
	time.Sleep(3 * time.Second)
	if len(c.queue()) != 2 {
		t.Fatal("more than one extra uncertain handover")
	}
	t.Log("actual native acceptance held before product receipt, owned MCP killed; one more native handover/new batch, then no extra; Seen/noack")
}

func TestIntegrationCodexOwnNativeBusy(t *testing.T) {
	c := newOwnCodexNative(t, "0")
	f := c.f
	c.mu.Lock()
	c.release = make(chan struct{})
	c.mu.Unlock()
	t.Cleanup(func() {
		c.mu.Lock()
		if c.release != nil {
			close(c.release)
			c.release = nil
		}
		c.mu.Unlock()
	})
	c.rpc("turn/start", map[string]any{"threadId": c.session, "input": []any{map[string]any{"type": "text", "text": "Owned busy turn; return fixed response without tools."}}, "effort": "low"})
	f.waitFor(5*time.Second, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return len(c.requests) == 2 }, "actual native busy provider request held")
	for _, priority := range []string{"normal", "urgent"} {
		start := time.Now()
		m, err := f.postPriority(f.sender(), f.channelID(c.operator), c.member, "codex-busy-"+priority, nil, priority)
		if err != nil {
			t.Fatal(err)
		}
		f.waitFor(3*time.Second, func() bool {
			for _, q := range c.queueText() {
				if strings.Contains(q, m.ID) {
					return true
				}
			}
			return false
		}, "busy actual native queue accepts without steer")
		if time.Since(start) > time.Second {
			t.Fatalf("busy %s handover%s", priority, time.Since(start))
		}
		f.waitFor(3*time.Second, func() bool { return c.seen(m.ID) }, "busy native receipt Seen/noack")
	}
	c.mu.Lock()
	if len(c.requests) != 2 {
		t.Fatal("native queue replaced or steered active inference")
	}
	close(c.release)
	c.release = nil
	c.mu.Unlock()
	f.waitFor(5*time.Second, func() bool {
		b, _ := os.ReadFile(filepath.Join(f.root, "native-events.jsonl"))
		return strings.Count(string(b), `"method":"turn/completed"`) >= 2
	}, "owned busy native turn ends normally")
	c.rpc("turn/start", map[string]any{"threadId": c.session, "input": []any{map[string]any{"type": "text", "text": "Owned next user turn after busy queue; fixed response without tools."}}, "effort": "low"})
	f.waitFor(10*time.Second, func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		for _, r := range c.requests {
			if strings.Contains(string(r), "codex-busy-normal") && strings.Contains(string(r), "codex-busy-urgent") {
				return true
			}
		}
		return false
	}, "both busy queued inputs reach actual next user turn")
	t.Log("busy native normal+urgent accepted immediately/no steer while provider held; both delivered by native at next user turn")
}

func TestIntegrationCodexOwnNativeCapacity(t *testing.T) {
	c := newOwnCodexNative(t, "0")
	for _, n := range []int{49152, 131071, 131072} {
		text := strings.Repeat("X", n)
		cmd := exec.Command("/home/foo/.local/bin/codex", "queue", "--thread", c.session, "--message", text)
		cmd.Dir = c.f.project
		cmd.Env = c.native.Env
		out, err := cmd.CombinedOutput()
		if n == 131072 {
			if !errors.Is(err, syscall.E2BIG) {
				t.Fatalf("131072 bytes want explicit OS E2BIG, got%v %s", err, out)
			}
			t.Log("131072 bytes refused explicitly by OS E2BIG; no silent truncation")
			continue
		}
		if err != nil || !strings.Contains(string(out), "Queued message ") {
			t.Fatalf("native %d-byte acceptance: %v %s", n, err, out)
		}
		found := false
		for _, q := range c.queue() {
			for _, item := range q["input"].([]any) {
				if item.(map[string]any)["text"] == text {
					found = true
				}
			}
		}
		if !found {
			t.Fatalf("native queue %d-byte content changed/truncated", n)
		}
		t.Logf("actual native queue accepts whole%d-byte input: %s", n, strings.TrimSpace(string(out)))
	}
}

func TestIntegrationCodexOwnNativeIdleLimitDiagnostic(t *testing.T) {
	c := newOwnCodexNative(t, "0")
	f := c.f
	a := f.post(f.sender(), f.channelID(c.operator), c.member, "codex-idle-limit", nil)
	f.waitFor(5*time.Second, func() bool { return len(c.queue()) == 1 && c.seen(a.ID) }, "actual native idle queue accepted")
	time.Sleep(2 * time.Second)
	c.mu.Lock()
	n := len(c.requests)
	c.mu.Unlock()
	if n != 1 {
		t.Fatal("native idle queue unexpectedly starts inference")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r, err := c.mcp.CallTool(ctx, &mcp.CallToolParams{Name: "status", Arguments: map[string]any{}, Meta: mcp.Meta{"threadId": c.session}})
	if err != nil || r.IsError {
		t.Fatalf("idle-limit status: %v %+v", err, r)
	}
	var lines []string
	for _, v := range r.Content {
		if p, ok := v.(*mcp.TextContent); ok {
			lines = append(lines, p.Text)
		}
	}
	text := strings.Join(lines, "\n")
	_ = os.WriteFile(filepath.Join(f.root, "idle-limit-status.txt"), []byte(text), 0600)
	want := "Codex reads new Teamup messages at once while this conversation is open in Codex. While it isn't open, they wait until you next send it a message there."
	for _, sink := range []struct{ name, text string }{{"status", text}, {"stderr", string(mustReadOwnFile(t, filepath.Join(f.root, "mcp-stderr.log")))}, {"member log", string(mustReadOwnFile(t, filepath.Join(f.project, ".teamup", "logs", "connectors", c.member+".log")))}} {
		if strings.Count(sink.text, want) != 1 {
			t.Fatalf("exact once-only idle limit missing/duplicated in%s: %s", sink.name, sink.text)
		}
	}
}

func mustReadOwnFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestIntegrationCodexOwnNativeLongProjectPath(t *testing.T) {
	c := newOwnCodexNativeAt(t, "0", filepath.Join(strings.Repeat("a", 90), strings.Repeat("b", 90), strings.Repeat("c", 90), "project"))
	f := c.f
	if len(f.project) <= 250 {
		t.Fatal("long project path precondition")
	}
	a := f.post(f.sender(), f.channelID(c.operator), c.member, "codex-long-project-path", nil)
	f.waitFor(5*time.Second, func() bool { q := c.queueText(); return len(q) == 1 && strings.Count(q[0], a.ID) == 1 }, "real native queue works under long project path")
	f.waitFor(3*time.Second, func() bool { return c.seen(a.ID) }, "long project native receipt Seen/noack")
	t.Logf("actual native queue/connector works with project path%d bytes; current own route has no driver socket", len(f.project))
}

func TestIntegrationCodexOwnNativeBatchesNormalMail(t *testing.T) {
	c := newOwnCodexNative(t, "5000")
	f := c.f
	start := time.Now()
	a := f.post(f.sender(), f.channelID(c.operator), c.member, "codex-first-addressed", nil)
	time.Sleep(2 * time.Second)
	b := f.post(f.sender(), f.channelID(c.operator), c.member, "codex-second-addressed", nil)
	var text string
	f.waitFor(10*time.Second, func() bool {
		q := c.queueText()
		if len(q) == 1 {
			text = q[0]
			return strings.Contains(text, b.ID)
		}
		return false
	}, "actual native queue contains the ordered batch")
	elapsed := time.Since(start)
	if elapsed < 4*time.Second || elapsed > 6*time.Second || strings.Count(text, a.ID) != 1 || strings.Count(text, b.ID) != 1 || strings.Index(text, "codex-first-addressed") > strings.Index(text, "codex-second-addressed") {
		t.Fatalf("native batch delay%s text%s", elapsed, text)
	}
	f.waitFor(3*time.Second, func() bool { return c.seen(a.ID) && c.seen(b.ID) }, "actual native Queued message receipt makes mail Seen/noack")
	time.Sleep(2 * time.Second)
	if len(c.queue()) != 1 {
		t.Fatal("native idle queued batch changed without a user turn")
	}
	c.mu.Lock()
	before := len(c.requests)
	c.mu.Unlock()
	if before != 1 {
		t.Fatalf("idle native queue started model work; provider calls%d, expected only initialization", before)
	}
	c.rpc("turn/start", map[string]any{"threadId": c.session, "input": []any{map[string]any{"type": "text", "text": "Owned next user turn. Return the fixed response without tools."}}, "effort": "low"})
	f.waitFor(10*time.Second, func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		for _, r := range c.requests {
			if strings.Contains(string(r), a.ID) && strings.Contains(string(r), b.ID) {
				return true
			}
		}
		return false
	}, "native includes queued mail in next user turn model input")
	t.Logf("real native queue ordered batch%s, Seen/noack, idle no model turn, exact mail included by native at next user turn; loopback only", elapsed)
}
