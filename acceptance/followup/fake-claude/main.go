//go:build acceptance

// fake-claude stands in for `claude --print --input-format stream-json
// --output-format stream-json` for the managed Claude host cases. It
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
	"crypto/rand"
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
	// model-repair's fake upgrade changes only the version answer. No connector,
	// turn or start-failure response is synthesized by this arm.
	if len(args) == 1 && args[0] == "--version" {
		version, err := os.ReadFile(filepath.Join(records, "app-version"))
		if err != nil {
			version = []byte("2.1.302 (Claude Code)")
		}
		fmt.Println(strings.TrimSpace(string(version)))
		return
	}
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

	// records/startfail-<member>.json holds a count; while it is above
	// zero a start exits at once, before it joins, and the count goes down by one.
	if member := env["TEAMUP_MANAGED_MEMBER"]; member != "" {
		file := filepath.Join(records, "startfail-"+member+".json")
		if raw, err := os.ReadFile(file); err == nil {
			if n, _ := strconv.Atoi(strings.TrimSpace(string(raw))); n > 0 {
				_ = os.WriteFile(file, []byte(strconv.Itoa(n-1)), 0o600)
				fmt.Fprintln(os.Stderr, "fake-claude: scripted start failure")
				os.Exit(1)
			}
		}
	}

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
					// records/connector-ttl-ms makes the app end its own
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
	st := &turns{model: model, records: records, session: session, member: env["TEAMUP_MANAGED_MEMBER"], cwd: cwd, wake: make(chan struct{}, 1)}
	go st.run()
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
			if req.Subtype == "interrupt" {
				st.interrupt(frame.RequestID)
				continue
			}
			var resp any
			switch req.Subtype {
			case "initialize":
				// A resumed stream answers initialize with its command
				// list before any turn. records/initialize-commands.json replaces the default.
				resp = map[string]any{"commands": initializeCommands(records)}
			case "list_models":
				resp = map[string]any{"models": []map[string]any{
					{"value": "sonnet", "resolvedModel": "claude-sonnet-5-5", "displayName": "Sonnet", "supportsEffort": true, "supportedEffortLevels": []string{"low", "medium", "high"}},
					{"value": "haiku", "resolvedModel": "claude-haiku-5-5", "displayName": "Haiku", "supportsEffort": false, "supportedEffortLevels": []string{}},
				}}
			case "get_usage":
				// USAGEWARN: Claude Code's model-free usage read. Every request is kept in
				// records/get-usage-req-<member>-<ns>.json. The answer is the file
				// records/get-usage-<member>.json (else records/get-usage.json), holding
				// the response body ({"rate_limits": {"five_hour": {"utilization": 42,
				// "resets_at": "<ISO-8601>"}, "seven_day": ...}}). With neither file the
				// app answers as one that has no such request: an error.
				_ = os.WriteFile(filepath.Join(records, fmt.Sprintf("get-usage-req-%s-%d.json", env["TEAMUP_MANAGED_MEMBER"], time.Now().UnixNano())), []byte("{}"), 0o600)
				raw, err := os.ReadFile(filepath.Join(records, "get-usage-"+env["TEAMUP_MANAGED_MEMBER"]+".json"))
				if err != nil {
					raw, err = os.ReadFile(filepath.Join(records, "get-usage.json"))
				}
				if err != nil {
					emit(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "error", "request_id": frame.RequestID, "error": "Unsupported control request subtype: get_usage"}})
					continue
				}
				var body map[string]any
				if json.Unmarshal(raw, &body) != nil {
					body = map[string]any{}
				}
				resp = body
			case "get_settings":
				applied := map[string]any{"model": model, "effort": effort}
				if model == "haiku" {
					applied["effort"] = nil
				}
				resp = map[string]any{"effective": map[string]any{}, "sources": []any{}, "applied": applied}
			case "set_model":
				// NEXTMODEL : the native switch. Claude Code answers it mid-turn too
				// and changes the setting for later calls (F-MODEL); a turn already open
				// keeps the model it started on.
				var sm struct {
					Model string `json:"model"`
				}
				_ = json.Unmarshal(frame.Request, &sm)
				if sm.Model != "" && switchModel(st, records, sm.Model) {
					model = sm.Model
				}
			case "apply_flag_settings":
				if req.Settings.Model != nil && switchModel(st, records, *req.Settings.Model) {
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
			// The same frame under the member that took it (AUTORESUME cases with two workers).
			if env["TEAMUP_MANAGED_MEMBER"] != "" {
				dir := filepath.Join(records, "by-member", env["TEAMUP_MANAGED_MEMBER"])
				_ = os.MkdirAll(dir, 0o700)
				_ = os.WriteFile(filepath.Join(dir, fmt.Sprintf("user-%d.json", time.Now().UnixNano())), append([]byte(nil), scanner.Bytes()...), 0o600)
			}
			st.add(frame.UUID, scanner.Text())
		}
	}
	// End of input: like the app before this fake handled interrupts, finish the
	// landed frames first (a held frame keeps the process until it is killed).
	for !st.idle() {
		time.Sleep(50 * time.Millisecond)
	}
}

