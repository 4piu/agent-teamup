//go:build acceptance

// fake-claude stands in for `claude --print --input-format stream-json
// --output-format stream-json` for the P6-1 host cases (host.md §9). It
// records each launch (argv, the TEAMUP_MANAGED_* environment, folder) under
// records/ beside its executable; answers list_models, get_settings and
// apply_flag_settings; starts the --mcp-config server as an MCP client, as
// Claude Code does; emits system init with its session ID, and an assistant
// and a result frame per user frame (each user frame is also kept whole in
// records/user-<time>.json); creates its transcript file so a second
// Start resumes. No model is called.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var busyRE = regexp.MustCompile(`\(BUSY(\d+)\)`)

var out = json.NewEncoder(os.Stdout)
var outMu sync.Mutex

func emit(v any) {
	outMu.Lock()
	defer outMu.Unlock()
	_ = out.Encode(v)
}

func flag(args []string, name string) (string, bool) {
	for i, a := range args {
		if a == name && i+1 < len(args) {
			return args[i+1], true
		}
	}
	return "", false
}

func main() {
	args := os.Args[1:]
	self, _ := os.Executable()
	records := filepath.Join(filepath.Dir(self), "records")
	_ = os.MkdirAll(records, 0o700)
	cwd, _ := os.Getwd()
	env := map[string]string{}
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "TEAMUP_MANAGED_") {
			k, v, _ := strings.Cut(kv, "=")
			env[k] = v
		}
	}
	rec, _ := json.Marshal(map[string]any{"args": args, "env": env, "cwd": cwd, "pid": os.Getpid(), "at": time.Now().UTC().Format(time.RFC3339Nano)})
	_ = os.WriteFile(filepath.Join(records, fmt.Sprintf("launch-%d-%d.json", time.Now().UnixNano(), os.Getpid())), rec, 0o600)

	model, effort := "sonnet", "medium"
	if m, ok := flag(args, "--model"); ok {
		model = m
	}
	if e, ok := flag(args, "--effort"); ok {
		effort = e
	}
	session, _ := flag(args, "--session-id")
	if r, ok := flag(args, "--resume"); ok {
		session = r
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if cfg, ok := flag(args, "--mcp-config"); ok {
		var doc struct {
			MCPServers map[string]struct {
				Command string   `json:"command"`
				Args    []string `json:"args"`
			} `json:"mcpServers"`
		}
		if json.Unmarshal([]byte(cfg), &doc) == nil {
			for _, server := range doc.MCPServers {
				cmd := exec.CommandContext(ctx, server.Command, server.Args...)
				cmd.Env = os.Environ()
				cmd.Stderr = os.Stderr
				client := mcp.NewClient(&mcp.Implementation{Name: "fake-claude", Version: "1"}, nil)
				if s, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil); err == nil {
					defer s.Close()
					go serveCalls(ctx, s, records)
					// LINKLOST A-5: records/connector-ttl-ms makes the app end its own
					// connector that many milliseconds after it attached; records/app-ttl-ms
					// ends the app itself that long after it attached.
					if ms := ttlMs(filepath.Join(records, "connector-ttl-ms")); ms > 0 {
						go func(p *os.Process) {
							time.Sleep(time.Duration(ms) * time.Millisecond)
							_ = p.Kill()
						}(cmd.Process)
					}
					if ms := ttlMs(filepath.Join(records, "app-ttl-ms")); ms > 0 {
						go func() {
							time.Sleep(time.Duration(ms) * time.Millisecond)
							os.Exit(1)
						}()
					}
				} else {
					fmt.Fprintln(os.Stderr, "fake-claude: MCP server:", err)
				}
			}
		}
	}
	if session != "" {
		home := os.Getenv("CLAUDE_CONFIG_DIR")
		if home == "" {
			h, _ := os.UserHomeDir()
			home = filepath.Join(h, ".claude")
		}
		slug := regexp.MustCompile(`[^A-Za-z0-9]`).ReplaceAllString(cwd, "-")
		dir := filepath.Join(home, "projects", slug)
		_ = os.MkdirAll(dir, 0o700)
		transcript := filepath.Join(dir, session+".jsonl")
		if _, err := os.Stat(transcript); err != nil {
			line, _ := json.Marshal(map[string]any{"type": "user", "cwd": cwd, "sessionId": session, "message": map[string]any{"role": "user", "content": "fixture"}})
			_ = os.WriteFile(transcript, append(line, '\n'), 0o600)
		}
		emit(map[string]any{"type": "system", "subtype": "init", "session_id": session, "model": model, "cwd": cwd, "tools": []string{}})
	}
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 1<<16), 1<<20)
	for scanner.Scan() {
		var frame struct {
			Type      string          `json:"type"`
			RequestID string          `json:"request_id"`
			Request   json.RawMessage `json:"request"`
			UUID      string          `json:"uuid"`
		}
		if json.Unmarshal(scanner.Bytes(), &frame) != nil {
			continue
		}
		switch frame.Type {
		case "control_request":
			var req struct {
				Subtype  string `json:"subtype"`
				Settings struct {
					Model       *string `json:"model"`
					EffortLevel *string `json:"effortLevel"`
				} `json:"settings"`
			}
			_ = json.Unmarshal(frame.Request, &req)
			var resp any
			switch req.Subtype {
			case "list_models":
				resp = map[string]any{"models": []map[string]any{
					{"value": "sonnet", "resolvedModel": "claude-sonnet-5-5", "displayName": "Sonnet", "supportsEffort": true, "supportedEffortLevels": []string{"low", "medium", "high"}},
					{"value": "haiku", "resolvedModel": "claude-haiku-5-5", "displayName": "Haiku", "supportsEffort": false, "supportedEffortLevels": []string{}},
				}}
			case "get_settings":
				applied := map[string]any{"model": model, "effort": effort}
				if model == "haiku" {
					applied["effort"] = nil
				}
				resp = map[string]any{"effective": map[string]any{}, "sources": []any{}, "applied": applied}
			case "apply_flag_settings":
				if req.Settings.Model != nil {
					model = *req.Settings.Model
				}
				if req.Settings.EffortLevel != nil {
					effort = *req.Settings.EffortLevel
				}
			}
			response := map[string]any{"subtype": "success", "request_id": frame.RequestID}
			if resp != nil {
				response["response"] = resp
			}
			emit(map[string]any{"type": "control_response", "response": response})
		case "user":
			// Each landed user frame, whole, for a case to read byte for byte.
			_ = os.WriteFile(filepath.Join(records, fmt.Sprintf("user-%d.json", time.Now().UnixNano())), append([]byte(nil), scanner.Bytes()...), 0o600)
			// LINKLOST A-2: while records/hold exists the app has accepted the frame
			// but hasn't taken it into a turn (the host's landing stays queued).
			for {
				if _, err := os.Stat(filepath.Join(records, "hold")); err != nil {
					break
				}
				time.Sleep(50 * time.Millisecond)
			}
			// Claude says it took the prompt into a turn (the host's Seen evidence, SEEN-1).
			emit(map[string]any{"type": "command_lifecycle", "state": "started", "command_uuid": frame.UUID, "session_id": session})
			// A frame carrying (BUSY<n>) keeps the turn open for n seconds, then
			// records that the turn finished (records/turn-done-<n>.json); the model
			// makes no Teamup call meanwhile (LINKLOST A-3, IDLEHOLD A-3).
			if m := busyRE.FindStringSubmatch(scanner.Text()); m != nil {
				seconds, _ := strconv.Atoi(m[1])
				time.Sleep(time.Duration(seconds) * time.Second)
				_ = os.WriteFile(filepath.Join(records, fmt.Sprintf("turn-done-%d.json", time.Now().UnixNano())), []byte(`{"turn":"BUSY`+m[1]+`"}`), 0o600)
			}
			// IDLEHOLD A-4: a frame carrying (AUTHFAIL) ends the turn with the native
			// authentication failure the host classifies as needs_you (D-R24).
			if strings.Contains(scanner.Text(), "(AUTHFAIL)") {
				emit(map[string]any{"type": "assistant", "session_id": session, "error": "authentication_failed", "message": map[string]any{"role": "assistant", "content": []map[string]any{{"type": "text", "text": "Please run /login"}}}})
				emit(map[string]any{"type": "result", "subtype": "error", "is_error": true, "result": "Please run /login", "session_id": session, "user_message_uuid": frame.UUID})
				continue
			}
			emit(map[string]any{"type": "assistant", "session_id": session, "message": map[string]any{"role": "assistant", "content": []map[string]any{{"type": "text", "text": "ok"}}}})
			emit(map[string]any{"type": "result", "subtype": "success", "is_error": false, "result": "ok", "session_id": session, "user_message_uuid": frame.UUID})
		}
	}
}

