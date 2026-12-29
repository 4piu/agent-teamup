//go:build acceptance

// fake-copilot-acp stands in for `copilot --acp` for the COPILOTTAKE cases: a
// model-free Agent Client Protocol server over stdio with the answers Copilot
// 1.0.105 gives (recorded by copilot-acp-tee). It is the program the recording
// wrapper runs (tee.real). Conversations are kept in conversations.json beside
// the executable, so a second process can load what the first created, and
// which prompts it has already treated once in treated.json.
//
// A session/prompt answers by the marker its text holds:
//
//	(CT-CANCELLED)  stopReason cancelled at once, no session/update
//	(CT-REFUSAL)    stopReason refusal, no session/update
//	(CT-MAXTOKENS)  stopReason max_tokens, no session/update
//	(CT-UPDATE-END) one session/update, then end_turn 300 ms later
//	(CT-ERROR-ONCE) a JSON-RPC error the first time the marker is seen, end_turn after
//	(CT-EXIT-ONCE)  the process exits without answering the first time, end_turn after
//
// Any other prompt (the setup turn, other mail) is answered with an update and end_turn.
package main

import (
	"bufio"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

var (
	outMu sync.Mutex
	out   = json.NewEncoder(os.Stdout)
	dir   string
)

func emit(v any) {
	outMu.Lock()
	defer outMu.Unlock()
	_ = out.Encode(v)
}

func newID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func readSet(name string) map[string]string {
	m := map[string]string{}
	if raw, err := os.ReadFile(filepath.Join(dir, name)); err == nil {
		_ = json.Unmarshal(raw, &m)
	}
	return m
}

func writeSet(name string, m map[string]string) {
	raw, _ := json.Marshal(m)
	_ = os.WriteFile(filepath.Join(dir, name), raw, 0o600)
}

var models = map[string]any{
	"availableModels": []map[string]any{{"modelId": "auto", "name": "Auto", "description": "Let Copilot pick the best model"}},
	"currentModelId":  "auto",
}

var configOptions = []map[string]any{{
	"type": "select", "id": "mode", "name": "Mode", "category": "mode",
	"description":  "Controls how Copilot responds.",
	"currentValue": "https://agentclientprotocol.com/protocol/session-modes#agent",
	"options":      []map[string]any{{"value": "https://agentclientprotocol.com/protocol/session-modes#agent", "name": "Agent", "description": "Default agent mode"}},
}}

// commands is what the app offers to typed input, in the shape of Copilot's
// available_commands_update (name, description, and input.hint when it takes an argument).
var commands = []map[string]any{
	{"name": "session", "description": "Show information about the current session"},
	{"name": "usage", "description": "Show session usage", "input": map[string]any{"hint": "[detail]"}},
	{"name": "slow", "description": "A local command that takes a while"},
}

func update(session string, u map[string]any) {
	emit(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": session, "update": u}})
}

func main() {
	self, _ := os.Executable()
	dir = filepath.Dir(self)
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 1<<16), 1<<22)
	var wg sync.WaitGroup
	for scanner.Scan() {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Cwd       string `json:"cwd"`
				SessionID string `json:"sessionId"`
				Prompt    []struct {
					Text string `json:"text"`
				} `json:"prompt"`
			} `json:"params"`
		}
		if json.Unmarshal(scanner.Bytes(), &req) != nil || req.Method == "" {
			continue
		}
		reply := func(result any) { emit(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result}) }
		switch req.Method {
		case "initialize":
			reply(map[string]any{
				"protocolVersion": 1,
				"agentCapabilities": map[string]any{
					"auth": map[string]any{"logout": map[string]any{}}, "loadSession": true,
					"mcpCapabilities":     map[string]any{"http": true, "sse": true},
					"promptCapabilities":  map[string]any{"image": true, "audio": false, "embeddedContext": true},
					"sessionCapabilities": map[string]any{"close": map[string]any{}, "list": map[string]any{}},
				},
				"agentInfo":   map[string]any{"name": "Copilot", "title": "Copilot", "version": "1.0.105"},
				"authMethods": []map[string]any{{"id": "copilot-login", "name": "Log in with Copilot CLI", "description": "Run `copilot login` in the terminal"}},
			})
		case "session/list":
			var sessions []map[string]any
			for id, cwd := range readSet("conversations.json") {
				if cwd == req.Params.Cwd {
					sessions = append(sessions, map[string]any{"sessionId": id, "cwd": cwd, "title": "fake", "updatedAt": time.Now().UTC().Format(time.RFC3339Nano)})
				}
			}
			if sessions == nil {
				sessions = []map[string]any{}
			}
			reply(map[string]any{"sessions": sessions})
		case "session/new":
			id := newID()
			set := readSet("conversations.json")
			set[id] = req.Params.Cwd
			writeSet("conversations.json", set)
			update(id, map[string]any{"sessionUpdate": "available_commands_update", "availableCommands": commands})
			reply(map[string]any{"sessionId": id, "models": models, "configOptions": configOptions})
		case "session/load":
			if _, ok := readSet("conversations.json")[req.Params.SessionID]; !ok {
				emit(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": -32002, "message": "Resource not found: session " + req.Params.SessionID}})
				continue
			}
			update(req.Params.SessionID, map[string]any{"sessionUpdate": "available_commands_update", "availableCommands": commands})
			reply(map[string]any{"models": models, "configOptions": configOptions})
		case "session/cancel":
		case "session/prompt":
			var text []string
			for _, p := range req.Params.Prompt {
				text = append(text, p.Text)
			}
			prompt, session, id := strings.Join(text, "\n"), req.Params.SessionID, req.ID
			wg.Add(1)
			go func() {
				defer wg.Done()
				finish := func(stop string) {
					emit(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": stop}})
				}
				once := func(marker string) bool { // true the first time the marker is seen
					set := readSet("treated.json")
					if _, done := set[marker]; done {
						return false
					}
					set[marker] = time.Now().UTC().Format(time.RFC3339Nano)
					writeSet("treated.json", set)
					return true
				}
				chunk := func() {
					update(session, map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "OK"}})
				}
				typed := strings.TrimSpace(prompt)
				text := func(s string) {
					update(session, map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": s}})
				}
				switch {
				case strings.HasPrefix(typed, "/usage") && fileExists(filepath.Join(dir, "stall-log")):
					// A command whose turn log can't be read: the session's log is a pipe nobody
					// writes, so opening it blocks. The turn itself ends after the delay in stall-log.
					text("Usage Info\n\n")
					text("ID: " + session)
					if raw, err := os.ReadFile(filepath.Join(dir, "stall-log")); err == nil {
						if d, err := time.ParseDuration(strings.TrimSpace(string(raw))); err == nil {
							time.Sleep(d)
						}
					}
					home := os.Getenv("COPILOT_HOME")
					if home == "" {
						home = filepath.Join(os.Getenv("HOME"), ".copilot")
					}
					log := filepath.Join(home, "session-state", session, "events.jsonl")
					_ = os.MkdirAll(filepath.Dir(log), 0o700)
					_ = os.Remove(log)
					if err := syscall.Mkfifo(log, 0o600); err != nil {
						emit(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": -32603, "message": "fake: " + err.Error()}})
						break
					}
					finish("end_turn")
				case strings.HasPrefix(typed, "/session") || strings.HasPrefix(typed, "/usage"):
					// A local command: the answer streams as chunks, then the prompt ends; no history.
					text("Session Info\n\n")
					text("ID: " + session)
					time.Sleep(300 * time.Millisecond)
					finish("end_turn")
				case strings.HasPrefix(typed, "/slow"):
					time.Sleep(8 * time.Second)
					text("Done slowly.")
					finish("end_turn")
				case strings.Contains(prompt, "(CT-LONG)"):
					// A turn that stays open until the file release appears beside the app.
					for {
						if _, err := os.Stat(filepath.Join(dir, "release")); err == nil {
							break
						}
						time.Sleep(50 * time.Millisecond)
					}
					chunk()
					finish("end_turn")
				case strings.Contains(prompt, "(CT-CANCELLED)"):
					finish("cancelled")
				case strings.Contains(prompt, "(CT-REFUSAL)"):
					finish("refusal")
				case strings.Contains(prompt, "(CT-MAXTOKENS)"):
					finish("max_tokens")
				case strings.Contains(prompt, "(CT-UPDATE-END)"):
					chunk()
					time.Sleep(300 * time.Millisecond)
					finish("end_turn")
				case strings.Contains(prompt, "(CT-ERROR-ONCE)") && once("error"):
					emit(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": -32603, "message": "Internal error (fake)"}})
				case strings.Contains(prompt, "(CT-EXIT-ONCE)") && once("exit"):
					os.Exit(1)
				default:
					chunk()
					finish("end_turn")
				}
			}()
		}
	}
	wg.Wait()
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
