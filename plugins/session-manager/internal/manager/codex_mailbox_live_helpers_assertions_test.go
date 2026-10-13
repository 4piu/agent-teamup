//go:build linux

package manager

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
)

func TestLiveCodexMailboxAdmissionAssertion(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(map[string]any, map[string]any)
		valid  bool
	}{
		{"unread admission", func(_, _ map[string]any) {}, true},
		{"old delivery receipt", func(admission, _ map[string]any) { admission["recipient_results"] = nil }, false},
		{"wrong channel", func(_, message map[string]any) { message["channel_id"] = "chn_other" }, false},
		{"wrong recipient", func(_, message map[string]any) { message["recipient_member_ids"] = []string{"mem_other"} }, false},
		{"wrong priority", func(_, message map[string]any) { message["priority"] = "normal" }, false},
		{"wrong body", func(_, message map[string]any) { message["content"] = map[string]string{"text": "other"} }, false},
		{"not tracked", func(_, message map[string]any) { message["read_state"] = nil }, false},
		{"wrong read recipient", func(_, message map[string]any) {
			message["read_state"] = []any{map[string]string{"member_id": "mem_other", "state": "unread"}}
		}, false},
		{"not unread", func(_, message map[string]any) {
			message["read_state"] = []any{map[string]string{"member_id": "mem_a", "state": "closed"}}
		}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			message := map[string]any{
				"id": "msg_a", "channel_id": "chn_a", "recipient_member_ids": []string{"mem_a"}, "priority": "priority",
				"content":    map[string]string{"text": "private mailbox text"},
				"read_state": []any{map[string]string{"member_id": "mem_a", "state": "unread"}},
			}
			admission := map[string]any{"message": message}
			test.mutate(admission, message)
			data, err := json.Marshal(admission)
			if err != nil {
				t.Fatal(err)
			}
			_, err = decodeLiveCodexMailboxAdmission(string(data), "chn_a", "mem_a", "private mailbox text", "priority")
			if (err == nil) != test.valid {
				t.Fatalf("valid=%t err=%v", test.valid, err)
			}
		})
	}
}

func TestLiveCodexMailboxStateAssertion(t *testing.T) {
	for _, test := range []struct {
		name, id, member, state, timestamp, want string
		valid                                    bool
	}{
		{"unread is not acknowledged", "msg_a", "mem_a", "unread", "", "unread", true},
		{"closed is not acknowledged", "msg_a", "mem_a", "closed", "", "closed", true},
		{"acknowledged", "msg_a", "mem_a", "acknowledged", "2026-10-13T03:00:00Z", "acknowledged", true},
		{"wrong message", "msg_other", "mem_a", "acknowledged", "2026-10-13T03:00:00Z", "", false},
		{"wrong member", "msg_a", "mem_other", "acknowledged", "2026-10-13T03:00:00Z", "", false},
		{"missing timestamp", "msg_a", "mem_a", "acknowledged", "", "", false},
		{"invalid state", "msg_a", "mem_a", "succeeded", "", "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			data, _ := json.Marshal(map[string]any{"id": test.id, "read_state": []any{
				map[string]string{"member_id": test.member, "state": test.state, "acknowledged_at": test.timestamp},
			}})
			var message liveCodexMailboxDocument
			if err := json.Unmarshal(data, &message); err != nil {
				t.Fatal(err)
			}
			state, err := liveCodexMailboxState(message, "msg_a", "mem_a")
			if (err == nil) != test.valid || state != test.want {
				t.Fatalf("state=%q err=%v", state, err)
			}
		})
	}
}