// switchModel notes a model switch in records/set-model-<ns>.json and applies it to
// later turns, unless records/set-model-mode holds "ignore": then the app answers
// success and keeps its model, as an app that doesn't confirm.
func switchModel(t *turns, records, model string) bool {
	mode := ""
	if raw, err := os.ReadFile(filepath.Join(records, "set-model-mode")); err == nil {
		mode = strings.TrimSpace(string(raw))
	}
	t.mu.Lock()
	open := t.running != nil
	t.mu.Unlock()
	_ = os.WriteFile(filepath.Join(records, fmt.Sprintf("set-model-%d.json", time.Now().UnixNano())), []byte(fmt.Sprintf(`{"at_ms":%d,"model":%q,"mode":%q,"turn_open":%v}`, time.Now().UnixMilli(), model, mode, open)), 0o600)
	if mode == "ignore" {
		return false
	}
	t.setModel(model)
	return true
}

func (t *turns) setModel(m string) {
	t.mu.Lock()
	t.model = m
	t.mu.Unlock()
}

func (t *turns) idle() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.running == nil && len(t.pending) == 0
}

// turns runs landed user frames one at a time, and answers an interrupt request
// while a turn is open, as Claude Code does (CLAUDESTOP F-STOP record: the
// control answer carries still_queued, the stopped turn ends with a result
// error_during_execution and a cancelled command_lifecycle, queued frames
// start next).
type turns struct {
	records, session string
	member, cwd      string
	model            string // the model the next turn runs on (NEXTMODEL)
	mu               sync.Mutex
	pending          []landed      // landed, not yet started
	running          *landed       // the open turn
	cancel           chan struct{} // closed by an interrupt that stops the open turn
	wake             chan struct{}
	interrupts       int
}

type landed struct{ uuid, text string }

func (t *turns) add(uuid, text string) {
	t.mu.Lock()
	t.pending = append(t.pending, landed{uuid, text})
	t.mu.Unlock()
	select {
	case t.wake <- struct{}{}:
	default:
	}
}

// interrupt answers an interrupt control request by records/interrupt-mode:
// "success" (default), "error:<message>" or "silent" (no answer, nothing stops).
func (t *turns) interrupt(requestID string) {
	mode := "success"
	if raw, err := os.ReadFile(filepath.Join(t.records, "interrupt-mode")); err == nil {
		mode = strings.TrimSpace(string(raw))
	}
	t.mu.Lock()
	t.interrupts++
	n := t.interrupts
	queued := []string{}
	for _, p := range t.pending {
		queued = append(queued, p.uuid)
	}
	running := t.running != nil
	_ = os.WriteFile(filepath.Join(t.records, fmt.Sprintf("interrupt-%d.json", n)), []byte(fmt.Sprintf(`{"mode":%q,"running":%v,"still_queued":%s}`, mode, running, mustJSON(queued))), 0o600)
	switch {
	case mode == "silent":
	case strings.HasPrefix(mode, "error:"):
		emit(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "error", "request_id": requestID, "error": strings.TrimPrefix(mode, "error:")}})
	default:
		emit(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": requestID, "response": map[string]any{"still_queued": queued}}})
		if running && t.cancel != nil {
			close(t.cancel)
			t.cancel = nil
		}
	}
	t.mu.Unlock()
}

