//go:build linux

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A Codex BYOC member that read and acknowledged its inbox in one turn and
// went idle must be woken again by the next normal message. This replays the
// live 2026-10-11 sequence with the real core and connector and a fake queue.
func TestCodexBYOCNormalWakeAfterReadTurnBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping connector process fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	harness.env = append(harness.env, "TEAMUP_TEST_IDLE_TIMEOUT=60s")
	t.Setenv("TEAMUP_TEST_IDLE_TIMEOUT", "60s")
	projectPath := harness.newProject(t, "codex-wake-sequence")
	harness.deferDown(t, projectPath)

	threadID := "123e4567-e89b-12d3-a456-426614174002"
	writeCodexSessionMeta(t, harness, threadID, `"exec"`)
	rollout := filepath.Join(harness.root, "home", ".codex", "sessions", "2026", "09", "20", "rollout-2026-09-20T00-00-00-"+threadID+".jsonl")
	ordinal := 0
	appendRecord := func(kind, turn string) {
		t.Helper()
		ordinal++
		file, err := os.OpenFile(rollout, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		line := fmt.Sprintf(`{"timestamp":%q,"ordinal":%d,"type":"event_msg","payload":{"type":%q,"turn_id":%q}}`+"\n",
			time.Now().UTC().Format(time.RFC3339Nano), ordinal, kind, turn)
		if _, err := file.WriteString(line); err != nil {
			t.Fatal(err)
		}
	}
	appendRecord("task_started", "turn-0")
	appendRecord("task_complete", "turn-0")

	// The fake queue records each wake-up line it is given.
	queueLog := filepath.Join(harness.root, "queue.log")
	fakeCodex := filepath.Join(harness.root, "fake-codex")
	script := "#!/bin/sh\nprintf '%s\\n' \"$5\" >> '" + queueLog + "'\nprintf 'Queued message sub-%s for thread %s.\\n' \"$$\" \"$3\"\n"
	if err := os.WriteFile(fakeCodex, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	queued := func() []string {
		data, err := os.ReadFile(queueLog)
		if err != nil {
			return nil
		}
		return strings.Split(strings.TrimSpace(string(data)), "\n")
	}
	waitQueued := func(want int, why string) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if len(queued()) >= want {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("%s: queued wake-ups = %q, want %d", why, queued(), want)
	}

	session := connectCodexMCPProcess(t, harness, projectPath, fakeCodex)
	call := func(name string, arguments map[string]any) *mcp.CallToolResult {
		t.Helper()
		result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Meta: mcp.Meta{"threadId": threadID}, Arguments: arguments})
		if err != nil || result.IsError {
			encoded, _ := json.Marshal(result)
			t.Fatalf("%s failed: err=%v result=%s", name, err, encoded)
		}
		return result
	}
	call("attach", map[string]any{"native_subject": threadID, "source": "startup"})
	joinCodexMCP(t, session, threadID, "wake-sequence-join")

	var room struct {
		Members []struct {
			ID          string `json:"id"`
			DisplayName string `json:"display_name"`
		} `json:"members"`
		Channels []struct {
			ID     string `json:"id"`
			Global bool   `json:"global"`
		} `json:"channels"`
	}
	if err := json.Unmarshal([]byte(harness.mustRun(t, projectPath, "chat", "snapshot", "--json")), &room); err != nil {
		t.Fatal(err)
	}
	memberID, channelID := "", ""
	for _, member := range room.Members {
		if member.DisplayName == "Codex "+threadID[:8] {
			memberID = member.ID
		}
	}
	for _, channel := range room.Channels {
		if channel.Global {
			channelID = channel.ID
		}
	}
	if memberID == "" || channelID == "" {
		t.Fatalf("room = %+v", room)
	}
	send := func(key string) string {
		t.Helper()
		var sent struct {
			Message struct {
				ID string `json:"id"`
			} `json:"message"`
		}
		output := harness.mustRun(t, projectPath, "chat", "send", "--channel", channelID, "--to", memberID,
			"--text", "wake probe "+key, "--priority", "normal", "--idempotency-key", key, "--json")
		if err := json.Unmarshal([]byte(output), &sent); err != nil || sent.Message.ID == "" {
			t.Fatalf("send %s: %v\n%s", key, err, output)
		}
		return sent.Message.ID
	}
	// Let the connector observe the idle rollout before the first message.
	time.Sleep(2 * time.Second)

	first := send("wake-probe-1")
	waitQueued(1, "first normal message while idle")

	// The queued wake-up starts a turn: the agent lists its inbox, reads and
	// acknowledges the message, replies, and the turn ends.
	appendRecord("task_started", "turn-1")
	time.Sleep(1500 * time.Millisecond)
	call("inbox", map[string]any{})
	call("acknowledge", map[string]any{"ids": []string{first}})
	appendRecord("task_complete", "turn-1")
	time.Sleep(2 * time.Second)

	send("wake-probe-2")
	waitQueued(2, "second normal message after a read-and-acknowledge turn")
}

