package antigravityadapter

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"
)

// The tests run this binary as a fake `agy`: with FAKE_AGY set it answers the
// commands and the ACP conversation with the shapes the probe recorded, and
// logs every line it receives to $FAKE_AGY_LOG.

const (
	recordedModels = "gemini-4-hydrogen-high\tGemini 4 Hydrogen (High)\n" +
		"gemini-4-hydrogen-xhigh\tGemini 4 Hydrogen (XHigh)\n" +
		"gemini-4-hydrogen-medium\tGemini 4 Hydrogen (Medium)\n" +
		"gemini-4-hydrogen-low\tGemini 4 Hydrogen (Low)\n" +
		"gemini-3.8-flash-high\tGemini 3.8 Flash (High)\n" +
		"gemini-3.8-flash-medium\tGemini 3.8 Flash (Medium)\n" +
		"gemini-3.8-flash-low\tGemini 3.8 Flash (Low)\n" +
		"claude-sonnet-4-6\tClaude Sonnet 4.6 (Thinking)\n" +
		"claude-opus-4-6-thinking\tClaude Opus 4.6 (Thinking)\n" +
		"gpt-oss-120b-medium\tGPT-OSS 120B (Medium)\n"
	recordedUsage = "Gemini Models\tWeekly Limit Remaining\t98%\t2026-12-06T00:55:54Z\n" +
		"Claude and GPT models\tWeekly Limit Remaining\t100%\t1970-01-01T00:00:00Z\n" +
		"Claude and GPT models\tFive Hour Limit Remaining\t100%\t1970-01-01T00:00:00Z\n"
	recordedModes = `["default","accept-edits","auto","plan"]`
	sessionUUID   = "7feb2913-9f4c-49f3-a328-1a8f1dc67fbd"
)

func env(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok {
		return v
	}
	return fallback
}

func logLine(line string) {
	if path := os.Getenv("FAKE_AGY_LOG"); path != "" {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err == nil {
			fmt.Fprintln(f, line)
			f.Close()
		}
	}
}

func fakeAgy() {
	args := os.Args[1:]
	switch {
	case len(args) == 1 && args[0] == "--version":
		fmt.Println("1.5.19")
	case len(args) == 1 && args[0] == "models":
		logLine("cmd models")
		fmt.Fprint(os.Stderr, env("FAKE_AGY_MODELS_STDERR", "Fetching available models...\n"))
		fmt.Print(env("FAKE_AGY_MODELS", recordedModels))
		os.Exit(atoi(env("FAKE_AGY_MODELS_EXIT", "0")))
	case len(args) == 2 && args[0] == "-p" && args[1] == "/usage":
		logLine("cmd usage")
		if os.Getenv("FAKE_AGY_USAGE_HANG") != "" {
			time.Sleep(time.Minute)
		}
		fmt.Print(env("FAKE_AGY_USAGE", recordedUsage))
		os.Exit(atoi(env("FAKE_AGY_USAGE_EXIT", "0")))
	case len(args) >= 1 && args[0] == "conversations":
		logLine("cmd " + strings.Join(args, " "))
		fmt.Fprint(os.Stderr, os.Getenv("FAKE_AGY_CLEAN_STDERR"))
		os.Exit(atoi(env("FAKE_AGY_CLEAN_EXIT", "0")))
	case len(args) == 1 && args[0] == "acp":
		fakeACP()
	default:
		fmt.Fprintln(os.Stderr, "fake agy: unexpected arguments", args)
		os.Exit(64)
	}
}

func atoi(s string) int {
	var n int
	fmt.Sscan(s, &n)
	return n
}

