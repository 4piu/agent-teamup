//go:build acceptance

package followup

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pelletier/go-toml/v2"
)

// R-19/FUC-3e: the real native app calls its real MCP child and receives
// the refusal as a tool result. Only inference is replaced by a loopback
// provider. The provider selects an advertised read-only tool; it does not
// fabricate an MCP result, thread metadata or a connector response.
func TestIntegrationProtocolCodexNativeConsumer(t *testing.T) {
	for _, direction := range []struct{ name, flags, sentence string }{
		{"room_newer", "-X github.com/4piu/agent-teamup/internal/connectorprotocol.minConnectorProtocol=2", updateSentence},
		{"client_newer", "-X github.com/4piu/agent-teamup/internal/connectorprotocol.minRoomProtocol=2", newerRoomSentence},
	} {
		t.Run(direction.name, func(t *testing.T) {
			f := newFixtureWithBuild(t, direction.flags)
			f.up()
			var mu sync.Mutex
			var requests [][]byte
			var requestedTool string
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(io.LimitReader(r.Body, 4<<20))
				mu.Lock()
				requests = append(requests, append([]byte(nil), body...))
				n := len(requests)
				mu.Unlock()
				_ = os.WriteFile(filepath.Join(f.root, fmt.Sprintf("provider-request-%d.json", n)), body, 0600)
				if !strings.HasSuffix(r.URL.Path, "/responses") || n > 4 {
					http.Error(w, "owned provider request bound", 400)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				if n == 2 {
					var request struct {
						Tools []struct{ Type, Name string }
						Input []struct {
							Type  string
							Tools []struct {
								Type, Name string
								Tools      []struct{ Type, Name string }
							}
						}
					}
					_ = json.Unmarshal(body, &request)
					tool := ""
					codeMode := false
					for _, value := range request.Tools {
						if value.Type == "function" && strings.HasSuffix(value.Name, "room_snapshot") {
							tool = value.Name
						}
					}
					for _, input := range request.Input {
						if input.Type != "additional_tools" {
							continue
						}
						for _, value := range input.Tools {
							if value.Type == "function" && strings.HasSuffix(value.Name, "room_snapshot") {
								tool = value.Name
							}
							for _, nested := range value.Tools {
								if value.Name == "functions" && nested.Type == "custom" && nested.Name == "exec" {
									codeMode = true
								}
							}
						}
					}
					mu.Lock()
					requestedTool = tool
					if codeMode {
						requestedTool = "functions.exec -> owned_protocol.room_snapshot"
					}
					mu.Unlock()
					if tool == "" && !codeMode {
						return // The test reports the saved advertised tool set.
					}
					item := map[string]any{"id": "fc_owned_protocol", "type": "function_call", "status": "completed", "call_id": "call_owned_protocol", "name": tool, "arguments": "{}"}
					if codeMode {
						item = map[string]any{"id": "fc_owned_protocol", "type": "custom_tool_call", "status": "completed", "call_id": "call_owned_protocol", "name": "exec", "namespace": "functions", "input": `const entry = ALL_TOOLS.find(x => x.name.includes("owned_protocol") && x.name.endsWith("room_snapshot")); if (!entry) throw Error("Owned protocol tool unavailable"); text(await tools[entry.name]({}));`}
						for _, event := range []any{
							map[string]any{"type": "response.created", "response": map[string]any{"id": "resp_protocol_call", "status": "in_progress", "output": []any{}}},
							map[string]any{"type": "response.output_item.added", "output_index": 0, "item": item},
							map[string]any{"type": "response.output_item.done", "output_index": 0, "item": item},
							map[string]any{"type": "response.completed", "response": map[string]any{"id": "resp_protocol_call", "status": "completed", "output": []any{item}, "usage": map[string]int{"input_tokens": 1, "output_tokens": 1, "total_tokens": 2}}},
						} {
							raw, _ := json.Marshal(event)
							_, _ = fmt.Fprintf(w, "data: %s\n\n", raw)
						}
						return
					}
					for _, event := range []any{
						map[string]any{"type": "response.created", "response": map[string]any{"id": "resp_protocol_call", "status": "in_progress", "output": []any{}}},
						map[string]any{"type": "response.output_item.added", "output_index": 0, "item": map[string]any{"id": "fc_owned_protocol", "type": "function_call", "status": "in_progress", "call_id": "call_owned_protocol", "name": tool, "arguments": ""}},
						map[string]any{"type": "response.function_call_arguments.delta", "item_id": "fc_owned_protocol", "output_index": 0, "delta": "{}"},
						map[string]any{"type": "response.function_call_arguments.done", "item_id": "fc_owned_protocol", "output_index": 0, "arguments": "{}"},
						map[string]any{"type": "response.output_item.done", "output_index": 0, "item": item},
						map[string]any{"type": "response.completed", "response": map[string]any{"id": "resp_protocol_call", "status": "completed", "output": []any{item}, "usage": map[string]int{"input_tokens": 1, "output_tokens": 1, "total_tokens": 2}}},
					} {
						raw, _ := json.Marshal(event)
						_, _ = fmt.Fprintf(w, "data: %s\n\n", raw)
					}
					return
				}
				for _, event := range []string{
					`{"type":"response.created","response":{"id":"resp_owned_text","status":"in_progress","output":[]}}`,
					`{"type":"response.output_item.added","output_index":0,"item":{"id":"msg_owned_text","type":"message","status":"in_progress","role":"assistant","content":[]}}`,
					`{"type":"response.output_item.done","output_index":0,"item":{"id":"msg_owned_text","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"Owned protocol probe complete.","annotations":[]}]}}`,
					`{"type":"response.completed","response":{"id":"resp_owned_text","status":"completed","output":[{"id":"msg_owned_text","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"Owned protocol probe complete.","annotations":[]}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
				} {
					_, _ = fmt.Fprintf(w, "data: %s\n\n", event)
				}
			}))
			t.Cleanup(provider.Close)
			var config struct {
				MCP map[string]any `toml:"mcp_servers"`
			}
			if err := toml.Unmarshal(mustReadOwnFile(t, "/home/foo/.codex/config.toml"), &config); err != nil {
				t.Fatal(err)
			}
			args := []string{"app-server", "--listen", "stdio://"}
			for name := range config.MCP {
				args = append(args, "-c", "mcp_servers."+name+".enabled=false")
			}
			bridgeEnv := map[string]string{"CODEX_HOME": "/home/foo/.codex"}
			for _, entry := range f.env {
				key, value, _ := strings.Cut(entry, "=")
				if key == "HOME" || key == "TMPDIR" || strings.HasPrefix(key, "XDG_") {
					bridgeEnv[key] = value
				}
			}
			// Configure only this scratch connector in this process.
			serverTOML := "{command=" + strconvQuote(f.executable()) + ",args=[\"connector\",\"codex\",\"mcp\",\"--codex-bin\",\"/home/foo/.local/bin/codex\",\"--expected-room-id\"," + strconvQuote(f.projectID()) + "],env={"
			separator := ""
			for key, value := range bridgeEnv {
				serverTOML += separator + key + "=" + strconvQuote(value)
				separator = ","
			}
			serverTOML += "},tools.room_snapshot.approval_mode=\"approve\"}"
			args = append(args, "-c", "mcp_servers.owned_protocol="+serverTOML, "-c", `model_provider="owned_protocol"`, "-c", `model="gpt-5.6-luna"`, "-c", `model_providers.owned_protocol={name="Owned loopback",base_url="`+provider.URL+`/v1",env_key="OWNED_PROTOCOL_API_KEY",wire_api="responses",requires_openai_auth=false}`, "-c", `approval_policy="never"`, "-c", `sandbox_mode="read-only"`, "-c", "projects."+strconvQuote(f.project)+`.trust_level="trusted"`)
			c := &ownCodexNative{ownOC: &ownOC{f: f}, frames: make(chan map[string]any, 1024)}
			c.native = exec.Command("/home/foo/.local/bin/codex", args...)
			c.native.Dir = f.project
			for _, entry := range os.Environ() {
				key, _, _ := strings.Cut(entry, "=")
				if !strings.HasPrefix(key, "TEAMUP_") && !strings.HasPrefix(key, "CODEX_") && !strings.HasPrefix(key, "OPENAI_") {
					c.native.Env = append(c.native.Env, entry)
				}
			}
			c.native.Env = append(c.native.Env, "CODEX_HOME=/home/foo/.codex", "OWNED_PROTOCOL_API_KEY=owned-loopback-only")
			var err error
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
					var frame map[string]any
					if json.Unmarshal(raw, &frame) == nil {
						c.frames <- frame
					}
				}
			}()
			t.Cleanup(func() {
				if c.session != "" {
					c.rpc("thread/archive", map[string]any{"threadId": c.session})
					c.rpc("thread/delete", map[string]any{"threadId": c.session})
				}
				_ = c.in.Close()
				_ = c.native.Process.Kill()
				_ = c.native.Wait()
				_ = trace.Close()
				_ = stderr.Close()
			})
			c.rpc("initialize", map[string]any{"clientInfo": map[string]any{"name": "owned-protocol-consumer", "version": "1"}, "capabilities": map[string]any{"experimentalApi": true}})
			_, _ = c.in.Write([]byte("{\"method\":\"initialized\",\"params\":{}}\n"))
			result := c.rpc("thread/start", map[string]any{"cwd": f.project, "ephemeral": false, "model": "gpt-5.6-luna", "modelProvider": "owned_protocol", "approvalPolicy": "never", "sandbox": "read-only", "baseInstructions": "Run only the provided read-only Teamup tool when requested."})
			thread, _ := result["thread"].(map[string]any)
			c.session, _ = thread["id"].(string)
			if c.session == "" {
				t.Fatal("native root ID missing")
			}
			_ = os.WriteFile(filepath.Join(f.root, "owned-native-thread.json"), []byte(strconvQuote(c.session)), 0600)
			c.rpc("turn/start", map[string]any{"threadId": c.session, "input": []any{map[string]any{"type": "text", "text": "Initialize the owned protocol probe."}}})
			f.waitFor(15*time.Second, func() bool {
				raw, _ := os.ReadFile(filepath.Join(f.root, "native-events.jsonl"))
				return strings.Contains(string(raw), `"method":"turn/completed"`)
			}, "native first turn completes and persists its root metadata")
			joined := f.do("POST", "/v1/sessions/agent:join", "", map[string]any{"connector_protocol": 2, "adapter_id": "teamup.codex", "adapter_version": "1", "subject_namespace": "codex", "subject_value": c.session, "display_name": "Owned protocol native Codex", "description": "Protocol refusal probe", "idempotency_key": "native-protocol-enroll"})
			if joined.Status != 200 {
				t.Fatalf("deliberate enrollment: %d %s", joined.Status, joined.Body)
			}
			c.rpc("turn/start", map[string]any{"threadId": c.session, "input": []any{map[string]any{"type": "text", "text": "Run the advertised Teamup room_snapshot once."}}})
			f.waitFor(20*time.Second, func() bool {
				mu.Lock()
				defer mu.Unlock()
				return len(requests) >= 3
			}, "actual native app forwards its MCP tool result to the loopback provider")
			mu.Lock()
			body := append([]byte(nil), requests[2]...)
			tool := requestedTool
			mu.Unlock()
			var final struct {
				Input []struct {
					Type   string
					Output json.RawMessage
				}
			}
			if err := json.Unmarshal(body, &final); err != nil {
				t.Fatal(err)
			}
			found := false
			for _, item := range final.Input {
				if (item.Type == "function_call_output" || item.Type == "custom_tool_call_output") && strings.Contains(string(item.Output), direction.sentence) {
					found = true
				}
			}
			if !found {
				t.Fatalf("native %s consumer did not receive exact refusal in its tool output; advertised selected tool=%q; saved provider-request-3.json", direction.name, tool)
			}
			t.Logf("actual native Codex root %s called %s; native tool output contains %q; loopback only, zero real model calls", c.session, tool, direction.sentence)
		})
	}
}

// The actual Claude client owns MCP initialization, call and result handling.
// Its trust choice is user-scope state, so it uses the same disposable-profile
// exception as the native Claude delivery cases, with a copied credential.
func TestIntegrationProtocolClaudeNativeConsumer(t *testing.T) {
	for _, direction := range []struct{ name, flags, sentence string }{
		{"room_newer", "-X github.com/4piu/agent-teamup/internal/connectorprotocol.minConnectorProtocol=2", updateSentence},
		{"client_newer", "-X github.com/4piu/agent-teamup/internal/connectorprotocol.minRoomProtocol=2", newerRoomSentence},
	} {
		t.Run(direction.name, func(t *testing.T) {
			f := newFixtureWithBuild(t, direction.flags)
			f.up()
			installProtocolConsumer(t, f, "claude")
			var random [16]byte
			if _, err := rand.Read(random[:]); err != nil {
				t.Fatal(err)
			}
			subject := fmt.Sprintf("%x-%x-%x-%x-%x", random[:4], random[4:6], random[6:8], random[8:10], random[10:])
			joined := f.do("POST", "/v1/sessions/agent:join", "", map[string]any{"connector_protocol": 2, "adapter_id": "teamup.claude", "adapter_version": "1", "subject_namespace": "claude", "subject_value": subject, "display_name": "Owned protocol native Claude", "description": "Protocol refusal probe", "idempotency_key": "native-protocol-enroll"})
			if joined.Status != 200 {
				t.Fatalf("deliberate enrollment: %d %s", joined.Status, joined.Body)
			}
			var mu sync.Mutex
			var requests [][]byte
			var toolName string
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(io.LimitReader(r.Body, 4<<20))
				if strings.HasSuffix(r.URL.Path, "/count_tokens") {
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, `{"input_tokens":1}`)
					return
				}
				mu.Lock()
				requests = append(requests, append([]byte(nil), body...))
				n := len(requests)
				mu.Unlock()
				_ = os.WriteFile(filepath.Join(f.root, fmt.Sprintf("provider-request-%d.json", n)), body, 0600)
				if !strings.HasSuffix(r.URL.Path, "/messages") || n > 4 {
					http.Error(w, "owned provider request bound", 400)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				send := func(kind string, value any) {
					raw, _ := json.Marshal(value)
					_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, raw)
				}
				send("message_start", map[string]any{"type": "message_start", "message": map[string]any{"id": "msg_owned_protocol", "type": "message", "role": "assistant", "model": "claude-haiku-4-5-20251001", "content": []any{}, "stop_reason": nil, "stop_sequence": nil, "usage": map[string]int{"input_tokens": 1, "output_tokens": 0}}})
				if n == 1 {
					var request struct{ Tools []struct{ Name string } }
					_ = json.Unmarshal(body, &request)
					mu.Lock()
					for _, tool := range request.Tools {
						if strings.HasSuffix(tool.Name, "room_snapshot") {
							toolName = tool.Name
						}
					}
					name := toolName
					mu.Unlock()
					if name == "" {
						return
					}
					send("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "tool_use", "id": "tool_owned_protocol", "name": name, "input": map[string]any{}}})
					arguments, _ := json.Marshal(map[string]string{"session_id": subject})
					send("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "input_json_delta", "partial_json": string(arguments)}})
				} else {
					send("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
					send("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": "Owned protocol probe complete."}})
				}
				send("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
				reason := "end_turn"
				if n == 1 {
					reason = "tool_use"
				}
				send("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": reason, "stop_sequence": nil}, "usage": map[string]int{"output_tokens": 1}})
				send("message_stop", map[string]any{"type": "message_stop"})
			}))
			t.Cleanup(provider.Close)
			home := filepath.Join(f.root, "native-home")
			config := filepath.Join(home, ".claude")
			if err := os.MkdirAll(config, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(config, ".credentials.json"), mustReadOwnFile(t, filepath.Join(os.Getenv("HOME"), ".claude", ".credentials.json")), 0600); err != nil {
				t.Fatal(err)
			}
			profile, _ := json.Marshal(map[string]any{"hasCompletedOnboarding": true, "theme": "dark", "numStartups": 1, "customApiKeyResponses": map[string]any{"approved": []string{"owned-loopback-only"}, "rejected": []string{}}, "projects": map[string]any{f.project: map[string]any{"hasTrustDialogAccepted": true, "hasCompletedProjectOnboarding": true}}})
			if err := os.WriteFile(filepath.Join(config, ".claude.json"), profile, 0600); err != nil {
				t.Fatal(err)
			}
			settingsPath := filepath.Join(f.project, ".claude", "settings.json")
			var settings map[string]any
			if err := json.Unmarshal(mustReadOwnFile(t, settingsPath), &settings); err != nil {
				t.Fatal(err)
			}
			settings["skipDangerousModePermissionPrompt"] = true
			raw, _ := json.Marshal(settings)
			if err := os.WriteFile(settingsPath, raw, 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, "/usr/bin/claude", "--print", "--session-id", subject, "--model", "haiku", "--effort", "low", "--dangerously-skip-permissions", "--no-chrome", "--setting-sources", "project", "--strict-mcp-config", "--mcp-config", filepath.Join(f.project, ".mcp.json"), "--settings", settingsPath, "--tools", "", "--verbose", "--output-format", "stream-json", "Run the advertised Teamup room_snapshot once.")
			cmd.Dir = f.project
			for _, entry := range os.Environ() {
				key, _, _ := strings.Cut(entry, "=")
				if key == "HOME" || key == "PWD" || key == "TMPDIR" || key == "CLAUDE_CONFIG_DIR" || strings.HasPrefix(key, "XDG_") || strings.HasPrefix(key, "TEAMUP_") || strings.HasPrefix(key, "CLAUDE_CODE_") || strings.HasPrefix(key, "ANTHROPIC_") || strings.HasPrefix(key, "TMUX") {
					continue
				}
				cmd.Env = append(cmd.Env, entry)
			}
			cmd.Env = append(cmd.Env, "HOME="+home, "CLAUDE_CONFIG_DIR="+config, "PWD="+f.project, "TMPDIR="+f.root, "XDG_CONFIG_HOME="+filepath.Join(home, ".config"), "XDG_DATA_HOME="+filepath.Join(home, ".local/share"), "XDG_STATE_HOME="+filepath.Join(home, ".local/state"), "XDG_RUNTIME_DIR="+filepath.Join(f.root, "run"), "ANTHROPIC_API_KEY=owned-loopback-only", "ANTHROPIC_BASE_URL="+provider.URL, "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "DISABLE_AUTOUPDATER=1")
			output, err := cmd.CombinedOutput()
			_ = os.WriteFile(filepath.Join(f.root, "native-output.jsonl"), output, 0600)
			if err != nil {
				t.Fatalf("actual native Claude: %v; saved native-output.jsonl", err)
			}
			mu.Lock()
			saved := append([][]byte(nil), requests...)
			name := toolName
			mu.Unlock()
			found := false
			for _, body := range saved {
				var request struct {
					Messages []struct {
						Content json.RawMessage
					}
				}
				if json.Unmarshal(body, &request) != nil {
					continue
				}
				for _, message := range request.Messages {
					var blocks []struct {
						Type    string
						Content json.RawMessage
					}
					if json.Unmarshal(message.Content, &blocks) != nil {
						continue
					}
					for _, block := range blocks {
						if block.Type == "tool_result" && strings.Contains(string(block.Content), direction.sentence) {
							found = true
						}
					}
				}
			}
			if !found {
				t.Fatalf("native %s consumer did not receive exact refusal in tool_result; advertised tool=%q; provider requests saved", direction.name, name)
			}
			t.Logf("actual native Claude root %s called %s; native tool_result contains %q; loopback only, zero real model calls", subject, name, direction.sentence)
		})
	}
}

func installProtocolConsumer(t *testing.T, f *fixture, app string) {
	t.Helper()
	// A stable external manager launcher delegates unchanged argv to the exact
	// selected scratch core. Nothing in the generated consumer is rewritten.
	manager := filepath.Join(f.root, "protocol-manager")
	proxy := "#!/usr/bin/python3\nimport os,sys\nos.execv(" + strconvQuote(f.selectedCore()) + ",[" + strconvQuote(f.selectedCore()) + ",*sys.argv[1:]])\n"
	if err := os.WriteFile(manager, []byte(proxy), 0700); err != nil {
		t.Fatal(err)
	}
	before := f.env
	f.env = append(append([]string{}, before...), "TEAMUP_MANAGER_EXECUTABLE="+manager)
	f.must("connector", app, "install")
	f.env = before
}

// R-19: run the installed, unmodified JavaScript consumers against the real
// bridge and room. SDK/context peers supply only the native plugin interface;
// they never fabricate bridge replies. These are generated-consumer tests,
// distinct from the native application delivery and MCP cases above.
func TestIntegrationProtocolGeneratedConsumers(t *testing.T) {
	for _, direction := range []struct{ name, flags, sentence string }{
		{"room_newer", "-X github.com/4piu/agent-teamup/internal/connectorprotocol.minConnectorProtocol=2", updateSentence},
		{"client_newer", "-X github.com/4piu/agent-teamup/internal/connectorprotocol.minRoomProtocol=2", newerRoomSentence},
	} {
		for _, app := range []string{"opencode", "copilot"} {
			t.Run(direction.name+"/"+app, func(t *testing.T) {
				f := newFixtureWithBuild(t, direction.flags)
				f.up()
				installProtocolConsumer(t, f, app)
				subject := "ses_protocolconsumer0000000001"
				if app == "copilot" {
					subject = "b9cf923b-d802-40fa-8426-841529038455"
				}
				joined := f.do("POST", "/v1/sessions/agent:join", "", map[string]any{"connector_protocol": 2, "adapter_id": "teamup." + app, "adapter_version": "1", "subject_namespace": app, "subject_value": subject, "display_name": "Owned generated protocol consumer", "description": "Protocol refusal probe", "idempotency_key": "generated-protocol-enroll"})
				if joined.Status != 200 {
					t.Fatalf("deliberate enrollment: %d %s", joined.Status, joined.Body)
				}
				var script, path string
				if app == "opencode" {
					if err := os.WriteFile(filepath.Join(f.project, "package.json"), []byte(`{"type":"module"}`), 0600); err != nil {
						t.Fatal(err)
					}
					script = `import fs from 'node:fs';
import {pathToFileURL} from 'node:url';
const [project,id]=process.argv.slice(2),tools=new Map();
const ctx={location:{project:{canonical:project}},session:{get:async({sessionID})=>({id:sessionID}),hook:async()=>({dispose:async()=>{}}),prompt:async()=>{throw Error('unexpected native prompt');}},event:{subscribe:({signal})=>({async *[Symbol.asyncIterator](){await new Promise(resolve=>signal.addEventListener('abort',resolve,{once:true}));}})},tool:{transform:async callback=>{callback({namespace:()=>{},add:tool=>tools.set(tool.name,tool)});return{dispose:async()=>{}};}}};
const plugin=(await import(pathToFileURL(project+'/.opencode/plugins/teamup.js').href)).default;
const unload=await plugin.setup(ctx);
try{const value=await tools.get('room_snapshot').execute({},{sessionID:id,signal:new AbortController().signal});console.log(JSON.stringify({error:false,value}));}
catch(error){console.log(JSON.stringify({error:true,text:error.message}));}
finally{await unload();}
`
					path = filepath.Join(f.root, "generated-consumer.mjs")
				} else {
					module := filepath.Join(f.project, "node_modules", "@github", "copilot-sdk")
					if err := os.MkdirAll(module, 0700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(module, "package.json"), []byte(`{"type":"module","exports":{"./extension":"./extension.mjs"}}`), 0600); err != nil {
						t.Fatal(err)
					}
					script = `export async function joinSession(options){
const listeners=new Map(),id=process.env.OWNED_PROTOCOL_SUBJECT;
const session={sessionId:id,log:async message=>console.error(message),on:(name,callback)=>{listeners.set(name,callback);return()=>listeners.delete(name);},send:async()=>{throw Error('unexpected native prompt');}};
setTimeout(async()=>{try{
const name='teamup_room_snapshot',invocation={sessionId:id,toolName:name,toolCallId:'owned_protocol_snapshot'};
let permit;const end=Date.now()+10000;
do{permit=await options.hooks.onPreToolUse({sessionId:id,toolName:name},invocation);if(permit?.permissionDecision==='allow')break;await new Promise(resolve=>setTimeout(resolve,20));}while(Date.now()<end);
if(permit?.permissionDecision!=='allow')throw Error('root-session permit unavailable');
const value=await options.tools.find(tool=>tool.name===name).handler({},invocation);console.log(JSON.stringify({error:false,value}));
}catch(error){console.log(JSON.stringify({error:true,text:error.message}));}finally{listeners.get('session.shutdown')?.();}},20);
return session;}
`
					path = filepath.Join(module, "extension.mjs")
				}
				if err := os.WriteFile(path, []byte(script), 0600); err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				args := []string{path, f.project, subject}
				if app == "copilot" {
					args = []string{filepath.Join(f.project, ".github", "extensions", "teamup", "extension.mjs")}
				}
				cmd := exec.CommandContext(ctx, "node", args...)
				cmd.Dir = f.project
				cmd.Env = append(append([]string{}, f.env...), "OWNED_PROTOCOL_SUBJECT="+subject)
				output, err := cmd.CombinedOutput()
				_ = os.WriteFile(filepath.Join(f.root, "generated-consumer.log"), output, 0600)
				if err != nil {
					t.Fatalf("generated %s consumer: %v; output=%s", app, err, output)
				}
				found := false
				for _, line := range strings.Split(string(output), "\n") {
					var result struct {
						Error bool
						Text  string
					}
					if json.Unmarshal([]byte(line), &result) == nil && result.Error && strings.Contains(result.Text, direction.sentence) {
						found = true
					}
				}
				if !found {
					t.Fatalf("generated %s %s did not expose exact refusal: %s", app, direction.name, output)
				}
				t.Logf("installed unmodified %s consumer exposes %q; actual bridge/room, controlled native context", app, direction.sentence)
			})
		}
	}
}
