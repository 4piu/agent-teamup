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
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestCodexConnectorBootstrapAndIdentityBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping connector process fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "codex-connector")
	harness.deferDown(t, projectPath)

	dryRun := harness.mustRun(t, projectPath, "connector", "codex", "install", "--dry-run")
	if !strings.Contains(dryRun, "Dry run only") {
		t.Fatalf("dry-run output = %s", dryRun)
	}
	if _, err := os.Stat(filepath.Join(projectPath, ".codex", "config.toml")); !os.IsNotExist(err) {
		t.Fatalf("dry run created config: %v", err)
	}

	installed := harness.mustRun(t, projectPath, "connector", "codex", "install")
	if !strings.Contains(installed, "Codex connector installed") || !strings.Contains(installed, "review it with /hooks") {
		t.Fatalf("install output = %s", installed)
	}
	config, err := os.ReadFile(filepath.Join(projectPath, ".codex", "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	hooks, err := os.ReadFile(filepath.Join(projectPath, ".codex", "hooks.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(config, []byte(harness.bin)) || !bytes.Contains(hooks, []byte(`"native_subject": "${session_id}"`)) {
		t.Fatalf("installed files are incomplete:\n%s\n%s", config, hooks)
	}
	second := harness.mustRun(t, projectPath, "connector", "codex", "install")
	if !strings.Contains(second, "0 project file changes") {
		t.Fatalf("second install output = %s", second)
	}

	threadID := "123e4567-e89b-12d3-a456-426614174000"
	queueLog := filepath.Join(harness.root, "queue-arguments.log")
	fakeCodex := filepath.Join(harness.root, "fake-codex")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$@\" > %s\nprintf 'Queued message queue-fixture-1 for thread %%s.\\n' \"$3\"\n", queueLog)
	if err := os.WriteFile(fakeCodex, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	session := connectCodexMCPProcess(t, harness, projectPath, fakeCodex)
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "attach", Meta: mcp.Meta{"threadId": threadID},
		Arguments: map[string]any{"native_subject": threadID, "source": "startup"},
	})
	if err != nil || result.IsError {
		t.Fatalf("real API attach failed: err=%v result=%+v", err, result)
	}
	membersOutput := harness.mustRun(t, projectPath, "chat", "members", "--json")
	var membersEnvelope struct {
		Members []struct {
			ID          string `json:"id"`
			DisplayName string `json:"display_name"`
		} `json:"members"`
	}
	if err := json.Unmarshal([]byte(membersOutput), &membersEnvelope); err != nil {
		t.Fatal(err)
	}
	memberID, ownerID := "", ""
	for _, member := range membersEnvelope.Members {
		if member.DisplayName == "Codex "+threadID[:8] {
			memberID = member.ID
		}
		if member.DisplayName == "Owner" {
			ownerID = member.ID
		}
	}
	if memberID == "" || ownerID == "" {
		t.Fatalf("Codex member not found: %s", membersOutput)
	}
	snapshot, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "room_snapshot", Meta: mcp.Meta{"threadId": threadID}, Arguments: map[string]any{},
	})
	if err != nil || snapshot.IsError {
		t.Fatalf("room snapshot failed: err=%v result=%+v", err, snapshot)
	}
	channelsOutput := harness.mustRun(t, projectPath, "chat", "channels", "--json")
	var channelsEnvelope struct {
		Channels []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"channels"`
	}
	if err := json.Unmarshal([]byte(channelsOutput), &channelsEnvelope); err != nil {
		t.Fatal(err)
	}
	channelID := ""
	for _, channel := range channelsEnvelope.Channels {
		if channel.Name == "global" {
			channelID = channel.ID
		}
	}
	if channelID == "" {
		t.Fatalf("global channel not found: %s", channelsOutput)
	}
	sentOutput := harness.mustRun(t, projectPath, "chat", "send", "--channel", channelID, "--to", memberID,
		"--text", "Review the current change.", "--delivery-method", "codex/queue-message",
		"--contract-version", "1", "--delivery-arguments", "{}", "--json")
	var sent struct {
		Message struct {
			ID               string `json:"id"`
			AcceptedSequence int64  `json:"accepted_sequence"`
		} `json:"message"`
	}
	if err := json.Unmarshal([]byte(sentOutput), &sent); err != nil || sent.Message.ID == "" || sent.Message.AcceptedSequence < 1 {
		t.Fatalf("send output = %s, err %v", sentOutput, err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		deliveries := harness.mustRun(t, projectPath, "chat", "deliveries", "--recipient", memberID, "--state", "succeeded", "--json")
		var envelope struct {
			Deliveries []json.RawMessage `json:"deliveries"`
		}
		if err := json.Unmarshal([]byte(deliveries), &envelope); err != nil {
			t.Fatal(err)
		}
		if len(envelope.Deliveries) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("queue delivery did not succeed: %s", deliveries)
		}
		time.Sleep(25 * time.Millisecond)
	}
	queueArguments, err := os.ReadFile(queueLog)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(queueArguments, []byte("queue\n--thread\n"+threadID+"\n--message\n")) ||
		!bytes.Contains(queueArguments, []byte("Review the current change.")) {
		t.Fatalf("native queue arguments = %q", queueArguments)
	}
	inbox, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "inbox", Meta: mcp.Meta{"threadId": threadID}, Arguments: map[string]any{"after_sequence": 0, "limit": 10},
	})
	if err != nil || inbox.IsError {
		t.Fatalf("inbox failed: err=%v result=%+v", err, inbox)
	}
	acknowledged, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "acknowledge", Meta: mcp.Meta{"threadId": threadID}, Arguments: map[string]any{"through_sequence": sent.Message.AcceptedSequence},
	})
	if err != nil || acknowledged.IsError {
		t.Fatalf("acknowledge failed: err=%v result=%+v", err, acknowledged)
	}
	replied, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "reply", Meta: mcp.Meta{"threadId": threadID},
		Arguments: map[string]any{
			"idempotency_key": "codex-blackbox-reply", "message_id": sent.Message.ID, "channel_id": channelID,
			"recipient_member_ids": []string{ownerID}, "text": "Acknowledged through Teamup.",
		},
	})
	if err != nil || replied.IsError {
		t.Fatalf("reply failed: err=%v result=%+v", err, replied)
	}
	humanInbox := harness.mustRun(t, projectPath, "chat", "inbox", "--after", "0", "--limit", "10", "--json")
	if !strings.Contains(humanInbox, "Acknowledged through Teamup.") {
		t.Fatalf("human inbox omitted reply: %s", humanInbox)
	}
	if err := session.Close(); err != nil {
		t.Fatal(err)
	}

	uninstalled := harness.mustRun(t, projectPath, "connector", "codex", "uninstall")
	if !strings.Contains(uninstalled, "restart it before attaching Codex") {
		t.Fatalf("running-policy warning missing: %s", uninstalled)
	}
	harness.mustRun(t, projectPath, "server", "down", "--force")
	deniedSession := connectCodexMCPProcess(t, harness, projectPath, fakeCodex)
	denied, err := deniedSession.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "attach", Meta: mcp.Meta{"threadId": threadID},
		Arguments: map[string]any{"native_subject": threadID, "source": "resume"},
	})
	if err != nil || !denied.IsError {
		t.Fatalf("unconfigured adapter attach = err %v result %+v", err, denied)
	}
	_ = deniedSession.Close()
}

func connectCodexMCPProcess(t *testing.T, harness *runtimeHarness, projectPath, codexBinary string) *mcp.ClientSession {
	t.Helper()
	command := harness.command(projectPath, nil, "connector", "codex", "mcp", "--codex-bin", codexBinary)
	client := mcp.NewClient(&mcp.Implementation{Name: "teamup-blackbox", Version: "1"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: command}, nil)
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	return session
}