// A wake-up the connector drops because the agent already acknowledged
// everything must not leave the server believing a wake-up is outstanding:
// the next normal message still wakes the idle agent. Here the agent reads by
// message ID during a busy turn and never lists its inbox.
func TestCodexBYOCNormalWakeAfterDroppedStaleHintBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping connector process fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	harness.env = append(harness.env, "TEAMUP_TEST_IDLE_TIMEOUT=60s")
	t.Setenv("TEAMUP_TEST_IDLE_TIMEOUT", "60s")
	projectPath := harness.newProject(t, "codex-wake-dropped")
	harness.deferDown(t, projectPath)

	threadID := "123e4567-e89b-12d3-a456-426614174003"
	writeCodexSessionMeta(t, harness, threadID, `"exec"`)
	rollout := filepath.Join(harness.root, "home", ".codex", "sessions", "2026", "09", "20", "rollout-2026-09-20T00-00-00-"+threadID+".jsonl")
	ordinal := 0
	appendRecord := func(kind, turn string) {
		t.Helper()
		ordinal++
		file, err := os.OpenFile(rollout, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		line := fmt.Sprintf(`{"timestamp":%q,"ordinal":%d,"type":"event_msg","payload":{"type":%q,"turn_id":%q}}`+"\n",
			time.Now().UTC().Format(time.RFC3339Nano), ordinal, kind, turn)
		if _, err := file.WriteString(line); err != nil {
			t.Fatal(err)
		}
	}
	appendRecord("task_started", "turn-0")
	appendRecord("task_complete", "turn-0")
	queueLog := filepath.Join(harness.root, "queue.log")
	fakeCodex := filepath.Join(harness.root, "fake-codex")
	script := "#!/bin/sh\nprintf '%s\\n' \"$5\" >> '" + queueLog + "'\nprintf 'Queued message sub-%s for thread %s.\\n' \"$$\" \"$3\"\n"
	if err := os.WriteFile(fakeCodex, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	queued := func() []string {
		data, err := os.ReadFile(queueLog)
		if err != nil {
			return nil
		}
		return strings.Split(strings.TrimSpace(string(data)), "\n")
	}
	session := connectCodexMCPProcess(t, harness, projectPath, fakeCodex)
	call := func(name string, arguments map[string]any) {
		t.Helper()
		result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Meta: mcp.Meta{"threadId": threadID}, Arguments: arguments})
		if err != nil || result.IsError {
			encoded, _ := json.Marshal(result)
			t.Fatalf("%s failed: err=%v result=%s", name, err, encoded)
		}
	}
	call("attach", map[string]any{"native_subject": threadID, "source": "startup"})
	joinCodexMCP(t, session, threadID, "wake-dropped-join")
	var room struct {
		Members []struct {
			ID          string `json:"id"`
			DisplayName string `json:"display_name"`
		} `json:"members"`
		Channels []struct {
			ID     string `json:"id"`
			Global bool   `json:"global"`
		} `json:"channels"`
	}
	if err := json.Unmarshal([]byte(harness.mustRun(t, projectPath, "chat", "snapshot", "--json")), &room); err != nil {
		t.Fatal(err)
	}
	memberID, channelID := "", ""
	for _, member := range room.Members {
		if member.DisplayName == "Codex "+threadID[:8] {
			memberID = member.ID
		}
	}
	for _, channel := range room.Channels {
		if channel.Global {
			channelID = channel.ID
		}
	}
	send := func(key string) string {
		t.Helper()
		var sent struct {
			Message struct {
				ID string `json:"id"`
			} `json:"message"`
		}
		output := harness.mustRun(t, projectPath, "chat", "send", "--channel", channelID, "--to", memberID,
			"--text", "wake probe "+key, "--priority", "normal", "--idempotency-key", key, "--json")
		if err := json.Unmarshal([]byte(output), &sent); err != nil || sent.Message.ID == "" {
			t.Fatalf("send %s: %v\n%s", key, err, output)
		}
		return sent.Message.ID
	}
	time.Sleep(2 * time.Second)
	// A busy turn: the connector holds the hint for the first message.
	appendRecord("task_started", "turn-1")
	time.Sleep(1500 * time.Millisecond)
	first := send("wake-dropped-1")
	time.Sleep(1 * time.Second)
	// The agent handles it by ID, without listing its inbox, then the turn
	// ends. The held hint now finds nothing unread and is dropped.
	call("message", map[string]any{"id": first})
	call("acknowledge", map[string]any{"ids": []string{first}})
	appendRecord("task_complete", "turn-1")
	time.Sleep(2 * time.Second)
	if got := queued(); len(got) != 0 {
		t.Fatalf("a hint for acknowledged mail was queued: %q", got)
	}
	send("wake-dropped-2")
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && len(queued()) == 0 {
		time.Sleep(100 * time.Millisecond)
	}
	if got := queued(); len(got) != 1 {
		t.Fatalf("the next normal message did not wake the idle agent: queued %q", got)
	}
}
