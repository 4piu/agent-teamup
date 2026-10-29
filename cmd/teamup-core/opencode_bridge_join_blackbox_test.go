//go:build linux

package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// openCodeBridge drives the real `connector opencode bridge` process the way
// the generated plugin does: this test process is the plugin parent.
type openCodeBridge struct {
	t           *testing.T
	stdin       io.WriteCloser
	lines       chan string
	exited      chan struct{} // closed once the child has been reaped
	serial      int
	memberships []json.RawMessage
	// wakes holds mailbox.wake events that arrived while a request waited
	// for its response; nextWake consumes them in order.
	wakes []openCodeWake
}

type openCodeWake struct {
	Prompt  string `json:"prompt"`
	Content string `json:"content"`
	Kind    string `json:"kind"`
}

func startOpenCodeBridge(t *testing.T, harness *runtimeHarness, projectPath, sessionID, roomID string) *openCodeBridge {
	t.Helper()
	command := harness.command(projectPath, nil, "connector", "opencode", "bridge")
	stdin, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	command.Stderr = os.Stderr
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	bridge := &openCodeBridge{t: t, stdin: stdin, lines: make(chan string, 16), exited: make(chan struct{})}
	go func() {
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 64<<10), 1<<20)
		for scanner.Scan() {
			bridge.lines <- scanner.Text()
		}
		close(bridge.lines)
	}()
	go func() { _ = command.Wait(); close(bridge.exited) }()
	t.Cleanup(func() {
		_ = stdin.Close()
		select {
		case <-bridge.exited:
		case <-time.After(5 * time.Second):
			_ = command.Process.Kill()
		}
	})
	root, err := filepath.EvalSymlinks(projectPath)
	if err != nil {
		t.Fatal(err)
	}
	hello, _ := json.Marshal(map[string]any{"version": 1, "kind": "hello", "payload": map[string]any{
		"session_id": sessionID, "project_root": root, "plugin_pid": os.Getpid(), "expected_room_id": roomID, "child_generation": 1}})
	bridge.write(string(hello))
	ready := bridge.next()
	if !strings.Contains(ready, `"bridge.ready"`) {
		t.Fatalf("first bridge frame = %s", ready)
	}
	return bridge
}

func (bridge *openCodeBridge) write(line string) {
	if _, err := io.WriteString(bridge.stdin, line+"\n"); err != nil {
		bridge.t.Fatal(err)
	}
}

func (bridge *openCodeBridge) next() string {
	bridge.t.Helper()
	select {
	case line, ok := <-bridge.lines:
		if !ok {
			bridge.t.Fatal("bridge closed its output")
		}
		return line
	case <-time.After(30 * time.Second):
		bridge.t.Fatal("bridge did not answer")
		return ""
	}
}

// frame reads and decodes the next bridge frame.
func (bridge *openCodeBridge) frame() copilotBridgeFrame {
	bridge.t.Helper()
	var frame copilotBridgeFrame
	if err := json.Unmarshal([]byte(bridge.next()), &frame); err != nil {
		bridge.t.Fatalf("decode bridge frame: %v", err)
	}
	return frame
}

// wakeEvent reports whether frame is a mailbox.wake event, failing on a
// malformed one. Prompt stays the summary; Content is the prepared candidate
// for an eligible native start. Installed queue/steer privacy is checked at
// that native boundary by the unchanged AT-185 wrapper acceptance case.
func (bridge *openCodeBridge) wakeEvent(frame copilotBridgeFrame) (openCodeWake, bool) {
	bridge.t.Helper()
	if frame.Kind != "event" || frame.Method != "mailbox.wake" {
		return openCodeWake{}, false
	}
	var payload map[string]any
	if frame.Version != 1 || frame.ID != "" || frame.Error != nil || json.Unmarshal(frame.Payload, &payload) != nil || !validOpenCodeWakeShape(payload) {
		bridge.t.Fatalf("malformed mailbox wake frame: %+v", frame)
	}
	var wake openCodeWake
	if err := json.Unmarshal(frame.Payload, &wake); err != nil || !strings.HasPrefix(wake.Prompt, "Teamup: ") || (wake.Kind != "normal" && wake.Kind != "priority") {
		bridge.t.Fatalf("malformed mailbox wake payload: %s", frame.Payload)
	}
	return wake, true
}