func TestLiveCodexQueueObserver(t *testing.T) {
	artifacts := t.TempDir()
	// Paths deliberately contain shell metacharacters. MCP need not forward
	// any observer environment for the executable to delegate correctly.
	real := filepath.Join(artifacts, "real codex '$&")
	const fake = `#!/bin/sh
if [ "$1" = "queue" ]; then
    if [ "$5" = "raw" ]; then printf 'first\nsecond\n\n'; exit 0; fi
    printf 'Queued message submission_a for thread %s.\n' "$3"
    if [ "$5" = "fail" ]; then exit 7; fi
else
    printf '%s\n' "$@"
fi
`
	if err := os.WriteFile(real, []byte(fake), 0o700); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(artifacts, "queue log '$&")
	observer := installLiveCodexQueueObserver(t, artifacts, real, log)
	command := exec.Command(observer, "--version", "argument with spaces")
	command.Env = []string{}
	if output, err := command.Output(); err != nil || string(output) != "--version\nargument with spaces\n" {
		t.Fatalf("non-queue delegation: %q %v", output, err)
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Fatalf("non-queue command wrote a queue receipt: %v", err)
	}
	command = exec.Command(observer, "queue", "--thread", "thread_a", "--message", "content-free summary")
	command.Env = []string{}
	if output, err := command.Output(); err != nil || string(output) != "Queued message submission_a for thread thread_a.\n" {
		t.Fatalf("queue delegation: %q %v", output, err)
	}
	before, err := os.ReadFile(log)
	if err != nil || !liveCodexQueueObserved(string(before), "thread_a") || liveCodexQueueObserved(string(before), "thread_other") {
		t.Fatalf("exact queue observation: %q %v", before, err)
	}
	command = exec.Command(observer, "queue", "--thread", "thread_failed", "--message", "fail")
	command.Env = []string{}
	if _, err := command.Output(); err == nil || command.ProcessState.ExitCode() != 7 {
		t.Fatalf("queue exit status was not preserved: %v", err)
	}
	after, err := os.ReadFile(log)
	if err != nil || string(after) != string(before) {
		t.Fatalf("failed queue wrote a successful observation: %q %v", after, err)
	}
	command = exec.Command(observer, "queue", "--thread", "thread_raw", "--message", "raw")
	command.Env = []string{"PATH=/usr/bin:/bin"}
	if output, err := command.Output(); err != nil || string(output) != "first\nsecond\n\n" {
		t.Fatalf("queue stdout bytes were changed: %q %v", output, err)
	}
	if spoolFiles, err := filepath.Glob(log + ".stdout.*"); err != nil || len(spoolFiles) != 0 {
		t.Fatalf("queue stdout spool was not cleaned: %v %v", spoolFiles, err)
	}
	for _, malformed := range []string{
		"Queued message  for thread thread_a.", "Queued message two tokens for thread thread_a.",
		"Queued message a for thread thread_a. extra", "not a queue receipt",
	} {
		if liveCodexQueueObserved(malformed, "thread_a") {
			t.Fatalf("malformed queue receipt accepted: %q", malformed)
		}
	}
}