// serveCalls lets a test call a tool of this app's MCP server the way the model
// would: a file records/call-<id>.req holding {"tool","args"} is answered with
// records/call-<id>.res holding {"text","is_error","took_ms","error"}. No model.
func serveCalls(ctx context.Context, session *mcp.ClientSession, records string) {
	for ctx.Err() == nil {
		time.Sleep(200 * time.Millisecond)
		requests, _ := filepath.Glob(filepath.Join(records, "call-*.req"))
		for _, name := range requests {
			raw, err := os.ReadFile(name)
			if err != nil {
				continue
			}
			_ = os.Remove(name)
			var call struct {
				Tool string         `json:"tool"`
				Args map[string]any `json:"args"`
			}
			if json.Unmarshal(raw, &call) != nil {
				continue
			}
			go func(name string) {
				callCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
				defer cancel()
				start := time.Now()
				result, err := session.CallTool(callCtx, &mcp.CallToolParams{Name: call.Tool, Arguments: call.Args})
				answer := map[string]any{"took_ms": time.Since(start).Milliseconds()}
				if err != nil {
					answer["error"] = err.Error()
				} else {
					var parts []string
					for _, part := range result.Content {
						if p, ok := part.(*mcp.TextContent); ok {
							parts = append(parts, p.Text)
						}
					}
					answer["text"], answer["is_error"] = strings.Join(parts, "\n"), result.IsError
				}
				out, _ := json.Marshal(answer)
				_ = os.WriteFile(strings.TrimSuffix(name, ".req")+".res", out, 0o600)
			}(name)
		}
	}
}

// ttlMs reads a positive millisecond count from a control file, or 0.
func ttlMs(path string) int {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	ms, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || ms < 0 {
		return 0
	}
	return ms
}