func validOpenCodeWakeShape(payload map[string]any) bool {
	if len(payload) != 2 && len(payload) != 3 {
		return false
	}
	for _, key := range []string{"prompt", "kind"} {
		if _, ok := payload[key].(string); !ok {
			return false
		}
	}
	content, present := payload["content"]
	if len(payload) == 3 && !present {
		return false
	}
	if present {
		_, ok := content.(string)
		return ok
	}
	return true // Current summary fallback omits the optional candidate.
}

func TestOpenCodeWakePayloadCurrentOptionalContentShape(t *testing.T) {
	for _, test := range []struct {
		name, raw string
		valid     bool
	}{
		{"current fallback", `{"prompt":"Teamup: 2 unread. Read inbox.","kind":"normal"}`, true},
		{"current content candidate", `{"prompt":"Teamup: 1 unread. Read inbox.","kind":"normal","content":"complete candidate"}`, true},
		{"unknown field", `{"prompt":"summary","kind":"normal","unknown":"x"}`, false},
		{"wrong content type", `{"prompt":"summary","kind":"normal","content":123}`, false},
		{"null content", `{"prompt":"summary","kind":"normal","content":null}`, false},
		{"missing kind", `{"prompt":"summary","content":"body"}`, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			var payload map[string]any
			if err := json.Unmarshal([]byte(test.raw), &payload); err != nil {
				t.Fatal(err)
			}
			if actual := validOpenCodeWakeShape(payload); actual != test.valid {
				t.Fatalf("shape valid=%v, want%v: %s", actual, test.valid, test.raw)
			}
		})
	}
}

// request returns the response frame for one private request.
func (bridge *openCodeBridge) request(method, payload string) copilotBridgeFrame {
	bridge.t.Helper()
	bridge.serial++
	id := fmt.Sprintf("r%d", bridge.serial)
	bridge.write(fmt.Sprintf(`{"version":1,"kind":"request","id":%q,"method":%q,"payload":%s}`, id, method, payload))
	return readBlackBoxBridgeResponse(bridge.t, func() copilotBridgeFrame {
		for {
			frame := bridge.frame()
			wake, ok := bridge.wakeEvent(frame)
			if !ok {
				return frame
			}
			bridge.wakes = append(bridge.wakes, wake)
		}
	}, id, &bridge.memberships)
}

// call returns a structured payload, or the error message.
func (bridge *openCodeBridge) call(method, payload string) (map[string]any, string) {
	bridge.t.Helper()
	frame := bridge.request(method, payload)
	if frame.Error != nil {
		return nil, frame.Error.Message
	}
	var result map[string]any
	if err := json.Unmarshal(frame.Payload, &result); err != nil {
		bridge.t.Fatalf("decode payload for %s: %v; payload=%s", method, err, frame.Payload)
	}
	return result, ""
}

// tool returns a model-facing tool's rendered text, or the error message.
func (bridge *openCodeBridge) tool(method, payload string) (string, string) {
	bridge.t.Helper()
	frame := bridge.request(method, payload)
	if frame.Error != nil {
		return "", frame.Error.Message
	}
	var text string
	if err := json.Unmarshal(frame.Payload, &text); err != nil {
		bridge.t.Fatalf("%s returned no rendered text: %s", method, frame.Payload)
	}
	return text, ""
}

// nextWake returns the next mailbox.wake pushed to the plugin.
func (bridge *openCodeBridge) nextWake() openCodeWake {
	bridge.t.Helper()
	if len(bridge.wakes) > 0 {
		wake := bridge.wakes[0]
		bridge.wakes = bridge.wakes[1:]
		return wake
	}
	frame := bridge.frame()
	wake, ok := bridge.wakeEvent(frame)
	if !ok {
		bridge.t.Fatalf("frame = %+v, want a mailbox.wake event", frame)
	}
	return wake
}

func (bridge *openCodeBridge) close() {
	bridge.write(`{"version":1,"kind":"goodbye"}`)
	select {
	case <-bridge.exited:
	case <-time.After(15 * time.Second):
		bridge.t.Fatal("bridge did not exit after goodbye")
	}
}

func agentMemberCount(t *testing.T, harness *runtimeHarness, projectPath string) int {
	t.Helper()
	var snapshot struct {
		Members []struct {
			Kind string `json:"kind"`
		} `json:"members"`
	}
	if err := json.Unmarshal([]byte(harness.mustRun(t, projectPath, "chat", "snapshot", "--json")), &snapshot); err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, member := range snapshot.Members {
		if member.Kind == "agent" {
			count++
		}
	}
	return count
}