func TestLiveCodexMailboxHistoryAssertion(t *testing.T) {
	message := liveCodexMailboxDocument{ID: "msg_a", Marker: "unique-mail-marker"}
	message.Content.Text = "private mailbox text"
	for _, test := range []struct {
		name, thread, user, server, tool, status, toolText string
		errorValue                                         any
		valid                                              bool
	}{
		{"mailbox", "thread_a", "Teamup: 1 unread. Read inbox.", "teamup", "inbox", "completed", "[msg_a] private mailbox text", nil, true},
		{"wrong thread", "thread_other", "Teamup: 1 unread. Read inbox.", "teamup", "inbox", "completed", "[msg_a] private mailbox text", nil, false},
		{"body pushed", "thread_a", "Teamup: 1 unread. Read inbox. private mailbox text", "teamup", "inbox", "completed", "[msg_a] private mailbox text", nil, false},
		{"marker pushed", "thread_a", "Teamup: 1 unread. Read inbox. unique-mail-marker", "teamup", "inbox", "completed", "[msg_a] private mailbox text", nil, false},
		{"no wake", "thread_a", "manual prompt", "teamup", "inbox", "completed", "[msg_a] private mailbox text", nil, false},
		{"wrong server", "thread_a", "Teamup: 1 unread. Read inbox.", "other", "inbox", "completed", "[msg_a] private mailbox text", nil, false},
		{"not inbox", "thread_a", "Teamup: 1 unread. Read inbox.", "teamup", "history", "completed", "[msg_a] private mailbox text", nil, false},
		{"incomplete tool", "thread_a", "Teamup: 1 unread. Read inbox.", "teamup", "inbox", "inProgress", "[msg_a] private mailbox text", nil, false},
		{"failed tool", "thread_a", "Teamup: 1 unread. Read inbox.", "teamup", "inbox", "completed", "[msg_a] private mailbox text", "failed", false},
		{"wrong message", "thread_a", "Teamup: 1 unread. Read inbox.", "teamup", "inbox", "completed", "[msg_other] private mailbox text", nil, false},
		{"message ID prefix only", "thread_a", "Teamup: 1 unread. Read inbox.", "teamup", "inbox", "completed", "[msg_another] private mailbox text", nil, false},
		{"excerpt only", "thread_a", "Teamup: 1 unread. Read inbox.", "teamup", "inbox", "completed", "[msg_a] private", nil, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			items, err := json.Marshal([]any{
				map[string]any{"type": "reasoning", "content": []string{"unrelated"}},
				map[string]any{"type": "userMessage", "content": []any{map[string]string{"type": "inputText", "text": test.user}}},
				map[string]any{"type": "mcpToolCall", "server": test.server, "tool": test.tool, "status": test.status, "error": test.errorValue,
					"arguments": map[string]string{"text": "[msg_a] private mailbox text"},
					"result":    map[string]any{"content": []any{map[string]string{"type": "text", "text": test.toolText}}}},
			})
			if err != nil {
				t.Fatal(err)
			}
			thread := codex.Thread{ID: test.thread, Turns: []codex.Turn{{ID: "turn_a", Items: items}}}
			if err = checkLiveCodexMailboxHistory(thread, "thread_a", message); (err == nil) != test.valid {
				t.Fatalf("valid=%t err=%v", test.valid, err)
			}
		})
	}
}

func TestLiveCodexMailboxPriorityWakeAssertion(t *testing.T) {
	message := liveCodexMailboxDocument{ID: "msg_a", Priority: "priority"}
	message.Content.Text = "private priority text"
	for _, test := range []struct {
		name  string
		wakes []string
		valid bool
	}{
		{"unrelated normal wake", []string{"Teamup: 1 unread. Read inbox."}, false},
		{"unrelated priority wake", []string{"Teamup: 1 unread (1 priority); priority IDs: msg_other. Read inbox."}, false},
		{"message ID prefix only", []string{"Teamup: 1 unread (1 priority); priority IDs: msg_another. Read inbox."}, false},
		{"ID outside priority hints", []string{"Teamup: 1 unread; from msg_a. Read inbox."}, false},
		{"exact priority wake", []string{"Teamup: 1 unread (1 priority); priority IDs: msg_a. Read inbox."}, true},
		{"exact among coalesced hints", []string{"Teamup: 3 unread (3 priority); priority IDs: msg_other, msg_a, msg_third; +more. Read inbox."}, true},
		{"unrelated then exact", []string{"Teamup: 1 unread. Read inbox.", "Teamup: 1 unread (1 priority); priority IDs: msg_a. Read inbox."}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			items := make([]any, 0, len(test.wakes)+1)
			for _, wake := range test.wakes {
				items = append(items, map[string]any{"type": "userMessage", "content": []any{map[string]string{"type": "inputText", "text": wake}}})
			}
			// A prompt-driven inbox read may succeed even if this message's
			// wake never arrived. It must not qualify an unrelated summary.
			items = append(items, map[string]any{"type": "mcpToolCall", "server": "teamup", "tool": "inbox", "status": "completed",
				"result": map[string]any{"content": []any{map[string]string{"type": "text", "text": "[msg_a] private priority text"}}}})
			data, err := json.Marshal(items)
			if err != nil {
				t.Fatal(err)
			}
			thread := codex.Thread{ID: "thread_a", Turns: []codex.Turn{{ID: "turn_a", Items: data}}}
			if err = checkLiveCodexMailboxHistory(thread, "thread_a", message); (err == nil) != test.valid {
				t.Fatalf("valid=%t err=%v", test.valid, err)
			}
		})
	}
}
