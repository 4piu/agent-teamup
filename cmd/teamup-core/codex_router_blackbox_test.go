//go:build linux

package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Model-free: one installed MCP process, two root identities, and a recording
// fake queue executable. This verifies policy and addressed enqueue, not CLI
// picker focus, native consumption or real harness lifetime.
func TestCodexLatestEnrolledCallOwnsPushBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("process fixture")
	}
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "codex-latest-call")
	harness.deferDown(t, projectPath)
	const a = "123e4567-e89b-12d3-a456-426614174000"
	const b = "223e4567-e89b-12d3-a456-426614174000"
	for _, subject := range []string{a, b} {
		writeCodexSessionMeta(t, harness, subject, `"exec"`)
	}
	queueLog := filepath.Join(harness.root, "queue-subjects")
	binary := filepath.Join(harness.root, "fixture-queue")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$3\" >> %q\nprintf 'Queued message fixture-receipt for thread %%s.\\n' \"$3\"\n", queueLog)
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	client := connectCodexMCPProcess(t, harness, projectPath, binary)
	joinCodexMCP(t, client, a, "join-A")
	roster := func() map[string]struct{ ID, Presence string } {
		t.Helper()
		var body struct {
			Members []struct {
				ID          string `json:"id"`
				DisplayName string `json:"display_name"`
				Presence    string `json:"presence"`
			} `json:"members"`
		}
		data := harness.mustRun(t, projectPath, "chat", "members", "--json")
		if err := json.Unmarshal([]byte(data), &body); err != nil {
			t.Fatal(err)
		}
		result := make(map[string]struct{ ID, Presence string })
		for _, member := range body.Members {
			result[member.DisplayName] = struct{ ID, Presence string }{member.ID, member.Presence}
		}
		return result
	}
	initial := roster()
	aID := initial["Codex "+a[:8]].ID
	if aID == "" {
		t.Fatal("joined A missing")
	}
	unjoined, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: "status", Meta: mcp.Meta{"threadId": b}, Arguments: map[string]any{}})
	if err != nil || !unjoined.IsError {
		t.Fatalf("unjoined B status=%+v %v", unjoined, err)
	}
	if roster()["Codex "+a[:8]].Presence == "offline" {
		t.Fatal("unjoined B displaced A")
	}
	joinCodexMCP(t, client, b, "join-B")
	// Join admits the selected room and its push worker, while the event
	// stream registers asynchronously.  Wait for the status receipt to prove
	// that B's stream is live before using a mailbox wake as the routing
	// oracle; otherwise scheduler pressure can turn stream startup into the
	// test's queue deadline.
	streamDeadline := time.Now().Add(15 * time.Second)
	for {
		status, statusErr := client.CallTool(context.Background(), &mcp.CallToolParams{
			Name: "status", Meta: mcp.Meta{"threadId": b}, Arguments: map[string]any{},
		})
		connected := false
		if statusErr == nil && status != nil && !status.IsError {
			text := externalMailboxMCPText(t, status)
			if strings.HasPrefix(text, "[oversized result:") {
				_, text, _ = strings.Cut(text, "\n")
			}
			var receipt struct {
				Connected bool `json:"connected"`
			}
			connected = json.Unmarshal([]byte(text), &receipt) == nil && receipt.Connected
		}
		if connected {
			break
		}
		if time.Now().After(streamDeadline) {
			t.Fatalf("selected B event stream did not register: %v %+v", statusErr, status)
		}
		time.Sleep(20 * time.Millisecond)
	}
	current := roster()
	bID := current["Codex "+b[:8]].ID
	if current["Codex "+a[:8]].Presence != "offline" || bID == "" || aID == bID {
		t.Fatalf("selection did not retire A: %+v", current)
	}
	var channels struct {
		Channels []struct {
			ID     string `json:"id"`
			Global bool   `json:"global"`
		} `json:"channels"`
	}
	if err := json.Unmarshal([]byte(harness.mustRun(t, projectPath, "chat", "channels", "--json")), &channels); err != nil {
		t.Fatal(err)
	}
	global := ""
	for _, channel := range channels.Channels {
		if channel.Global {
			global = channel.ID
		}
	}
	if global == "" {
		t.Fatal("no global channel")
	}
	harness.mustRun(t, projectPath, "chat", "send", "--channel", global, "--to", aID, "--text", "for offline A", "--json")
	harness.mustRun(t, projectPath, "chat", "send", "--channel", global, "--to", bID, "--text", "for selected B", "--json")
	// The queue subprocess is reached through the server, SSE wake, and MCP
	// bridge. Race instrumentation can make that chain exceed five seconds
	// without changing its ordering or outcome.
	const queueDeadline = 15 * time.Second
	deadline := time.Now().Add(queueDeadline)
	for {
		data, err := os.ReadFile(queueLog)
		if err == nil && strings.TrimSpace(string(data)) == b {
			break
		}
		if err == nil && strings.Contains(string(data), a) {
			t.Fatalf("A pushed while offline: %s", data)
		}
		if time.Now().After(deadline) {
			t.Fatalf("B did not enqueue: %q %v", data, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	result, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: "status", Meta: mcp.Meta{"threadId": a}, Arguments: map[string]any{}})
	if err != nil || result.IsError {
		t.Fatalf("A resume: %+v %v", result, err)
	}
	deadline = time.Now().Add(queueDeadline)
	for {
		data, err := os.ReadFile(queueLog)
		if err == nil && strings.TrimSpace(string(data)) == b+"\n"+a {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("A backlog not thread-addressed: %q %v", data, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	current = roster()
	if current["Codex "+a[:8]].ID != aID || current["Codex "+b[:8]].ID != bID || current["Codex "+b[:8]].Presence != "offline" {
		t.Fatalf("switch-back identity/presence: %+v", current)
	}
}

// This exercises the core lifecycle used by a temporary foreground Room, not
// native selection. Live presence notifications are allowed; they must not
// manufacture durable events, messages, mailbox entries or notices.
func TestCodexTransientAttachmentChurnHasNoDurableMessageNoiseBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("process fixture")
	}
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "codex-transient-presence")
	harness.deferDown(t, projectPath)
	harness.mustRun(t, projectPath, "server", "up", "-d")
	client := newExternalAPIClient(externalStatus(t, harness, projectPath).SocketPath)
	operator, _ := externalOperator(t, client, false)
	body := `{"adapter_id":"teamup.codex","adapter_version":"1","subject_namespace":"codex","subject_value":"123e4567-e89b-12d3-a456-426614174000","display_name":"Transient Codex"}`
	var fields map[string]any
	if err := json.Unmarshal([]byte(body), &fields); err != nil {
		t.Fatal(err)
	}
	fields["idempotency_key"] = "join-transient"
	joined, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	if code, data := client.request(t, http.MethodPost, "/v1/sessions/agent:join", string(joined), "", nil); code != http.StatusOK {
		t.Fatalf("join status=%d body=%s", code, data)
	}
	database, err := sql.Open("sqlite", "file:"+filepath.Join(projectPath, ".teamup", "data", "room.sqlite3")+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	counts := func() [4]int64 {
		t.Helper()
		var values [4]int64
		for i, table := range []string{"durable_events", "messages", "mailbox_entries", "mailbox_notices"} {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			err := database.QueryRowContext(ctx, "SELECT count(*) FROM "+table).Scan(&values[i])
			cancel()
			if err != nil {
				t.Fatal(err)
			}
		}
		return values
	}
	baseline := counts()
	for range 3 {
		code, data := client.request(t, http.MethodPost, "/v1/sessions/agent", body, "", nil)
		var attached struct {
			SessionHandle string `json:"session_handle"`
			Member        struct {
				ID string `json:"id"`
			} `json:"member"`
		}
		if code != http.StatusCreated || json.Unmarshal(data, &attached) != nil || attached.SessionHandle == "" {
			t.Fatalf("reattach status=%d body=%s", code, data)
		}
		if code, data := client.request(t, http.MethodGet, "/v1/snapshot", "", attached.SessionHandle, nil); code != http.StatusOK {
			t.Fatalf("ordinary read status=%d body=%s", code, data)
		}
		if code, data := client.request(t, http.MethodDelete, "/v1/session", "", attached.SessionHandle, nil); code != http.StatusNoContent {
			t.Fatalf("close status=%d body=%s", code, data)
		}
		code, data = client.request(t, http.MethodGet, "/v1/snapshot", "", operator, nil)
		var snapshot struct {
			Members []struct{ ID, Presence string } `json:"members"`
		}
		if code != http.StatusOK || json.Unmarshal(data, &snapshot) != nil {
			t.Fatalf("snapshot status=%d body=%s", code, data)
		}
		found := false
		for _, member := range snapshot.Members {
			if member.ID == attached.Member.ID {
				found = true
				if member.Presence != "offline" {
					t.Fatalf("transient member remained present: %+v", member)
				}
			}
		}
		if !found {
			t.Fatal("transient member missing")
		}
		if got := counts(); got != baseline {
			t.Fatalf("presence churn made durable noise: before=%v after=%v", baseline, got)
		}
	}
	// S1: a lease is presence, not demand; the member checks above already
	// show the transient attachments left no session behind.
}
