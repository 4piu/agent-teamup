//go:build acceptance

package followup

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

type ownClaude struct {
	*ownOC
	mux   string
	calls *atomic.Int32
	args  []string
	env   []string
}

// The actual native runtime owns its socket, MCP child and prompt hooks.
// A private tmux server supplies a real terminal. The transparent proxy can
// hold/drop only the selected prompt receipt; it never fabricates a hook.
func newOwnClaude(t *testing.T, route, delay string) *ownClaude {
	t.Helper()
	f := newFixture(t)
	f.writeCfg("settings.json", settingsJSON("normal_delay_ms", delay, "fetch_interval_ms", "2000"))
	f.up()
	o := &ownOC{f: f, operator: f.operator(), frames: filepath.Join(f.root, "frames.jsonl")}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		t.Fatal(err)
	}
	o.session = fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
	proxy := strings.Replace(ownOCProxy, "['connector','opencode','bridge']", "['connector','claude','mcp']", 1)
	proxy = strings.Replace(proxy, "if frame and frame.get('method')=='mail.land_result':", "if frame and frame.get('method')=='tools/call' and frame.get('params',{}).get('name')=='session_event' and frame.get('params',{}).get('arguments',{}).get('event')=='user_prompt_submit' and frame.get('params',{}).get('arguments',{}).get('prompt','').startswith('Teamup mail'):", 1)
	if route == "tmux" {
		proxy = strings.Replace(proxy, "(root/'bridge-pid').write_text(str(os.getpid()))", "os.environ.pop('CLAUDE_CODE_MESSAGING_SOCKET',None)\nos.environ.pop('CLAUDE_CODE_MESSAGING_TOKEN',None)\n(root/'bridge-pid').write_text(str(os.getpid()))", 1)
	}
	for name, body := range map[string]string{"proxy": proxy, "core-path": f.selectedCore()} {
		if err := os.WriteFile(filepath.Join(f.root, name), []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	before := f.env
	f.env = append(append([]string{}, before...), "TEAMUP_MANAGER_EXECUTABLE="+filepath.Join(f.root, "proxy"))
	f.must("connector", "claude", "install")
	f.env = before
	joined := f.do("POST", "/v1/sessions/agent:join", "", protocolField(map[string]any{"adapter_id": "teamup.claude", "adapter_version": "1", "subject_namespace": "claude", "subject_value": o.session, "display_name": "Owned native Claude", "description": "Owned native integration", "idempotency_key": "own-claude-join"}))
	var enrolled struct{ Member struct{ ID string } }
	joined.decode(t, &enrolled)
	o.member = enrolled.Member.ID
	if joined.Status != 200 || o.member == "" {
		t.Fatalf("deliberate enrollment: %d %s", joined.Status, joined.Body)
	}
	hook := `import sys,json,pathlib,time
root=pathlib.Path(__file__).parent
raw=sys.stdin.buffer.read();v=json.loads(raw)
with (root/'native-hooks.jsonl').open('a') as f:f.write(json.dumps({'time_ns':time.time_ns(),'input':v})+'\n')
if v.get('hook_event_name')=='UserPromptSubmit' and v.get('prompt','').startswith('Teamup mail'):
 print(json.dumps({'decision':'block','reason':'Owned native receipt observed; no model work for mail.'}))
`
	hookPath := filepath.Join(f.root, "observe-hook.py")
	if err := os.WriteFile(hookPath, []byte(hook), 0600); err != nil {
		t.Fatal(err)
	}
	settingsPath := filepath.Join(f.project, ".claude", "settings.json")
	raw, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err = json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	hooks := cfg["hooks"].(map[string]any)
	for _, kind := range []string{"SessionStart", "UserPromptSubmit", "Stop"} {
		group := map[string]any{"hooks": []any{map[string]any{"type": "command", "command": "/usr/bin/python3 " + hookPath, "timeout": 10}}}
		hooks[kind] = append(hooks[kind].([]any), group)
	}
	cfg["skipDangerousModePermissionPrompt"] = true
	raw, _ = json.Marshal(cfg)
	if err = os.WriteFile(settingsPath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 4<<20))
		if strings.HasSuffix(r.URL.Path, "/count_tokens") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"input_tokens":1}`)
			return
		}
		if !strings.HasSuffix(r.URL.Path, "/messages") || calls.Add(1) > 40 {
			http.Error(w, "owned fixture inference cap", 400)
			return
		}
		// A turn the test keeps open: the request stays unanswered while the file exists.
		if _, err := os.Stat(filepath.Join(f.root, "hold-provider")); err == nil {
			_ = os.WriteFile(filepath.Join(f.root, "provider-blocked"), nil, 0600)
			for r.Context().Err() == nil {
				if _, err := os.Stat(filepath.Join(f.root, "hold-provider")); err != nil {
					break
				}
				time.Sleep(200 * time.Millisecond)
			}
		}
		var req struct {
			Model  string
			Stream bool
		}
		_ = json.Unmarshal(body, &req)
		meta, _ := json.Marshal(map[string]any{"path": r.URL.Path, "model": req.Model, "request_bytes": len(body), "real_model_calls": 0})
		_ = os.WriteFile(filepath.Join(f.root, "controlled-provider.json"), meta, 0600)
		msg := map[string]any{"id": "msg_owned_claude", "type": "message", "role": "assistant", "model": req.Model, "content": []any{map[string]any{"type": "text", "text": "Owned initialization complete."}}, "stop_reason": "end_turn", "stop_sequence": nil, "usage": map[string]any{"input_tokens": 1, "output_tokens": 1}}
		if !req.Stream {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(msg)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, v := range []struct{ kind, data string }{{"message_start", `{"type":"message_start","message":{"id":"msg_owned_claude","type":"message","role":"assistant","model":"claude-haiku-4-5-20251001","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":1,"output_tokens":0}}}`}, {"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`}, {"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Owned initialization complete."}}`}, {"content_block_stop", `{"type":"content_block_stop","index":0}`}, {"message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":1}}`}, {"message_stop", `{"type":"message_stop"}`}} {
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", v.kind, v.data)
		}
	}))
	t.Cleanup(provider.Close)
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(k, "TEAMUP_") || strings.HasPrefix(k, "OPENCODE") || strings.HasPrefix(k, "COPILOT_") || strings.HasPrefix(k, "CLAUDE_CODE_") || strings.HasPrefix(k, "ANTHROPIC_") || strings.HasPrefix(k, "TMUX") || k == "PWD" || k == "TMPDIR" || k == "CLAUDE_CONFIG_DIR" {
			continue
		}
		env = append(env, kv)
	}

	// Claude's interactive trust choice is a persistent settings change. Keep
	// it and the copied native credential in a disposable profile (AGENTS7's
	// explicit settings exception), then remove the complete owned profile.
	appHome := filepath.Join(f.root, "native-home")
	appConfig := filepath.Join(appHome, ".claude")
	for _, dir := range []string{appConfig, filepath.Join(appHome, ".config"), filepath.Join(appHome, ".local/share"), filepath.Join(appHome, ".local/state")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	credential, err := os.ReadFile(filepath.Join(os.Getenv("HOME"), ".claude", ".credentials.json"))
	if err != nil {
		t.Fatalf("fixture native credential copy precondition: %v", err)
	}
	if err := os.WriteFile(filepath.Join(appConfig, ".credentials.json"), credential, 0600); err != nil {
		t.Fatal(err)
	}
	profile, _ := json.Marshal(map[string]any{"hasCompletedOnboarding": true, "theme": "dark", "numStartups": 1, "customApiKeyResponses": map[string]any{"approved": []string{"owned-loopback-only"}, "rejected": []string{}}, "projects": map[string]any{f.project: map[string]any{"hasTrustDialogAccepted": true, "hasCompletedProjectOnboarding": true}}})
	if err := os.WriteFile(filepath.Join(appConfig, ".claude.json"), profile, 0600); err != nil {
		t.Fatal(err)
	}
	var privateEnv []string
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		if k == "HOME" || strings.HasPrefix(k, "XDG_") {
			continue
		}
		privateEnv = append(privateEnv, kv)
	}
	env = append(privateEnv, "HOME="+appHome, "CLAUDE_CONFIG_DIR="+appConfig, "XDG_CONFIG_HOME="+filepath.Join(appHome, ".config"), "XDG_DATA_HOME="+filepath.Join(appHome, ".local/share"), "XDG_STATE_HOME="+filepath.Join(appHome, ".local/state"))
	// A pass-through tmux that logs the connector's load-buffer / paste-buffer
	// / send-keys calls, one line each with the time in ns: the hand-overs.
	shim := filepath.Join(f.root, "shim")
	if err := os.MkdirAll(shim, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shim, "tmux"), []byte("#!/bin/sh\necho \"$(date +%s%N) $*\" >> "+filepath.Join(f.root, "tmux-calls.log")+"\nif [ \"$1\" = load-buffer ]; then tee \""+f.root+"/paste-$(date +%s%N).txt\" | /usr/bin/tmux \"$@\"; exit $?; fi\nexec /usr/bin/tmux \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	env = append(env, "PATH="+shim+":"+os.Getenv("PATH"))
	env = append(env, "PWD="+f.project, "TMPDIR="+f.root, "TERM=xterm-256color", "ANTHROPIC_API_KEY=owned-loopback-only", "ANTHROPIC_BASE_URL="+provider.URL, "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "DISABLE_AUTOUPDATER=1")
	c := &ownClaude{ownOC: o, mux: filepath.Join(f.root, "mux"), calls: &calls}
	tm := func(args ...string) []byte {
		t.Helper()
		cmd := exec.Command("tmux", append([]string{"-S", c.mux}, args...)...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("owned tmux %v: %v %s", args, err, out)
		}
		return out
	}
	args := []string{"new-session", "-d", "-s", "owned", "-x", "160", "-y", "50", "-c", f.project, "/usr/bin/claude", "--session-id", o.session, "--model", "haiku", "--effort", "low", "--dangerously-skip-permissions", "--no-chrome", "--setting-sources", "project", "--strict-mcp-config", "--mcp-config", filepath.Join(f.project, ".mcp.json"), "--settings", settingsPath, "--tools", "", "--debug-file", filepath.Join(f.root, "native-debug.log")}
	for i, v := range args {
		if v == "/usr/bin/claude" {
			c.args = append([]string{}, args[i:]...)
			break
		}
	}
	c.env = env
	tm(args...)
	t.Cleanup(func() {
		cmd := exec.Command("tmux", "-S", c.mux, "capture-pane", "-p", "-S", "-100", "-t", "owned:0.0")
		b, _ := cmd.Output()
		_ = os.WriteFile(filepath.Join(f.root, "native-pane.txt"), b, 0600)
		_ = exec.Command("tmux", "-S", c.mux, "kill-server").Run()
	})
	f.waitFor(35*time.Second, func() bool {
		raw, _ := os.ReadFile(filepath.Join(f.root, "bridge-pid"))
		return len(raw) > 0 && f.member(o.operator, o.member).Presence != "offline"
	}, "actual Claude MCP attaches pre-enrolled native root")
	tm("send-keys", "-t", "owned:0.0", "-l", "Owned initialization. Reply with the fixed response and use no tools.")
	time.Sleep(250 * time.Millisecond)
	tm("send-keys", "-t", "owned:0.0", "Enter")
	f.waitFor(30*time.Second, func() bool {
		raw, _ := os.ReadFile(filepath.Join(f.root, "native-hooks.jsonl"))
		return strings.Contains(string(raw), `"hook_event_name": "Stop"`)
	}, "actual native Stop makes socket route idle")
	t.Logf("actual native Claude root%s %s route ready, local provider%d real model0", o.session, route, calls.Load())
	return c
}

type claudePrompt struct {
	At     int64
	ID     any
	Prompt string
}

func (c *ownClaude) prompts() []claudePrompt {
	raw, _ := os.ReadFile(c.frames)
	var out []claudePrompt
	for _, line := range strings.Split(string(raw), "\n") {
		var v struct {
			Time      int64 `json:"time_ns"`
			Direction string
			Frame     struct {
				ID     any
				Method string
				Params struct {
					Name      string
					Arguments struct {
						Event, Prompt, NativeSubject string `json:"-"`
					}
				}
			}
		}
		var x map[string]any
		if json.Unmarshal([]byte(line), &x) != nil {
			continue
		}
		frame, _ := x["frame"].(map[string]any)
		params, _ := frame["params"].(map[string]any)
		args, _ := params["arguments"].(map[string]any)
		prompt, _ := args["prompt"].(string)
		if frame["method"] == "tools/call" && params["name"] == "session_event" && args["event"] == "user_prompt_submit" && strings.HasPrefix(prompt, "Teamup mail") {
			if args["native_subject"] != c.session {
				c.f.t.Fatal("native root hook subject differs")
			}
			_ = json.Unmarshal([]byte(line), &v)
			out = append(out, claudePrompt{At: v.Time, ID: frame["id"], Prompt: prompt})
		}
	}
	return out
}
func assertOwnClaudeC1(t *testing.T, route string) {
	c := newOwnClaude(t, route, "5000")
	f := c.f
	if err := os.WriteFile(filepath.Join(f.root, "hold-result"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	person, channel := f.sender(), f.channelID(c.operator)
	start := time.Now()
	a := f.post(person, channel, c.member, "cl-first-addressed", nil)
	time.Sleep(2 * time.Second)
	b := f.post(person, channel, c.member, "cl-second-addressed", nil)
	f.waitFor(9*time.Second, func() bool { return len(c.prompts()) == 1 }, "actual native prompt receipt captured")
	p := c.prompts()[0]
	elapsed := time.Unix(0, p.At).Sub(start)
	if elapsed < 4*time.Second || elapsed > 6*time.Second || strings.Count(p.Prompt, a.ID) != 1 || strings.Count(p.Prompt, b.ID) != 1 || strings.Index(p.Prompt, "cl-first-addressed") > strings.Index(p.Prompt, "cl-second-addressed") {
		t.Fatalf("native batch delay%s prompt%s", elapsed, p.Prompt)
	}
	if c.seen(a.ID) || c.seen(b.ID) {
		t.Fatal("Seen before actual correlated native hook reaches core")
	}
	if err := os.Remove(filepath.Join(f.root, "hold-result")); err != nil {
		t.Fatal(err)
	}
	f.waitFor(5*time.Second, func() bool { return c.seen(a.ID) && c.seen(b.ID) }, "actual native root hook then Seen/noack")
	time.Sleep(time.Second)
	if len(c.prompts()) != 1 {
		t.Fatal("extra native input")
	}
	t.Logf("actual native socket batch delay%s, whole ordered IDs, native prompt-bearing root hook, hold keeps unseen/forward then Seen/noack", elapsed)
}

// Helpers for the remaining native fault cases validate exact owned child
// identity before signalling it. No native callback or app API is replaced.
func killOwnClaudeMCP(t *testing.T, c *ownClaude) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(c.f.root, "bridge-pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
	if err != nil || exe != c.f.selectedCore() {
		t.Fatalf("owned MCP identity %s %v", exe, err)
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
}

func TestIntegrationClaudeOwnBatchesNormalMailSocket(t *testing.T) { assertOwnClaudeC1(t, "socket") }
func TestIntegrationClaudeOwnBatchesNormalMailTmux(t *testing.T)   { assertOwnClaudeC1(t, "tmux") }

// This is the current installed native app's capacity probe, separate from
// The actor/receipt cases. It never reports a fabricated batch as delivered.
func TestIntegrationClaudeOwnNativeCapacity(t *testing.T) {
	for _, route := range []string{"socket", "tmux"} {
		t.Run(route, func(t *testing.T) {
			c := newOwnClaude(t, route, "0")
			prefix := "Teamup mail: native capacity probe; no room batch\n"
			prompt := prefix + strings.Repeat("C", 327680-len(prefix))
			if route == "socket" {
				pid, err := os.ReadFile(filepath.Join(c.f.root, "bridge-pid"))
				if err != nil {
					t.Fatal(err)
				}
				raw, err := os.ReadFile("/proc/" + strings.TrimSpace(string(pid)) + "/environ")
				if err != nil {
					t.Fatal(err)
				}
				values := map[string]string{}
				for _, entry := range strings.Split(string(raw), "\x00") {
					k, v, ok := strings.Cut(entry, "=")
					if ok {
						values[k] = v
					}
				}
				conn, err := net.DialTimeout("unix", strings.TrimPrefix(values["CLAUDE_CODE_MESSAGING_SOCKET"], "uds:"), 3*time.Second)
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()
				enc := json.NewEncoder(conn)
				if err := enc.Encode(map[string]any{"type": "auth", "token": values["CLAUDE_CODE_MESSAGING_TOKEN"]}); err != nil {
					t.Fatal(err)
				}
				if err := enc.Encode(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": prompt}}); err != nil {
					t.Fatal(err)
				}
				// The probe sender is outside Claude's process ancestry. Accept
				// only its explicit cross-session confirmation in our own pane;
				// the product's native MCP-child route needs no such approval.
				c.f.waitFor(3*time.Second, func() bool {
					b, _ := exec.Command("tmux", "-S", c.mux, "capture-pane", "-p", "-t", "owned:0.0").Output()
					return strings.Contains(string(b), "Deliver this message to Claude")
				}, "native confirmation for owned external capacity probe")
				time.Sleep(500 * time.Millisecond)
				if b, err := exec.Command("tmux", "-S", c.mux, "send-keys", "-t", "owned:0.0", "Down").CombinedOutput(); err != nil {
					t.Fatalf("owned capacity confirmation: %v %s", err, b)
				}
				c.f.waitFor(3*time.Second, func() bool {
					b, _ := exec.Command("tmux", "-S", c.mux, "capture-pane", "-p", "-t", "owned:0.0").Output()
					return strings.Contains(string(b), "❯ Deliver this message to Claude")
				}, "own native confirmation selection settled")
				if b, err := exec.Command("tmux", "-S", c.mux, "send-keys", "-t", "owned:0.0", "Enter").CombinedOutput(); err != nil {
					t.Fatalf("owned capacity confirmation Enter: %v %s", err, b)
				}
			} else {
				cmd := exec.Command("tmux", "-S", c.mux, "load-buffer", "-")
				cmd.Stdin = strings.NewReader(prompt)
				if b, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("native capacity load: %v %s", err, b)
				}
				if b, err := exec.Command("tmux", "-S", c.mux, "paste-buffer", "-p", "-t", "owned:0.0").CombinedOutput(); err != nil {
					t.Fatalf("native capacity paste: %v %s", err, b)
				}
				time.Sleep(150 * time.Millisecond)
				if b, err := exec.Command("tmux", "-S", c.mux, "send-keys", "-t", "owned:0.0", "Enter").CombinedOutput(); err != nil {
					t.Fatalf("native capacity submit: %v %s", err, b)
				}
			}
			c.f.waitFor(12*time.Second, func() bool { return len(c.prompts()) == 1 }, "327680 bytes reach actual native root prompt hook")
			if c.prompts()[0].Prompt != prompt {
				t.Fatal("native capacity prompt differs or was truncated")
			}
			t.Logf("actual native %s whole prompt327680 bytes at root hook; native capacity probe only", route)
		})
	}
}
func TestIntegrationClaudeOwnUrgentFlushesWaitingMail(t *testing.T) {
	c := newOwnClaude(t, "socket", "60000")
	f := c.f
	if err := os.WriteFile(filepath.Join(f.root, "hold-result"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	person, channel := f.sender(), f.channelID(c.operator)
	a := f.post(person, channel, c.member, "cl-stopped-waiting", nil)
	time.Sleep(100 * time.Millisecond)
	start := time.Now()
	b, err := f.postPriority(person, channel, c.member, "cl-interrupting-urgent", nil, "urgent")
	if err != nil {
		t.Fatal(err)
	}
	f.waitFor(3*time.Second, func() bool { return len(c.prompts()) == 1 }, "urgent reaches actual native root hook")
	p := c.prompts()[0]
	elapsed := time.Unix(0, p.At).Sub(start)
	if elapsed < 0 || elapsed >= time.Second || strings.Count(p.Prompt, a.ID) != 1 || strings.Count(p.Prompt, b.ID) != 1 {
		t.Fatalf("urgent native delay%s input%s", elapsed, p.Prompt)
	}
	if c.seen(a.ID) || c.seen(b.ID) {
		t.Fatal("Seen before native urgent root hook reaches core")
	}
	if err := os.Remove(filepath.Join(f.root, "hold-result")); err != nil {
		t.Fatal(err)
	}
	f.waitFor(5*time.Second, func() bool { return c.seen(a.ID) && c.seen(b.ID) }, "urgent native hook then Seen/noack")
	time.Sleep(time.Second)
	if len(c.prompts()) != 1 {
		t.Fatal("extra native urgent input")
	}
	t.Logf("actual socket urgent delay%s, both whole messages, prompt-bearing root hook then Seen/noack", elapsed)
}
func (c *ownClaude) hookCount(kind string) int {
	raw, _ := os.ReadFile(filepath.Join(c.f.root, "native-hooks.jsonl"))
	count := 0
	for _, line := range strings.Split(string(raw), "\n") {
		var v struct {
			Input struct {
				Hook string `json:"hook_event_name"`
			}
		}
		if json.Unmarshal([]byte(line), &v) == nil && v.Input.Hook == kind {
			count++
		}
	}
	return count
}
func restartOwnClaude(t *testing.T, c *ownClaude) {
	t.Helper()
	before := c.hookCount("Stop")
	oldRaw, _ := os.ReadFile(filepath.Join(c.f.root, "bridge-pid"))
	killOwnClaudeMCP(t, c)
	time.Sleep(150 * time.Millisecond)
	_ = os.Remove(filepath.Join(c.f.root, "hold-result"))
	args := append([]string{}, c.args...)
	for i, v := range args {
		if v == "--session-id" {
			args[i] = "--resume"
		}
	}
	command := append([]string{"-S", c.mux, "respawn-pane", "-k", "-t", "owned:0.0", "-c", c.f.project}, args...)
	cmd := exec.Command("tmux", command...)
	cmd.Env = c.env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("actual native resume: %v %s", err, out)
	}
	c.f.waitFor(25*time.Second, func() bool {
		raw, _ := os.ReadFile(filepath.Join(c.f.root, "bridge-pid"))
		return len(raw) > 0 && string(raw) != string(oldRaw) && c.f.member(c.operator, c.member).Presence != "offline"
	}, "native resumed same root with new real MCP child")
	for _, keys := range [][]string{{"send-keys", "-t", "owned:0.0", "-l", "Owned restart initialization. Reply with the fixed response and use no tools."}, {"send-keys", "-t", "owned:0.0", "Enter"}} {
		time.Sleep(250 * time.Millisecond)
		cmd := exec.Command("tmux", append([]string{"-S", c.mux}, keys...)...)
		cmd.Env = c.env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("native resumed terminal input %v %s", err, out)
		}
	}
	c.f.waitFor(25*time.Second, func() bool { return c.hookCount("Stop") > before }, "resumed native Stop makes route idle")
}
func TestIntegrationClaudeOwnRecoversAfterConnectorLoss(t *testing.T) {
	c := newOwnClaude(t, "socket", "5000")
	f := c.f
	a := f.post(f.sender(), f.channelID(c.operator), c.member, "cl-reset-waiting", nil)
	if len(c.prompts()) != 0 {
		t.Fatal("restart fixture missed waiting phase")
	}
	restartOwnClaude(t, c)
	f.waitFor(12*time.Second, func() bool { return len(c.prompts()) == 1 }, "waiting mail reaches actual resumed root hook")
	if strings.Count(c.prompts()[0].Prompt, a.ID) != 1 {
		t.Fatal("waiting mail missing/duplicated after native resume")
	}
	f.waitFor(5*time.Second, func() bool { return c.seen(a.ID) }, "resumed native hook then Seen/noack")
	time.Sleep(time.Second)
	if len(c.prompts()) != 1 {
		t.Fatal("duplicate native waiting delivery")
	}
	t.Log("actual MCP killed waiting, native process resumed only own UUID/member, one prompt-bearing receipt then Seen/noack")
}
func TestIntegrationClaudeOwnRefusedHandoverDoesNotMarkSeen(t *testing.T) {
	c := newOwnClaude(t, "socket", "0")
	f := c.f
	if err := os.WriteFile(filepath.Join(f.root, "hold-result"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	a := f.post(f.sender(), f.channelID(c.operator), c.member, "cl-uncertain-inflight", nil)
	f.waitFor(5*time.Second, func() bool { return len(c.prompts()) == 1 }, "actual first native hook withheld from core")
	first := c.prompts()[0]
	if c.seen(a.ID) {
		t.Fatal("withheld native receipt marked Seen")
	}
	restartOwnClaude(t, c)
	f.waitFor(10*time.Second, func() bool { return len(c.prompts()) == 2 }, "uncertain mail re-render reaches actual resumed native hook")
	next := c.prompts()[1]
	header := func(s string) string { v, _, _ := strings.Cut(s, "\n"); return v }
	if header(first.Prompt) == header(next.Prompt) || strings.Count(next.Prompt, a.ID) != 1 {
		t.Fatalf("native ReplayNewID mismatch %q -> %q", header(first.Prompt), header(next.Prompt))
	}
	f.waitFor(5*time.Second, func() bool { return c.seen(a.ID) }, "new native root receipt then Seen/noack")
	time.Sleep(time.Second)
	if len(c.prompts()) != 2 {
		t.Fatal("extra native uncertain replay")
	}
	t.Log("actual hook lost across MCP kill/native resume, new batch bypasses duplicate-drop guard; matching new hook then Seen/noack")
}
func TestIntegrationClaudeOwnMissingHook60s(t *testing.T) {
	c := newOwnClaude(t, "socket", "0")
	f := c.f
	if err := os.WriteFile(filepath.Join(f.root, "drop-next"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	a := f.post(f.sender(), f.channelID(c.operator), c.member, "cl-60s-missing-hook", nil)
	f.waitFor(5*time.Second, func() bool { return len(c.prompts()) == 1 }, "actual first native hook dropped at transport")
	first := c.prompts()[0]
	until := time.Unix(0, first.At).Add(58 * time.Second)
	for time.Now().Before(until) {
		if c.seen(a.ID) || len(c.prompts()) != 1 {
			t.Fatal("native missing hook accepted or replayed before60s")
		}
		time.Sleep(200 * time.Millisecond)
	}
	f.waitFor(10*time.Second, func() bool { return len(c.prompts()) == 2 }, "native missing-hook timeout replays a different prompt")
	next := c.prompts()[1]
	elapsed := time.Duration(next.At - first.At)
	if elapsed < 59*time.Second || elapsed > 63*time.Second || strings.Count(next.Prompt, a.ID) != 1 || strings.Split(first.Prompt, "\n")[0] == strings.Split(next.Prompt, "\n")[0] {
		t.Fatalf("native60s/new-ID replay delay%s", elapsed)
	}
	f.waitFor(5*time.Second, func() bool { return c.seen(a.ID) }, "replayed native root hook then Seen/noack")
	t.Logf("missing actual native hook: mail in flight/unseen through58s; new batch reaches real native hook after%s (duplicate-drop guard), then Seen/noack", elapsed)
}
