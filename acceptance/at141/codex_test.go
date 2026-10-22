//go:build acceptance

package at141

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// codex is a BYOC Codex conversation: the real `connector codex mcp` process
// with a fake Codex binary that queues each wake-up line onto the thread, or
// refuses while the refuse flag file exists.
type codex struct {
	t        *testing.T
	threadID string
	memberID string
	session  *mcp.ClientSession
	queueLog string
	refuse   string
}

func (r *room) joinCodex(threadID string) *codex {
	r.t.Helper()
	sessions := filepath.Join(r.root, "home", ".codex", "sessions", "2026", "10", "22")
	if err := os.MkdirAll(sessions, 0o700); err != nil {
		r.t.Fatal(err)
	}
	// The thread's rollout: a finished turn, so the connector sees it idle.
	rollout := filepath.Join(sessions, "rollout-2026-10-22T00-00-00-"+threadID+".jsonl")
	now := time.Now().UTC().Format(time.RFC3339Nano)
	body := `{"type":"session_meta","payload":{"id":"` + threadID + `","source":"exec"}}` + "\n" +
		fmt.Sprintf(`{"timestamp":%q,"ordinal":1,"type":"event_msg","payload":{"type":"task_started","turn_id":"turn-0"}}`, now) + "\n" +
		fmt.Sprintf(`{"timestamp":%q,"ordinal":2,"type":"event_msg","payload":{"type":"task_complete","turn_id":"turn-0"}}`, now) + "\n"
	if err := os.WriteFile(rollout, []byte(body), 0o600); err != nil {
		r.t.Fatal(err)
	}
	c := &codex{t: r.t, threadID: threadID, queueLog: filepath.Join(r.root, "codex-queue-"+threadID[:8]+".log"),
		refuse: filepath.Join(r.root, "codex-refuse-"+threadID[:8])}
	fake := filepath.Join(r.root, "fake-codex-"+threadID[:8])
	script := "#!/bin/sh\nif [ -e '" + c.refuse + "' ]; then echo 'error: thread is not accepting input' >&2; exit 1; fi\n" +
		"printf '%s\\n' \"$5\" >> '" + c.queueLog + "'\nprintf 'Queued message sub-%s for thread %s.\\n' \"$$\" \"$3\"\n"
	if err := os.WriteFile(fake, []byte(script), 0o700); err != nil {
		r.t.Fatal(err)
	}
	command := r.command(r.path, []string{"CODEX_HOME=" + filepath.Join(r.root, "home", ".codex")},
		"connector", "codex", "mcp", "--codex-bin", fake, "--expected-room-id", r.roomID())
	stderr, err := os.Create(filepath.Join(r.root, "codex-connector-"+threadID[:8]+".stderr"))
	if err != nil {
		r.t.Fatal(err)
	}
	command.Stderr = stderr
	r.t.Cleanup(func() { _ = stderr.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "at141-acceptance-codex", Version: "1"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: command}, nil)
	if err != nil {
		r.t.Fatal(err)
	}
	c.session = session
	r.t.Cleanup(func() { _ = session.Close() })
	c.call("attach", map[string]any{"native_subject": threadID, "source": "startup"})
	joined := c.call("join", map[string]any{"idempotency_key": "at141-codex-join"})
	if !strings.Contains(joined, `"joined_ready"`) {
		r.t.Fatalf("codex join: %s", joined)
	}
	c.memberID = r.memberID("Codex " + threadID[:8])
	time.Sleep(2 * time.Second) // let the connector observe the idle rollout
	return c
}

func (c *codex) call(tool string, arguments map[string]any) string {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	result, err := c.session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Meta: mcp.Meta{"threadId": c.threadID}, Arguments: arguments})
	if err != nil {
		c.t.Fatalf("%s: %v", tool, err)
	}
	var parts []string
	for _, content := range result.Content {
		if text, ok := content.(*mcp.TextContent); ok {
			parts = append(parts, text.Text)
		}
	}
	if result.IsError {
		c.t.Fatalf("%s: %s", tool, strings.Join(parts, "\n"))
	}
	return strings.Join(parts, "\n")
}

func (c *codex) queued() int {
	data, err := os.ReadFile(c.queueLog)
	if err != nil {
		return 0
	}
	return len(strings.Split(strings.TrimSpace(string(data)), "\n"))
}

func (c *codex) expectQueued(n int, within time.Duration, what string) {
	c.t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if c.queued() >= n {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	c.t.Fatalf("%s: %d wake-ups queued, want %d", what, c.queued(), n)
}

func (c *codex) acknowledge(id string) {
	c.t.Helper()
	c.call("inbox", map[string]any{})
	c.call("acknowledge", map[string]any{"ids": []string{id}})
}

// T-12 (AT-141 A3/A4): T-10 for the Codex BYOC connector. A refused queue
// makes wake_health and an owner notice appear within 10 s, with the log
// lines; the next queued wake clears the warning.
func TestT12FailedCodexWakeIsVisible(t *testing.T) {
	r := newRoom(t)
	c := r.joinCodex("41000000-0000-4000-8000-000000000012")
	displayName := "Codex " + c.threadID[:8]
	first := r.send(c.memberID, "AT-141 T-12 baseline", "urgent")
	c.expectQueued(1, 10*time.Second, "T-12 baseline wake")
	c.acknowledge(first)
	time.Sleep(2 * time.Second)
	if err := os.WriteFile(c.refuse, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	const failedText = "AT-141 T-12 sent while Codex refuses input"
	failed := r.send(c.memberID, failedText, "urgent")
	health := r.awaitWarning(c.memberID, 10*time.Second, "failed", "uncertain")
	notice := r.noticeAbout(c.memberID, displayName)
	logged := r.wakeLog(c.memberID)
	if health == nil {
		t.Errorf("T-12: no failed or uncertain wake_health on %s within 10 s of a refused Codex queue", c.memberID)
	}
	if notice == nil {
		t.Errorf("T-12: no owner notice about %s within 10 s", displayName)
	}
	if !hasFailureLine(logged) {
		t.Errorf("T-12: no failed or uncertain line in %s; lines: %q", r.wakeLogPath(c.memberID), logged)
	}
	if t.Failed() {
		return
	}
	_ = os.Remove(c.refuse)
	const clearedText = "AT-141 T-12 after Codex accepts input again"
	cleared := r.send(c.memberID, clearedText, "urgent")
	c.expectQueued(2, 30*time.Second, "T-12 a wake after Codex accepts input again")
	if !r.awaitCleared(c.memberID, 10*time.Second) {
		t.Errorf("T-12: wake_health is still set after a queued wake: %v", r.wakeHealth(c.memberID))
	}
	r.checkWakeLogSafety(c.memberID, failedText, clearedText)
	c.acknowledge(failed)
	c.acknowledge(cleared)
}
