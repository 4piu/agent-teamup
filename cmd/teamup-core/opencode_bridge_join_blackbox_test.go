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

// call returns the payload, or the error message.
func (bridge *openCodeBridge) call(method, payload string) (map[string]any, string) {
	bridge.t.Helper()
	bridge.serial++
	id := fmt.Sprintf("r%d", bridge.serial)
	bridge.write(fmt.Sprintf(`{"version":1,"kind":"request","id":%q,"method":%q,"payload":%s}`, id, method, payload))
	frame := readBlackBoxBridgeResponse(bridge.t, func() copilotBridgeFrame {
		var frame copilotBridgeFrame
		if err := json.Unmarshal([]byte(bridge.next()), &frame); err != nil {
			bridge.t.Fatalf("decode frame for %s: %v", method, err)
		}
		return frame
	}, id, &bridge.memberships)
	if frame.Error != nil {
		return nil, frame.Error.Message
	}
	var result map[string]any
	if err := json.Unmarshal(frame.Payload, &result); err != nil {
		bridge.t.Fatalf("decode payload for %s: %v", method, err)
	}
	return result, ""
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
// join, reconnects a joined session on restart with no tool call, and never
// lets a different session inherit the enrollment.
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
	if _, message := first.call("chat.status", `{}`); !strings.Contains(message, "has not joined") {
		t.Fatalf("unjoined status = %q", message)
	}
	if onboard, _ := first.call("chat.onboard", `{}`); onboard["attached"] != false {
		t.Fatalf("unjoined onboard = %v", onboard)
	}
	if claim, message := first.call("delivery.claim", `{}`); message != "" || claim["input"] != nil {
		t.Fatalf("unjoined claim = %v %q", claim, message)
	}
	if count := agentMemberCount(t, harness, projectPath); count != 0 {
		t.Fatalf("unjoined bridge created %d agent members", count)
	}
	joined, message := first.call("chat.join", `{"idempotency_key":"opencode-join-1"}`)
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
	status, message := first.call("chat.status", `{}`)
	if message != "" || status["member_id"] != memberID {
		t.Fatalf("status after join = %v %q", status, message)
	}
	budget, message := first.call("chat.send_budget", `{}`)
	if message != "" || budget["send_wait_timeout_ms"] == nil {
		t.Fatalf("send budget = %v %q", budget, message)
	}
	first.close()

	resumed := startOpenCodeBridge(t, harness, projectPath, sessionID, roomID)
	deadline := time.Now().Add(15 * time.Second)
	for {
		onboard, _ := resumed.call("chat.onboard", `{}`)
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
	if _, message := other.call("chat.status", `{}`); !strings.Contains(message, "has not joined") {
		t.Fatalf("a different session inherited the enrollment: %q", message)
	}
	other.close()
	if count := agentMemberCount(t, harness, projectPath); count != 1 {
		t.Fatalf("agent members = %d, want 1", count)
	}
}
