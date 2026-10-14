//go:build linux

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/project"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type codexWakeTraceBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (trace *codexWakeTraceBuffer) Write(data []byte) (int, error) {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	return trace.buffer.Write(data)
}

func (trace *codexWakeTraceBuffer) snapshot() string {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	return trace.buffer.String()
}

func (trace *codexWakeTraceBuffer) wait(t *testing.T, stage string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		for _, line := range strings.Split(trace.snapshot(), "\n") {
			var record struct{ Component, Stage string }
			if json.Unmarshal([]byte(line), &record) == nil && record.Component == "codex" && record.Stage == stage {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no %s trace; stderr:\n%s", stage, trace.snapshot())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Decision: wait for a positively observed stale-hint drop before sending new
// normal mail. Serves: a previously outstanding wake must not strand later mail.
// Evidence: a busy Codex BYOC agent can acknowledge by ID without listing its
// inbox, then drop its held empty hint on idle. Alternative: sleep and check
// queue absence (a late old hint could rescue the test). Cost: opt-in trace
// capture and a fake rollout/queue, proving integration but not native reading.
func TestCodexNormalWakeAfterAcknowledgedHeldHintBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("connector process fixture")
	}
	harness := newRuntimeHarness(t)
	harness.env = append(harness.env, "TEAMUP_WAKE_TRACE=1", "TEAMUP_TEST_IDLE_TIMEOUT=30s")
	projectPath := harness.newProject(t, "codex-held-wake")
	harness.deferDown(t, projectPath)
	const subject = "123e4567-e89b-12d3-a456-426614174009"
	writeCodexSessionMeta(t, harness, subject, `"exec"`)
	rollout := filepath.Join(harness.root, "home", ".codex", "sessions", "2026", "09", "20", "rollout-2026-09-20T00-00-00-"+subject+".jsonl")
	ordinal := 0
	appendActivity := func(kind, turn string) {
		t.Helper()
		ordinal++
		file, err := os.OpenFile(rollout, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		line := fmt.Sprintf(`{"timestamp":%q,"ordinal":%d,"type":"event_msg","payload":{"type":%q,"turn_id":%q}}`+"\n", time.Now().UTC().Format(time.RFC3339Nano), ordinal, kind, turn)
		_, writeErr := file.WriteString(line)
		closeErr := file.Close()
		if writeErr != nil || closeErr != nil {
			t.Fatalf("append rollout: %v %v", writeErr, closeErr)
		}
	}
	appendActivity("task_started", "previous-turn")
	appendActivity("task_complete", "previous-turn")
	queueLog := filepath.Join(harness.root, "native-queue")
	binary := filepath.Join(harness.root, "fake-codex")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$@\" >> %q\nprintf 'Queued message fixture for thread %%s.\\n' \"$3\"\n", queueLog)
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	selected, err := project.Discover(context.Background(), projectPath)
	if err != nil {
		t.Fatal(err)
	}
	command := harness.command(projectPath, []string{"CODEX_HOME=" + filepath.Join(harness.root, "home", ".codex")},
		"connector", "codex", "mcp", "--codex-bin", binary, "--expected-room-id", selected.Binding.ProjectID)
	var trace codexWakeTraceBuffer
	command.Stderr = &trace
	client := connectCodexMCPCommand(t, command)
	joinCodexMCP(t, client, subject, "held-wake-join")
	var roster struct {
		Members []struct {
			ID   string `json:"id"`
			Name string `json:"display_name"`
		}
	}
	if err := json.Unmarshal([]byte(harness.mustRun(t, projectPath, "chat", "members", "--json")), &roster); err != nil {
		t.Fatal(err)
	}
	memberID := ""
	for _, member := range roster.Members {
		if member.Name == "Codex "+subject[:8] {
			memberID = member.ID
		}
	}
	var channels struct {
		Channels []struct {
			ID     string
			Global bool
		}
	}
	if err := json.Unmarshal([]byte(harness.mustRun(t, projectPath, "chat", "channels", "--json")), &channels); err != nil {
		t.Fatal(err)
	}
	channelID := ""
	for _, channel := range channels.Channels {
		if channel.Global {
			channelID = channel.ID
		}
	}
	if memberID == "" || channelID == "" {
		t.Fatal("missing member/global channel")
	}
	appendActivity("task_started", "held-turn")
	// Wait for this attachment to observe the new native turn, rather than
	// assuming that an old rollout record establishes current busy state.
	busyDeadline := time.Now().Add(10 * time.Second)
	for {
		var current struct {
			Members []struct {
				ID       string `json:"id"`
				Activity struct {
					Status     string `json:"status"`
					Historical bool   `json:"historical"`
				} `json:"activity"`
			}
		}
		data := harness.mustRun(t, projectPath, "chat", "members", "--json")
		if err := json.Unmarshal([]byte(data), &current); err != nil {
			t.Fatal(err)
		}
		busy := false
		for _, member := range current.Members {
			if member.ID == memberID && member.Activity.Status == "busy" && !member.Activity.Historical {
				busy = true
			}
		}
		if busy {
			break
		}
		if time.Now().After(busyDeadline) {
			t.Fatalf("new turn was not observed busy: %s; trace=%s", data, trace.snapshot())
		}
		time.Sleep(20 * time.Millisecond)
	}
	send := func(body string) string {
		t.Helper()
		var result struct{ Message struct{ ID string } }
		data := harness.mustRun(t, projectPath, "chat", "send", "--channel", channelID, "--to", memberID, "--text", body, "--json")
		if err := json.Unmarshal([]byte(data), &result); err != nil || result.Message.ID == "" {
			t.Fatalf("send: %s %v", data, err)
		}
		return result.Message.ID
	}
	call := func(name string, arguments map[string]any) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		result, err := client.CallTool(ctx, &mcp.CallToolParams{Name: name, Meta: mcp.Meta{"threadId": subject}, Arguments: arguments})
		if err != nil || result == nil || result.IsError {
			t.Fatalf("%s: %+v %v", name, result, err)
		}
		return externalMailboxMCPText(t, result)
	}
	first := send("first private body")
	trace.wait(t, "deferred")
	if _, err := os.Stat(queueLog); !os.IsNotExist(err) {
		t.Fatalf("busy wake entered native: %v", err)
	}
	// A by-ID read and ack do not call inbox, so they cannot accidentally clear
	// outstanding through NoteInboxRead instead of the zero-unread settle path.
	if text := call("message", map[string]any{"id": first}); !strings.Contains(text, "first private body") {
		t.Fatalf("message body missing: %s", text)
	}
	if text := call("acknowledge", map[string]any{"ids": []string{first}}); !strings.Contains(text, `"state":"acknowledged"`) {
		t.Fatalf("ack failed: %s", text)
	}
	appendActivity("task_complete", "held-turn")
	trace.wait(t, "dropped_empty")
	if _, err := os.Stat(queueLog); !os.IsNotExist(err) {
		t.Fatalf("empty stale hint entered native: %v", err)
	}
	second := send("second private body")
	trace.wait(t, "queue_result")
	data, err := os.ReadFile(queueLog)
	if err != nil || strings.Count(string(data), "queue\n--thread\n"+subject+"\n--message\n") != 1 || !strings.Contains(string(data), "Teamup: 1 unread") || strings.Contains(string(data), "private body") {
		t.Fatalf("new normal wake not content-free/thread-addressed: %q %v", data, err)
	}
	if text := call("message", map[string]any{"id": second}); !strings.Contains(text, "second private body") {
		t.Fatalf("new mail missing: %s", text)
	}
	if strings.Contains(trace.snapshot(), "private body") {
		t.Fatal("trace contained message content")
	}
	serverLog, err := os.ReadFile(filepath.Join(projectPath, ".teamup", "logs", "server.stderr.log"))
	if err != nil {
		t.Fatal(err)
	}
	emitted, settled := 0, 0
	for _, line := range strings.Split(string(serverLog), "\n") {
		var record struct{ Component, Stage string }
		if json.Unmarshal([]byte(line), &record) == nil && record.Component == "server" {
			if record.Stage == "emitted" {
				emitted++
			}
			if record.Stage == "settled_empty" {
				settled++
			}
		}
	}
	if emitted < 2 || settled < 1 || strings.Contains(string(serverLog), "private body") {
		t.Fatalf("missing or content-bearing server observations: %s", serverLog)
	}
}