// The real bridge reports ready unjoined, creates no member until an explicit
// join and resumes that enrollment after bridge restart; another root session
// cannot inherit it. P4d-own delivery oracles live in p4d_own_blackbox_test.go.
func TestOpenCodeBridgeExplicitJoinAndResumeBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("process fixture")
	}
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "opencode-join")
	harness.deferDown(t, projectPath)
	harness.mustRun(t, projectPath, "connector", "opencode", "install")
	plugin, err := os.ReadFile(filepath.Join(projectPath, ".opencode", "plugins", "teamup.js"))
	if err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile(`const expectedTeamupRoomID = "(prj_[^"]+)";`).FindSubmatch(plugin)
	if match == nil {
		t.Fatal("installed plugin has no room ID")
	}
	roomID := string(match[1])
	harness.mustRun(t, projectPath, "server", "up", "-d")
	const sessionID = "ses_join0123456789abcdefghij"
	const otherID = "ses_other0123456789abcdefghi"

	first := startOpenCodeBridge(t, harness, projectPath, sessionID, roomID)
	if _, message := openCodeIdentityTool(first, "chat.status", `{}`); !strings.Contains(message, "has not joined") {
		t.Fatalf("unjoined status = %q", message)
	}
	if onboard, _ := openCodeIdentityCall(first, "chat.onboard", `{}`); onboard["attached"] != false {
		t.Fatalf("unjoined onboard = %v", onboard)
	}
	if count := agentMemberCount(t, harness, projectPath); count != 0 {
		t.Fatalf("unjoined bridge created %d agent members", count)
	}
	joined, message := openCodeIdentityCall(first, "chat.join", `{"idempotency_key":"opencode-join-1"}`)
	if message != "" || joined["outcome"] != "joined_ready" || joined["access"] != "push" {
		t.Fatalf("join = %v %q", joined, message)
	}
	memberID, _ := joined["member_id"].(string)
	if len(first.memberships) == 0 {
		t.Fatal("explicit join emitted no membership event")
	}
	joinState := readLiveJoinState(t, projectPath, "opencode", sessionID)
	if joinState.Intents != 1 || joinState.Revision < 1 {
		t.Fatalf("join state after one join = %+v", joinState)
	}
	status, message := openCodeIdentityTool(first, "chat.status", `{}`)
	if message != "" || !strings.Contains(status, `"member_id":"`+memberID+`"`) || strings.Contains(status, `"channel_ids"`) {
		t.Fatalf("status after join = %q %q", status, message)
	}
	if onboard, _ := openCodeIdentityCall(first, "chat.onboard", `{}`); onboard["attached"] != true || len(onboard["attachment"].(map[string]any)) != 2 {
		t.Fatalf("joined onboard carries more than identity: %v", onboard)
	}

	// §4.2 retires the summary-wake/drain oracle for own sessions. Delivery,
	// Seen and replay are now the tagged P4dOwn cases. This case retains only
	// explicit enrollment, startup resume and distinct-session isolation.
	// Explicit read, acknowledge and agent-send properties remain independent
	// of the retired summary-wake protocol; delivery is tested in P4dOwn.
	channelID := blackboxChannelID(t, harness, projectPath, "global")
	sent := decodeBlackboxAdmission(t, harness.mustRun(t, projectPath, "chat", "send", "--channel", channelID,
		"--to", memberID, "--text", "Run the OpenCode mailbox fixture.", "--priority", "normal", "--json"), memberID)
	if state := blackboxReadState(t, harness, projectPath, sent.Message.ID, memberID); state != "unread" {
		t.Fatalf("read state before an accepted landing = %q", state)
	}
	inbox, message := openCodeIdentityTool(first, "chat.inbox", `{}`)
	if message != "" || !strings.Contains(inbox, sent.Message.ID) || !strings.Contains(inbox, "Run the OpenCode mailbox fixture.") {
		t.Fatalf("inbox = %q %q", inbox, message)
	}
	if state := blackboxReadState(t, harness, projectPath, sent.Message.ID, memberID); state != "unread" {
		t.Fatalf("reading the inbox changed the read state to %q", state)
	}
	if receipt, message := openCodeIdentityTool(first, "chat.acknowledge", `{"ids":["`+sent.Message.ID+`"]}`); message != "" || !strings.Contains(receipt, sent.Message.ID) {
		t.Fatalf("acknowledge = %q %q", receipt, message)
	}
	if state := blackboxReadState(t, harness, projectPath, sent.Message.ID, memberID); state != "acknowledged" {
		t.Fatalf("read state after acknowledge = %q", state)
	}

	// The agent's own send is admitted without waiting for its recipient.
	reply, _ := json.Marshal(map[string]any{"idempotency_key": "opencode-reply-1", "channel_id": channelID,
		"recipient_member_ids": []string{sent.Message.SenderMemberID}, "text": "OPENCODE_MAILBOX_REPLY"})
	if receipt, message := openCodeIdentityTool(first, "chat.send", string(reply)); message != "" || !strings.Contains(receipt, `"message"`) {
		t.Fatalf("agent send = %q %q", receipt, message)
	}
	if history := harness.mustRun(t, projectPath, "chat", "history", "--limit", "100", "--json"); !strings.Contains(history, "OPENCODE_MAILBOX_REPLY") {
		t.Fatalf("history = %s", history)
	}

	first.close()

	resumed := startOpenCodeBridge(t, harness, projectPath, sessionID, roomID)
	deadline := time.Now().Add(15 * time.Second)
	for {
		onboard, _ := openCodeIdentityCall(resumed, "chat.onboard", `{}`)
		if onboard["attached"] == true {
			attachment, _ := onboard["attachment"].(map[string]any)
			if attachment["member_id"] != memberID {
				t.Fatalf("resumed member = %v, want %s", attachment["member_id"], memberID)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("a joined session did not reattach at startup")
		}
		time.Sleep(100 * time.Millisecond)
	}
	if after := readLiveJoinState(t, projectPath, "opencode", sessionID); after != joinState {
		t.Fatalf("the startup reattach joined again: before=%+v after=%+v", joinState, after)
	}
	resumed.close()

	other := startOpenCodeBridge(t, harness, projectPath, otherID, roomID)
	if _, message := openCodeIdentityTool(other, "chat.status", `{}`); !strings.Contains(message, "has not joined") {
		t.Fatalf("a different session inherited the enrollment: %q", message)
	}
	other.close()
	if count := agentMemberCount(t, harness, projectPath); count != 1 {
		t.Fatalf("agent members = %d, want 1", count)
	}
}

