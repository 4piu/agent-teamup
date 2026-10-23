//go:build acceptance

package at185

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestCodexBYOCQueueOnlyStaysShortAndBusyNormalWaits(t *testing.T) {
	r := newRoom(t)
	const subject = "18500011-0000-4000-8000-000000000011"
	home := filepath.Join(r.root, "home", ".codex")
	rollout := filepath.Join(home, "sessions", "2026", "10", "22", "rollout-2026-10-22T00-00-00-"+subject+".jsonl")
	writeFixture(t, rollout, []byte(fmt.Sprintf("{\"type\":\"session_meta\",\"payload\":{\"id\":%q,\"source\":\"exec\"}}\n", subject)), 0600)
	ordinal := 0
	activity := func(kind, turn string) {
		t.Helper()
		ordinal++
		file, err := os.OpenFile(rollout, os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		line := fmt.Sprintf("{\"timestamp\":%q,\"ordinal\":%d,\"type\":\"event_msg\",\"payload\":{\"type\":%q,\"turn_id\":%q}}\n", time.Now().UTC().Format(time.RFC3339Nano), ordinal, kind, turn)
		_, err = file.WriteString(line)
		closeErr := file.Close()
		if err != nil || closeErr != nil {
			t.Fatalf("rollout write: %v %v", err, closeErr)
		}
	}
	activity("task_started", "initial")
	activity("task_complete", "initial")
	queue := filepath.Join(r.root, "queue-records")
	fake := filepath.Join(r.root, "codex-queue-host")
	script := fmt.Sprintf("#!/bin/sh\nif [ \"$#\" -ne 5 ] || [ \"$1\" != queue ] || [ \"$2\" != --thread ] || [ \"$3\" != %q ] || [ \"$4\" != --message ]; then echo 'invalid controlled native queue arguments' >&2; exit 2; fi\nprintf '%%s\\036' \"$5\" >> %q\nprintf 'Queued message fixture-%%s for thread %%s.\\n' \"$$\" \"$3\"\n", subject, queue)
	writeFixture(t, fake, []byte(script), 0700)
	roomID, _ := r.status()
	cmd := exec.Command(r.executable(), "connector", "codex", "mcp", "--codex-bin", fake, "--expected-room-id", roomID)
	cmd.Dir = r.path
	cmd.Env = append(append([]string{}, r.env...), "CODEX_HOME="+home)
	stderr, err := os.Create(filepath.Join(r.root, "codex-byoc.stderr"))
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = stderr
	t.Cleanup(func() { _ = stderr.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "at185-codex-queue-host", Version: "1"}, nil).Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	call := func(name string, args map[string]any) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Meta: mcp.Meta{"threadId": subject}, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		var parts []string
		for _, part := range result.Content {
			if text, ok := part.(*mcp.TextContent); ok {
				parts = append(parts, text.Text)
			}
		}
		text := strings.Join(parts, "\n")
		if result.IsError {
			t.Fatalf("%s: %s", name, text)
		}
		return text
	}
	call("attach", map[string]any{"native_subject": subject, "source": "startup"})
	containsAll(t, call("join", map[string]any{"idempotency_key": "at185-codex-queue-join"}), "joined_ready")
	call("status", map[string]any{})
	member := r.member("Codex " + subject[:8])
	r.awaitActivity(member, "idle")
	queued := func() []string {
		data, err := os.ReadFile(queue)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			t.Fatal(err)
		}
		return strings.Split(strings.TrimSuffix(string(data), "\x1e"), "\x1e")
	}
	awaitQueue := func(n int) string {
		t.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for {
			prompts := queued()
			if len(prompts) >= n {
				t.Logf("Codex native queue #%d: %s", n, prompts[n-1])
				return prompts[n-1]
			}
			if time.Now().After(deadline) {
				t.Fatalf("no Codex native queue #%d", n)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	const firstBody = "AT185_CODEX_BYOC_IDLE_BODY"
	first := r.send(member, firstBody, "urgent")
	hintOnly(t, awaitQueue(1), "AT185_", firstBody)
	if state := r.state(first, member); state.State != "unread" || state.SeenAt != nil {
		t.Fatalf("queue presentation changed seen/ack: %+v", state)
	}
	call("acknowledge", map[string]any{"ids": []string{first}})
	activity("task_started", "busy")
	r.awaitActivity(member, "busy")
	const busyBody = "AT185_CODEX_BYOC_BUSY_BODY"
	second := r.send(member, busyBody, "normal")
	time.Sleep(2 * time.Second)
	if count := len(queued()); count != 1 {
		t.Fatalf("busy normal unexpectedly submitted native queue: %d", count)
	}
	activity("task_complete", "busy")
	r.awaitActivity(member, "idle")
	hintOnly(t, awaitQueue(2), "AT185_", busyBody)
	if state := r.state(second, member); state.State != "unread" || state.SeenAt != nil {
		t.Fatalf("deferred queue changed seen/ack: %+v", state)
	}
	call("acknowledge", map[string]any{"ids": []string{second}})
}