func fakeACP() {
	out := bufio.NewWriter(os.Stdout)
	send := func(v any) {
		b, _ := json.Marshal(v)
		out.Write(b)
		out.WriteByte('\n')
		out.Flush()
	}
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 1<<20), 32<<20)
	cancelled := make(chan struct{}, 1)
	answers := make(chan json.RawMessage, 4)
	type request struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
		Result json.RawMessage `json:"result"`
	}
	update := func(session string, u map[string]any) {
		send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": session, "update": u}})
	}
	reply := func(id json.RawMessage, result any) {
		send(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	}
	fail := func(id json.RawMessage, code int, message string) {
		send(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": message}})
	}
	current := env("FAKE_AGY_CURRENT_MODEL", "gemini-4-hydrogen-high")
	mode := env("FAKE_AGY_CURRENT_MODE", "default")
	prompting := make(chan request, 1)
	go func() {
		for r := range prompting {
			var p struct {
				SessionID string `json:"sessionId"`
				Prompt    []struct {
					Text string `json:"text"`
				} `json:"prompt"`
			}
			json.Unmarshal(r.Params, &p)
			text := p.Prompt[0].Text
			switch {
			case strings.HasPrefix(text, "long"):
				update(p.SessionID, map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "1\n2\n"}})
				<-cancelled
				update(p.SessionID, map[string]any{"sessionUpdate": "usage_update", "used": 9934, "size": 1048576})
				reply(r.ID, map[string]any{"stopReason": "cancelled"})
			case strings.HasPrefix(text, "permission"), strings.HasPrefix(text, "nopermission"):
				update(p.SessionID, map[string]any{"sessionUpdate": "tool_call", "toolCallId": "call_1", "name": "mcp_teamup_send", "status": "in_progress", "kind": "other", "title": "Run mcp_teamup_send", "rawInput": map[string]any{}})
				options := []map[string]string{{"optionId": "allow", "name": "Allow", "kind": "allow_once"}, {"optionId": "deny", "name": "Deny", "kind": "reject_once"}}
				if strings.HasPrefix(text, "nopermission") {
					options = []map[string]string{{"optionId": "deny", "name": "Deny", "kind": "reject_once"}}
				}
				send(map[string]any{"jsonrpc": "2.0", "id": "1", "method": "session/request_permission", "params": map[string]any{"sessionId": p.SessionID, "options": options}})
				answer := <-answers
				logLine("permission answer " + string(answer))
				reply(r.ID, map[string]any{"stopReason": "end_turn"})
			case text == "/usage":
				update(p.SessionID, map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "Usage summary."}})
				reply(r.ID, map[string]any{"stopReason": "end_turn"})
			case strings.HasPrefix(text, "fail"):
				update(p.SessionID, map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "x"}})
				fail(r.ID, -32603, "model refused the turn")
			default:
				update(p.SessionID, map[string]any{"sessionUpdate": "tool_call", "toolCallId": "call_1", "name": "bash", "status": "in_progress", "kind": "execute", "title": "Run ls", "rawInput": map[string]any{"command": "ls"}})
				update(p.SessionID, map[string]any{"sessionUpdate": "usage_update", "used": 9934, "size": 1048576})
				reply(r.ID, map[string]any{"stopReason": "end_turn"})
			}
		}
	}()
	for in.Scan() {
		line := in.Text()
		logLine(line)
		var r request
		if json.Unmarshal([]byte(line), &r) != nil {
			continue
		}
		if r.Method == "" && len(r.ID) > 0 {
			answers <- r.Result
			continue
		}
		switch r.Method {
		case "initialize":
			reply(r.ID, map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"name": "Antigravity ACP Server", "version": "1.5.19"}, "agentCapabilities": map[string]any{"loadSession": true}})
		case "session/new":
			reply(r.ID, map[string]any{"sessionId": sessionUUID, "models": map[string]any{"currentModelId": current}})
		case "session/set_model":
			var p struct {
				ModelID string `json:"modelId"`
			}
			json.Unmarshal(r.Params, &p)
			if strings.Contains(os.Getenv("FAKE_AGY_REFUSE_MODELS"), p.ModelID) {
				fail(r.ID, -32602, "Unknown model ID: "+p.ModelID)
			} else {
				current = p.ModelID
				reply(r.ID, map[string]any{})
			}
		case "session/set_mode":
			mode = "auto"
			reply(r.ID, map[string]any{})
		case "session/list":
			reply(r.ID, map[string]any{"sessions": json.RawMessage(env("FAKE_AGY_LIST", "[]"))})
		case "session/load":
			if e := os.Getenv("FAKE_AGY_LOAD_ERROR"); e != "" {
				var code int
				var message string
				fmt.Sscanf(e, "%d:", &code)
				message = e[strings.Index(e, ":")+1:]
				fail(r.ID, code, message)
				continue
			}
			for i := 0; i < 2; i++ {
				update(sessionUUID, map[string]any{"sessionUpdate": "user_message_chunk", "content": map[string]any{"type": "text", "text": "old"}})
			}
			update(sessionUUID, map[string]any{"sessionUpdate": "tool_call", "toolCallId": "old", "name": "bash", "status": "completed", "kind": "execute", "title": "Run old", "rawInput": map[string]any{"command": "old"}})
			update(sessionUUID, map[string]any{"sessionUpdate": "usage_update", "used": 1, "size": 2})
			var modes []map[string]string
			var ids []string
			json.Unmarshal([]byte(env("FAKE_AGY_MODES", recordedModes)), &ids)
			for _, id := range ids {
				modes = append(modes, map[string]string{"id": id, "name": id})
			}
			reply(r.ID, map[string]any{"sessionId": sessionUUID, "models": map[string]any{"currentModelId": current}, "modes": map[string]any{"currentModeId": mode, "availableModes": modes}})
			update(sessionUUID, map[string]any{"sessionUpdate": "usage_update", "used": 100, "size": 1048576})
		case "session/prompt":
			prompting <- r
		case "session/cancel":
			select {
			case cancelled <- struct{}{}:
			default:
			}
		}
	}
}