// Identity-only P3 membership reader for this bounded join/resume case. Other
// legacy wake fixtures keep their recorded baseline until separately assigned.
func openCodeIdentityResponse(b *openCodeBridge, method, payload string) copilotBridgeFrame {
	b.t.Helper()
	b.serial++
	id := fmt.Sprintf("identity-%d", b.serial)
	b.write(fmt.Sprintf(`{"version":1,"kind":"request","id":%q,"method":%q,"payload":%s}`, id, method, payload))
	for {
		f := b.frame()
		if f.Kind == "event" && f.Method == "bridge.membership" {
			var p struct {
				Generation int            `json:"child_generation"`
				Pin        map[string]any `json:"pinned_member"`
			}
			if json.Unmarshal(f.Payload, &p) != nil || p.Generation != 1 || len(p.Pin) != 1 {
				b.t.Fatalf("invalid identity-only membership: %s", f.Payload)
			}
			member, ok := p.Pin["member_id"].(string)
			if !ok || !strings.HasPrefix(member, "mem_") {
				b.t.Fatalf("invalid member pin: %s", f.Payload)
			}
			b.memberships = append(b.memberships, f.Payload)
			continue
		}
		if f.Kind == "response" && f.ID == id {
			return f
		}
	}
}
func openCodeIdentityCall(b *openCodeBridge, method, payload string) (map[string]any, string) {
	f := openCodeIdentityResponse(b, method, payload)
	if f.Error != nil {
		return nil, f.Error.Message
	}
	var v map[string]any
	if json.Unmarshal(f.Payload, &v) != nil {
		b.t.Fatalf("invalid %s response: %s", method, f.Payload)
	}
	return v, ""
}
func openCodeIdentityTool(b *openCodeBridge, method, payload string) (string, string) {
	f := openCodeIdentityResponse(b, method, payload)
	if f.Error != nil {
		return "", f.Error.Message
	}
	var v string
	if json.Unmarshal(f.Payload, &v) != nil {
		b.t.Fatalf("invalid %s response: %s", method, f.Payload)
	}
	return v, ""
}
