//go:build linux

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/project"
)

// Drive all four shipping agent surfaces against a real disposable core: a
// send attaches files by absolute path, and reads list each attachment with
// the absolute path of its stored file.
func TestFourHarnessAttachmentsBlackBox(t *testing.T) {
	for _, name := range []string{"codex", "claude", "copilot", "opencode"} {
		t.Run(name, func(t *testing.T) {
			harness := newRuntimeHarness(t)
			root := harness.newProject(t, "attachments-"+name)
			harness.deferDown(t, root)
			harness.mustRun(t, root, "server", "up", "-d")
			selected, err := project.Discover(context.Background(), root)
			if err != nil {
				t.Fatal(err)
			}
			call := roomAdminHarness(t, harness, root, name, selected.Binding.ProjectID)
			status, failure := call("status", map[string]any{})
			if failure != "" {
				t.Fatal(failure)
			}
			var identity struct {
				MemberID   string `json:"member_id"`
				Attachment struct {
					MemberID string `json:"member_id"`
				} `json:"attachment"`
			}
			// P4b-own (connector.md §4.3, §5): the Claude own session has no
			// route here, so its status ends with `Recent problems:` carrying
			// the no-route diagnostic; the receipt before it is unchanged.
			receiptText, problems, hasProblems := strings.Cut(status, "\nRecent problems:")
			if name == "claude" && (!hasProblems || !strings.Contains(problems, "Claude Code offers no way to receive mail in this session; read it with the inbox tool.")) {
				t.Fatalf("with no route the status shows the no-route diagnostic under Recent problems: %s", status)
			}
			if err := json.Unmarshal([]byte(blackboxReceiptJSON(t, strings.TrimSpace(receiptText))), &identity); err != nil {
				t.Fatal(err)
			}
			if identity.MemberID == "" {
				identity.MemberID = identity.Attachment.MemberID
			}
			roster, err := decodeLiveRoster([]byte(harness.mustRun(t, root, "chat", "members", "--json")), []byte(harness.mustRun(t, root, "chat", "channels", "--json")), true)
			if err != nil {
				t.Fatal(err)
			}
			files := t.TempDir()
			logPath, pngPath := filepath.Join(files, "server.log"), filepath.Join(files, "screen shot.png")
			logData, pngData := []byte("disk quota exceeded\n"), []byte("\x89PNG\r\n\x1a\nfixture")
			if err := os.WriteFile(logPath, logData, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(pngPath, pngData, 0o600); err != nil {
				t.Fatal(err)
			}
			send := map[string]any{"idempotency_key": "attach-1", "channel_id": roster.globalID,
				"recipient_member_ids": []string{identity.MemberID}, "text": "", "attachment_paths": []string{logPath, pngPath}}
			sent, failure := call("send", send)
			if failure != "" {
				t.Fatalf("send: %s", failure)
			}
			var receipt struct {
				Replayed bool `json:"idempotency_replayed"`
				Message  struct {
					ID          string `json:"id"`
					Attachments []struct {
						ID        string `json:"id"`
						FileName  string `json:"file_name"`
						MediaType string `json:"media_type"`
					} `json:"attachments"`
				} `json:"message"`
			}
			if err := json.Unmarshal([]byte(blackboxReceiptJSON(t, sent)), &receipt); err != nil {
				t.Fatal(err)
			}
			got := receipt.Message.Attachments
			if len(got) != 2 || got[0].FileName != "server.log" || got[1].FileName != "screen shot.png" || got[1].MediaType != "image/png" {
				t.Fatalf("receipt attachments: %s", sent)
			}
			// A retry with the same key and unchanged files replays.
			again, failure := call("send", send)
			if failure != "" || !strings.Contains(again, `"idempotency_replayed":true`) {
				t.Fatalf("replay: %s %s", again, failure)
			}
			read, failure := call("message", map[string]any{"id": receipt.Message.ID})
			if failure != "" {
				t.Fatal(failure)
			}
			for index, data := range [][]byte{logData, pngData} {
				line := regexp.MustCompile(`\[attachment ` + got[index].ID + ` · [^\n]* · (/[^\n]*)\]`).FindStringSubmatch(read)
				if line == nil {
					t.Fatalf("no attachment line for %s: %s", got[index].ID, read)
				}
				stored, err := os.ReadFile(line[1])
				if err != nil || !bytes.Equal(stored, data) {
					t.Fatalf("path %s: %v", line[1], err)
				}
			}
			// The owner lists and removes from the CLI; the agent then sees
			// the removal, and the file is gone.
			var listed struct {
				TotalBytes  string `json:"total_bytes"`
				Attachments []struct {
					ID string `json:"id"`
				} `json:"attachments"`
			}
			if err := json.Unmarshal([]byte(harness.mustRun(t, root, "chat", "attachments", "--channel", roster.globalID, "--json")), &listed); err != nil {
				t.Fatal(err)
			}
			if len(listed.Attachments) != 2 || listed.TotalBytes != fmt.Sprint(len(logData)+len(pngData)) || listed.Attachments[0].ID != got[0].ID {
				t.Fatalf("listed: %+v", listed)
			}
			harness.mustRun(t, root, "chat", "remove-attachment", got[0].ID, "--yes")
			read, failure = call("message", map[string]any{"id": receipt.Message.ID})
			if failure != "" || !strings.Contains(read, "[attachment "+got[0].ID+" · server.log · removed by the owner]") {
				t.Fatalf("after removal: %s %s", read, failure)
			}
			// Paths are checked before anything is sent.
			for _, bad := range []string{"relative.log", files, filepath.Join(files, "missing.log")} {
				send["idempotency_key"], send["attachment_paths"] = "attach-bad", []string{bad}
				if _, failure := call("send", send); failure == "" {
					t.Fatalf("bad path %q was accepted", bad)
				}
			}
		})
	}
}