func mustJSON(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

func (t *turns) run() {
	for {
		t.mu.Lock()
		if len(t.pending) == 0 {
			t.mu.Unlock()
			<-t.wake
			continue
		}
		next := t.pending[0]
		t.mu.Unlock()
		// while records/hold exists the app has accepted the frame
		// but hasn't taken it into a turn (the host's landing stays queued).
		for {
			if _, err := os.Stat(filepath.Join(t.records, "hold")); err != nil {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if strings.Contains(next.text, "(QUEUED)") {
			t.native()
		}
		t.mu.Lock()
		t.pending = t.pending[1:]
		cancel := make(chan struct{})
		t.running, t.cancel = &next, cancel
		t.mu.Unlock()
		t.turn(next, cancel)
		t.mu.Lock()
		t.running, t.cancel = nil, nil
		t.mu.Unlock()
	}
}

// native is a turn the app runs on its own, not for a landed frame (Claude Code
// does so after a background task ends; F-STOP record): it stays open for ten
// minutes or until an interrupt, and ends with a result that names no user
// frame. A frame carrying (QUEUED) waits behind it, so it is still queued when an
// interrupt arrives.
func (t *turns) native() {
	cancel := make(chan struct{})
	t.mu.Lock()
	t.running, t.cancel = &landed{}, cancel
	t.mu.Unlock()
	select {
	case <-time.After(600 * time.Second):
	case <-cancel:
		emit(map[string]any{"type": "result", "subtype": "error_during_execution", "is_error": true, "terminal_reason": "aborted_streaming", "session_id": t.session})
	}
	t.mu.Lock()
	t.running, t.cancel = nil, nil
	t.mu.Unlock()
}

func (t *turns) turn(f landed, cancel chan struct{}) {
	if t.typedCommand(f) {
		return
	}
	// Claude says it took the prompt into a turn.
	emit(map[string]any{"type": "command_lifecycle", "state": "started", "command_uuid": f.uuid, "session_id": t.session})
	if strings.Contains(f.text, "(WORKERVIEW)") {
		t.workerview(f, cancel)
		return
	}
	// A frame carrying (BUSY<n>) keeps the turn open for n seconds, then
	// records that the turn finished (records/turn-done-<n>.json); the model
	// makes no Teamup call meanwhile. (LONG) is a
	// turn that stays open for ten minutes, which only an interrupt ends; the
	// marker (TOOLS) makes a stopped turn end aborted_tools, not aborted_streaming
	// (CLAUDESTOP).
	// NEXTMODEL: the turn runs on the model set when it starts, whatever is switched
	// meanwhile (F-MODEL); records/turn-<n>.json notes it at start and at the end.
	t.mu.Lock()
	turnModel := t.model
	t.mu.Unlock()
	t.noteTurn(f, "start", turnModel)
	// A frame carrying (HOLD) stays open until records/release (or release-<member>)
	// appears, which is removed as the turn takes it, or until an interrupt (then it
	// ends as (LONG) does). (NATIVEAFTER) makes the app start a turn of its own the
	// moment this one ends; that turn stays open until records/release-native.
	hold := strings.Contains(f.text, "(HOLD)")
	seconds := 0
	if hold {
		seconds = 600
	}
	if m := busyRE.FindStringSubmatch(f.text); m != nil {
		seconds, _ = strconv.Atoi(m[1])
	}
	if strings.Contains(f.text, "(LONG)") {
		seconds = 600
	}
	if seconds > 0 {
		deadline := time.After(time.Duration(seconds) * time.Second)
		released := make(chan struct{})
		if hold {
			go func() {
				for {
					for _, name := range []string{"release-" + t.member, "release"} {
						if os.Remove(filepath.Join(t.records, name)) == nil {
							close(released)
							return
						}
					}
					select {
					case <-cancel:
						return
					case <-time.After(50 * time.Millisecond):
					}
				}
			}()
		}
		select {
		case <-released:
		case <-deadline:
			_ = os.WriteFile(filepath.Join(t.records, fmt.Sprintf("turn-done-%d.json", time.Now().UnixNano())), []byte(fmt.Sprintf(`{"turn":"BUSY%d"}`, seconds)), 0o600)
		case <-cancel:
			reason := "aborted_streaming"
			if strings.Contains(f.text, "(TOOLS)") {
				reason = "aborted_tools"
			}
			_ = os.WriteFile(filepath.Join(t.records, fmt.Sprintf("turn-cancelled-%d.json", time.Now().UnixNano())), []byte(fmt.Sprintf(`{"uuid":%q,"terminal_reason":%q}`, f.uuid, reason)), 0o600)
			t.noteTurn(f, "end", turnModel)
			emit(map[string]any{"type": "result", "subtype": "error_during_execution", "is_error": true, "terminal_reason": reason, "session_id": t.session, "user_message_uuid": f.uuid})
			emit(map[string]any{"type": "command_lifecycle", "state": "cancelled", "command_uuid": f.uuid, "session_id": t.session})
			return
		}
	}
	// AUTORESUME: while the account is at its limit (records/limit-<member>.json, or
	// records/limit.json) the turn is refused as Claude Code 2.1.302 recorded it
	// (F-LIMIT section 1): the conversation's transcript gets the synthetic assistant
	// record with error rate_limit and the reset time, and the turn ends with a
	// normal result. The file holds {"resets_at": epoch seconds or 0, "until_ms":
	// refuse while the clock is before this epoch millisecond, "refuse_count": refuse
	// this many more turns}. records/limited-<member>-<n>.json notes each refusal.
	if t.refuse(f) {
		return
	}
	// a frame carrying (AUTHFAIL) ends the turn with the native
	// authentication failure the host classifies as needs_you.
	if strings.Contains(f.text, "(AUTHFAIL)") {
		emit(map[string]any{"type": "assistant", "session_id": t.session, "error": "authentication_failed", "message": map[string]any{"role": "assistant", "content": []map[string]any{{"type": "text", "text": "Please run /login"}}}})
		emit(map[string]any{"type": "result", "subtype": "error", "is_error": true, "result": "Please run /login", "session_id": t.session, "user_message_uuid": f.uuid})
		return
	}
	assistant := map[string]any{"role": "assistant", "model": turnModel, "content": []map[string]any{{"type": "text", "text": "ok"}}}
	// a message carrying (CTXUSE) gets F-CONTEXT's usage shapes
	// (Claude Code 2.1.302): the root assistant frame's usage and, on the result,
	// the model's contextWindow in modelUsage.
	ctxUse := strings.Contains(f.text, "(CTXUSE)")
	if ctxUse {
		assistant["usage"] = map[string]any{"input_tokens": 2, "cache_creation_input_tokens": 9034, "cache_read_input_tokens": 10836, "output_tokens": 4}
	}
	frame := map[string]any{"type": "assistant", "session_id": t.session, "message": assistant}
	if ctxUse {
		frame["parent_tool_use_id"] = nil
	}
	emit(frame)
	t.rateLimitEvent()
	_ = os.WriteFile(filepath.Join(t.records, fmt.Sprintf("result-%s-%d.json", t.member, time.Now().UnixNano())), []byte(fmt.Sprintf(`{"at_ms":%d,"uuid":%q}`, time.Now().UnixMilli(), f.uuid)), 0o600)
	t.noteTurn(f, "end", turnModel)
	if strings.Contains(f.text, "(NATIVEAFTER)") {
		// The result and the app's own next turn's init go out together, so the host
		// finds the app busy again before it can write a switch.
		emitAll(
			map[string]any{"type": "result", "subtype": "success", "is_error": false, "result": "ok", "session_id": t.session, "user_message_uuid": f.uuid},
			map[string]any{"type": "system", "subtype": "init", "session_id": t.session, "model": turnModel, "cwd": t.cwd, "tools": []string{}},
		)
		t.nativeOwn()
		return
	}
	result := map[string]any{"type": "result", "subtype": "success", "is_error": false, "result": "ok", "session_id": t.session, "user_message_uuid": f.uuid}
	if ctxUse {
		result["modelUsage"] = map[string]any{turnModel: map[string]any{"inputTokens": 2, "outputTokens": 4, "cacheReadInputTokens": 10836, "cacheCreationInputTokens": 9034, "contextWindow": 1000000, "maxOutputTokens": 128000}}
	}
	emit(result)
}

// noteTurn writes records/turn-<member>-<n>.json: the model a turn runs on, at its
// start and at its end (NEXTMODEL).
func (t *turns) noteTurn(f landed, phase, model string) {
	_ = os.WriteFile(filepath.Join(t.records, fmt.Sprintf("turn-%s-%s-%d.json", phase, t.member, time.Now().UnixNano())), []byte(fmt.Sprintf(`{"at_ms":%d,"phase":%q,"uuid":%q,"model":%q}`, time.Now().UnixMilli(), phase, f.uuid, model)), 0o600)
}

// nativeOwn is the turn the app starts itself after (NATIVEAFTER): open until
// records/release-native appears, then ended by a result naming no user frame.
func (t *turns) nativeOwn() {
	cancel := make(chan struct{})
	t.mu.Lock()
	t.running, t.cancel = &landed{}, cancel
	turnModel := t.model
	t.mu.Unlock()
	t.noteTurn(landed{}, "start", turnModel)
	for {
		if os.Remove(filepath.Join(t.records, "release-native")) == nil {
			break
		}
		select {
		case <-cancel:
			emit(map[string]any{"type": "result", "subtype": "error_during_execution", "is_error": true, "terminal_reason": "aborted_streaming", "session_id": t.session})
			t.mu.Lock()
			t.running, t.cancel = nil, nil
			t.mu.Unlock()
			return
		case <-time.After(50 * time.Millisecond):
		}
	}
	t.noteTurn(landed{}, "end", turnModel)
	emit(map[string]any{"type": "result", "subtype": "success", "is_error": false, "result": "ok", "session_id": t.session})
	t.mu.Lock()
	t.running, t.cancel = nil, nil
	t.mu.Unlock()
}

func emitAll(vs ...any) {
	outMu.Lock()
	defer outMu.Unlock()
	for _, v := range vs {
		_ = out.Encode(v)
	}
}

type limitControl struct {
	ResetsAt    int64 `json:"resets_at"`
	UntilMs     int64 `json:"until_ms"`
	RefuseCount int   `json:"refuse_count"`
}

// refuse ends the turn as a usage-limit refusal when the control file says so.
func (t *turns) refuse(f landed) bool {
	path := filepath.Join(t.records, "limit-"+t.member+".json")
	raw, err := os.ReadFile(path)
	if err != nil {
		path = filepath.Join(t.records, "limit.json")
		if raw, err = os.ReadFile(path); err != nil {
			return false
		}
	}
	var c limitControl
	if json.Unmarshal(raw, &c) != nil {
		return false
	}
	now := time.Now()
	switch {
	case c.UntilMs > now.UnixMilli():
	case c.RefuseCount > 0:
		c.RefuseCount--
		next, _ := json.Marshal(c)
		_ = os.WriteFile(path, next, 0o600)
	default:
		return false
	}
	record := map[string]any{
		"parentUuid": f.uuid, "isSidechain": false, "type": "assistant", "uuid": newUUID(), "timestamp": now.UTC().Format("2006-01-02T15:04:05.000Z"),
		"message": map[string]any{"diagnostics": nil, "id": newUUID(), "container": nil, "model": "<synthetic>", "role": "assistant", "stop_details": nil, "stop_reason": "stop_sequence", "stop_sequence": "", "type": "message",
			"usage":   map[string]any{"output_tokens_details": nil, "input_tokens": 0, "output_tokens": 0, "cache_creation_input_tokens": 0, "cache_read_input_tokens": 0},
			"content": []map[string]any{{"type": "text", "text": "You've hit your session limit · resets 8am (America/New_York)"}}, "context_management": nil},
		"requestId": "req_fake", "apiError": "usage_limit_reached",
		"error": "rate_limit", "isApiErrorMessage": true, "apiErrorStatus": 429, "perTurnEffort": "medium", "userType": "external", "entrypoint": "sdk-cli",
		"cwd": t.cwd, "sessionId": t.session, "version": "2.1.302",
	}
	info := map[string]any{"status": "rejected", "rateLimitType": "five_hour", "overageStatus": "rejected", "overageDisabledReason": "out_of_credits", "isUsingOverage": false}
	quota := map[string]any{"status": "rejected", "unifiedRateLimitFallbackAvailable": false, "rateLimitType": "five_hour", "overageStatus": "rejected", "overageDisabledReason": "out_of_credits", "upgradePaths": []string{"upgrade_plan", "overage"}, "isUsingOverage": false}
	if c.ResetsAt > 0 {
		info["resetsAt"], quota["resetsAt"] = c.ResetsAt, c.ResetsAt
	}
	record["apiErrorParams"] = map[string]any{"rate_limit_info": info}
	record["quotaLimits"] = quota
	if line, err := json.Marshal(record); err == nil {
		home := os.Getenv("CLAUDE_CONFIG_DIR")
		if home == "" {
			h, _ := os.UserHomeDir()
			home = filepath.Join(h, ".claude")
		}
		slug := regexp.MustCompile(`[^A-Za-z0-9]`).ReplaceAllString(t.cwd, "-")
		if file, err := os.OpenFile(filepath.Join(home, "projects", slug, t.session+".jsonl"), os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o600); err == nil {
			_, _ = file.Write(append(line, '\n'))
			_ = file.Close()
		}
	}
	_ = os.WriteFile(filepath.Join(t.records, fmt.Sprintf("limited-%s-%d.json", t.member, now.UnixNano())), []byte(fmt.Sprintf(`{"at_ms":%d,"uuid":%q}`, now.UnixMilli(), f.uuid)), 0o600)
	emit(map[string]any{"type": "result", "subtype": "success", "is_error": false, "result": "ok", "session_id": t.session, "user_message_uuid": f.uuid})
	return true
}

// rateLimitEvent emits the usage windows a free turn reports (F-STOP record) when
// records/ratelimit-events.json exists: {"five_hour": 0.06, "seven_day": 0.17,
// "resets_5h": epoch seconds, "resets_7d": epoch seconds}.
func (t *turns) rateLimitEvent() {
	raw, err := os.ReadFile(filepath.Join(t.records, "ratelimit-events.json"))
	if err != nil {
		return
	}
	var in map[string]any
	if json.Unmarshal(raw, &in) != nil {
		return
	}
	five, _ := in["five_hour"].(float64)
	seven, _ := in["seven_day"].(float64)
	r5, _ := in["resets_5h"].(float64)
	r7, _ := in["resets_7d"].(float64)
	emit(map[string]any{"type": "rate_limit_event", "rate_limit_info": map[string]any{
		"status": "allowed", "resetsAt": int64(r5), "rateLimitType": "five_hour",
		"unifiedWindows": map[string]any{
			"five_hour": map[string]any{"utilization": five, "resetsAt": int64(r5)},
			"seven_day": map[string]any{"utilization": seven, "resetsAt": int64(r7)},
		},
	}, "uuid": newUUID(), "session_id": t.session})
}

func newUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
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
