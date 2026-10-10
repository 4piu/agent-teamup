//go:build linux

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/claude"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/plugininstall"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestClaudeBootstrapWithoutAdapterPermissionBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping managed Claude authorization black box in short mode")
	}
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "claude-managed-authorization")
	selected, err := project.Discover(context.Background(), projectPath)
	if err != nil {
		t.Fatal(err)
	}
	configPath, err := localruntime.ProjectConfigPath(selected.Root, selected.Binding.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	configBefore, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}

	dryRun := harness.mustRun(t, projectPath, "connector", "claude", "install", "--dry-run")
	if !strings.Contains(dryRun, "Dry run only; no files were changed.") {
		t.Fatalf("dry-run output = %s", dryRun)
	}
	configAfter, err := os.ReadFile(configPath)
	if err != nil || !bytes.Equal(configAfter, configBefore) {
		t.Fatalf("dry run changed project runtime config: %v", err)
	}
	if _, err := os.Stat(filepath.Join(projectPath, ".mcp.json")); !os.IsNotExist(err) {
		t.Fatalf("dry run created Claude MCP config: %v", err)
	}
	if _, err := os.Stat(filepath.Join(projectPath, ".claude")); !os.IsNotExist(err) {
		t.Fatalf("dry run created Claude project config: %v", err)
	}

	installed := harness.mustRun(t, projectPath, "connector", "claude", "install")
	if !strings.Contains(installed, "Claude connector installed for project "+selected.Binding.ProjectID) ||
		!strings.Contains(installed, "review them with /mcp and /hooks in Claude") {
		t.Fatalf("install output = %s", installed)
	}
	firstConfig, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	assertClaudeDiagnosticState(t, harness.mustRun(t, projectPath, "diagnostics", "--json"), "installed")
	firstMCP, err := os.ReadFile(filepath.Join(projectPath, ".mcp.json"))
	if err != nil || !bytes.Contains(firstMCP, []byte(`"TEAMUP_CLAUDE_CONNECTOR": "byoc-v1"`)) || !bytes.Contains(firstMCP, []byte(`"TEAMUP_EXPECTED_ROOM_ID": "`+selected.Binding.ProjectID+`"`)) || !bytes.Contains(firstMCP, []byte(`"command": "teamup"`)) {
		t.Fatalf("Claude MCP bootstrap = %s, %v", firstMCP, err)
	}
	settingsPath := filepath.Join(projectPath, ".claude", "settings.json")
	firstSettings, err := os.ReadFile(settingsPath)
	if err != nil || !bytes.Contains(firstSettings, []byte(`"tool": "session_check"`)) ||
		!bytes.Contains(firstSettings, []byte(`"tool": "session_event"`)) ||
		!bytes.Contains(firstSettings, []byte(`"UserPromptSubmit"`)) ||
		!bytes.Contains(firstSettings, []byte(`"prompt": "${prompt}"`)) ||
		!bytes.Contains(firstSettings, []byte(`"StopFailure"`)) ||
		!bytes.Contains(firstSettings, []byte(`"PreToolUse"`)) ||
		!bytes.Contains(firstSettings, []byte(`"native_subject": "${session_id}"`)) {
		t.Fatalf("Claude hook bootstrap = %s, %v", firstSettings, err)
	}

	second := harness.mustRun(t, projectPath, "connector", "claude", "install")
	if !strings.Contains(second, "Claude connector installed for project "+selected.Binding.ProjectID) {
		t.Fatalf("second install output = %s", second)
	}
	secondConfig, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(secondConfig, firstConfig) {
		t.Fatalf("idempotent install changed runtime config\nfirst=%s\nsecond=%s", firstConfig, secondConfig)
	}
	secondMCP, err := os.ReadFile(filepath.Join(projectPath, ".mcp.json"))
	if err != nil || !bytes.Equal(secondMCP, firstMCP) {
		t.Fatalf("idempotent install changed MCP config\nfirst=%s\nsecond=%s\nerr=%v", firstMCP, secondMCP, err)
	}
	secondSettings, err := os.ReadFile(settingsPath)
	if err != nil || !bytes.Equal(secondSettings, firstSettings) {
		t.Fatalf("idempotent install changed Claude settings\nfirst=%s\nsecond=%s\nerr=%v", firstSettings, secondSettings, err)
	}
	enabled := harness.mustRun(t, projectPath, "connector", "claude", "install", "--compatibility-submit", "on")
	enabledMCP, err := os.ReadFile(filepath.Join(projectPath, ".mcp.json"))
	if err != nil || !strings.Contains(enabled, "Compatibility submission is enabled only for Claude sessions launched inside tmux") ||
		!bytes.Contains(enabledMCP, []byte(`"TEAMUP_CLAUDE_COMPATIBILITY_SUBMIT": "1"`)) {
		t.Fatalf("compatibility enable output=%s config=%s err=%v", enabled, enabledMCP, err)
	}
	harness.mustRun(t, projectPath, "connector", "claude", "install")
	preservedMCP, err := os.ReadFile(filepath.Join(projectPath, ".mcp.json"))
	if err != nil || !bytes.Equal(preservedMCP, enabledMCP) {
		t.Fatalf("ordinary reinstall did not preserve compatibility mode: %s, %v", preservedMCP, err)
	}
	harness.mustRun(t, projectPath, "connector", "claude", "install", "--compatibility-submit", "off")
	disabledMCP, err := os.ReadFile(filepath.Join(projectPath, ".mcp.json"))
	if err != nil || bytes.Contains(disabledMCP, []byte("TEAMUP_CLAUDE_COMPATIBILITY_SUBMIT")) {
		t.Fatalf("compatibility disable config=%s err=%v", disabledMCP, err)
	}

	uninstalled := harness.mustRun(t, projectPath, "connector", "claude", "uninstall")
	if !strings.Contains(uninstalled, "Claude connector uninstalled for project "+selected.Binding.ProjectID) {
		t.Fatalf("uninstall output = %s", uninstalled)
	}
	assertClaudeDiagnosticState(t, harness.mustRun(t, projectPath, "diagnostics", "--json"), "not_installed")
	removedMCP, err := os.ReadFile(filepath.Join(projectPath, ".mcp.json"))
	if err != nil || bytes.Contains(removedMCP, []byte(`"teamup"`)) {
		t.Fatalf("Claude MCP uninstall = %s, %v", removedMCP, err)
	}
	removedSettings, err := os.ReadFile(settingsPath)
	if err != nil || bytes.Contains(removedSettings, []byte(`"session_check"`)) || bytes.Contains(removedSettings, []byte(`"session_event"`)) {
		t.Fatalf("Claude hook uninstall = %s, %v", removedSettings, err)
	}
}

func assertClaudeDiagnosticState(t *testing.T, output, installState string) {
	t.Helper()
	var report struct {
		Connectors []struct {
			AdapterID      string `json:"adapter_id"`
			InstallState   string `json:"install_state"`
			EvidenceStatus string `json:"evidence_status"`
			NativeRoutes   []struct {
				Route string `json:"route"`
			} `json:"native_routes"`
		} `json:"connectors"`
	}
	if err := json.Unmarshal([]byte(output), &report); err != nil {
		t.Fatalf("decode diagnostics: %v; output=%s", err, output)
	}
	for _, connector := range report.Connectors {
		if connector.AdapterID != claude.AdapterID {
			continue
		}
		if connector.InstallState != installState ||
			connector.EvidenceStatus != "passing" || len(connector.NativeRoutes) != 3 ||
			connector.NativeRoutes[0].Route != claude.CompatibilityMethodID || connector.NativeRoutes[1].Route != claude.QueueMethodID ||
			connector.NativeRoutes[2].Route != claude.SessionMessageMethodID {
			t.Fatalf("Claude diagnostics = %+v", connector)
		}
		return
	}
	t.Fatalf("Claude diagnostics missing: %s", output)
}

func TestClaudeBYOCConnectorUsesHarnessEnvironmentAndAdvertisesNoDelivery(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Claude BYOC connector process fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "claude-byoc-connector")
	harness.deferDown(t, projectPath)
	harness.mustRun(t, projectPath, "connector", "claude", "install")
	selected, err := project.Discover(context.Background(), projectPath)
	if err != nil {
		t.Fatal(err)
	}

	const sessionID = "123e4567-e89b-12d3-a456-426614174000"
	command := harness.command(projectPath, []string{
		"CLAUDE_CODE_SESSION_ID=" + sessionID,
		"CLAUDE_PROJECT_DIR=" + projectPath,
		"TEAMUP_EXPECTED_ROOM_ID=" + selected.Binding.ProjectID,
	}, "connector", "claude", "mcp")
	client := mcp.NewClient(&mcp.Implementation{Name: "claude-byoc-blackbox", Version: "1"}, nil)
	connectCtx, cancelConnect := context.WithTimeout(context.Background(), 10*time.Second)
	session, err := client.Connect(connectCtx, &mcp.CommandTransport{Command: command}, nil)
	cancelConnect()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })

	// P6: a fresh conversation is refused until it joins; every room tool
	// carries the conversation's session_id.
	refused, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "status", Arguments: map[string]any{"session_id": sessionID}})
	if err != nil || !refused.IsError || !strings.Contains(claudeToolText(refused), "has not joined") {
		t.Fatalf("unjoined status = %+v, %v", refused, err)
	}
	claudeJoinSession(t, session, sessionID)
	status, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "status", Arguments: map[string]any{"session_id": sessionID}})
	statusJSON, _ := json.Marshal(status.StructuredContent)
	if err != nil || status.IsError || !strings.Contains(string(statusJSON), `"native_subject":"`+sessionID+`"`) ||
		strings.Contains(string(statusJSON), `"delivery_method"`) {
		t.Fatalf("status = %s, %v", statusJSON, err)
	}
	membersOutput := harness.mustRun(t, projectPath, "chat", "members", "--json")
	var members struct {
		Members []struct {
			ID          string          `json:"id"`
			DisplayName string          `json:"display_name"`
			Membership  string          `json:"membership"`
			ControlMode string          `json:"control_mode"`
			Status      string          `json:"status"`
			ObservedAt  json.RawMessage `json:"observed_at"`
		} `json:"members"`
	}
	if err := json.Unmarshal([]byte(membersOutput), &members); err != nil {
		t.Fatal(err)
	}
	memberID := ""
	for _, member := range members.Members {
		if member.DisplayName == "Claude "+sessionID[:8] {
			// No native lifecycle event has occurred: MCP attachment proves
			// connectivity, not that this conversation is idle or working.
			if memberID != "" || member.ID == "" || member.Membership != "active" || member.ControlMode != "byoc" ||
				member.Status != "unknown" || string(member.ObservedAt) != "null" {
				t.Fatalf("BYOC attachment fabricated native activity or duplicate identity: %+v", member)
			}
			memberID = member.ID
		}
	}
	channelsOutput := harness.mustRun(t, projectPath, "chat", "channels", "--json")
	var channels struct {
		Channels []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"channels"`
	}
	if err := json.Unmarshal([]byte(channelsOutput), &channels); err != nil {
		t.Fatal(err)
	}
	channelID := ""
	for _, channel := range channels.Channels {
		if channel.Name == "global" {
			channelID = channel.ID
		}
	}
	if memberID == "" || channelID == "" {
		t.Fatalf("missing BYOC member/channel: members=%s channels=%s", membersOutput, channelsOutput)
	}
	sent := harness.mustRun(t, projectPath, "chat", "send", "--channel", channelID, "--to", memberID,
		"--text", "pull-only instruction", "--priority", "normal", "--json")
	if !strings.Contains(sent, `"disposition":"queued"`) || !strings.Contains(sent, `"queue_location":"teamup"`) {
		t.Fatalf("pull-only send did not retain the message in Teamup: %s", sent)
	}
	inbox, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "inbox", Arguments: map[string]any{"session_id": sessionID, "after_sequence": 0, "limit": 10},
	})
	inboxJSON, _ := json.Marshal(inbox.StructuredContent)
	if err != nil || inbox.IsError || !strings.Contains(string(inboxJSON), "pull-only instruction") {
		t.Fatalf("pull-only inbox = %s, %v", inboxJSON, err)
	}

	wrongCommand := harness.command(projectPath, []string{
		"CLAUDE_CODE_SESSION_ID=not-a-uuid",
		"CLAUDE_PROJECT_DIR=" + projectPath,
		"TEAMUP_EXPECTED_ROOM_ID=" + selected.Binding.ProjectID,
	}, "connector", "claude", "mcp")
	wrongOutput, wrongErr := wrongCommand.CombinedOutput()
	if wrongErr == nil || !strings.Contains(string(wrongOutput), "CLAUDE_CODE_SESSION_ID must be a canonical Claude session UUID") {
		t.Fatalf("invalid identity err=%v output=%s", wrongErr, wrongOutput)
	}
}

func TestClaudeBYOCConnectorUsesNativeSessionSocketAndExactHookReceipt(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Claude native-session process fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "claude-native-session-connector")
	harness.deferDown(t, projectPath)
	harness.mustRun(t, projectPath, "connector", "claude", "install")
	selected, err := project.Discover(context.Background(), projectPath)
	if err != nil {
		t.Fatal(err)
	}

	socketPath := filepath.Join(harness.root, "claude-native.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socketPath, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	prompts := make(chan string, 1)
	serverDone := make(chan error, 1)
	go func() {
		connection, acceptErr := listener.AcceptUnix()
		if acceptErr != nil {
			serverDone <- acceptErr
			return
		}
		defer connection.Close()
		scanner := bufio.NewScanner(connection)
		if !scanner.Scan() {
			serverDone <- scanner.Err()
			return
		}
		var auth map[string]any
		if decodeErr := json.Unmarshal(scanner.Bytes(), &auth); decodeErr != nil || auth["type"] != "auth" || auth["token"] != "fixture-token" {
			serverDone <- errors.New("invalid Claude socket auth frame")
			return
		}
		if !scanner.Scan() {
			serverDone <- scanner.Err()
			return
		}
		var frame struct {
			Type    string `json:"type"`
			Message struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"message"`
		}
		if decodeErr := json.Unmarshal(scanner.Bytes(), &frame); decodeErr != nil || frame.Type != "user" || frame.Message.Role != "user" || frame.Message.Content == "" {
			serverDone <- errors.New("invalid Claude socket message frame")
			return
		}
		prompts <- frame.Message.Content
		serverDone <- nil
	}()

	const sessionID = "323e4567-e89b-12d3-a456-426614174000"
	command := harness.command(projectPath, []string{
		"CLAUDE_CODE_SESSION_ID=" + sessionID,
		"CLAUDE_PROJECT_DIR=" + projectPath,
		"TEAMUP_EXPECTED_ROOM_ID=" + selected.Binding.ProjectID,
		"CLAUDE_CODE_MESSAGING_SOCKET=" + socketPath,
		"CLAUDE_CODE_MESSAGING_TOKEN=fixture-token",
	}, "connector", "claude", "mcp")
	client := mcp.NewClient(&mcp.Implementation{Name: "claude-native-blackbox", Version: "1"}, nil)
	connectCtx, cancelConnect := context.WithTimeout(context.Background(), 10*time.Second)
	session, err := client.Connect(connectCtx, &mcp.CommandTransport{Command: command}, nil)
	cancelConnect()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	// P6: the conversation joins, and every call carries its session_id. The
	// process's current conversation (here the startup one) gets native push.
	claudeJoinSession(t, session, sessionID)
	status, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "status", Arguments: map[string]any{"session_id": sessionID}})
	statusJSON, _ := json.Marshal(status.StructuredContent)
	if err != nil || status.IsError || !strings.Contains(string(statusJSON), `"member":`) || strings.Contains(string(statusJSON), `"delivery_method"`) {
		t.Fatalf("native status = %s, %v", statusJSON, err)
	}
	memberID := blackboxMemberID(t, harness, projectPath, "Claude "+sessionID[:8])
	channelID := blackboxChannelID(t, harness, projectPath, "global")
	// Native submission and its root hook are concurrent in Claude. Supply the
	// exact hook receipt while the blocking send is waiting for that boundary.
	type sendResult struct {
		output string
		err    error
	}
	sendDone := make(chan sendResult, 1)
	go func() {
		output, runErr := harness.run(projectPath, nil, "chat", "send", "--channel", channelID, "--to", memberID,
			"--text", "native process fixture", "--priority", "normal", "--json")
		sendDone <- sendResult{output: output, err: runErr}
	}()
	var prompt string
	select {
	case prompt = <-prompts:
	case <-time.After(3 * time.Second):
		t.Fatal("Claude connector did not write the native session socket")
	}
	if err = <-serverDone; err != nil {
		t.Fatal(err)
	}
	receipt, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "session_event", Arguments: map[string]any{
		"native_subject": sessionID, "event": "user_prompt_submit", "prompt": prompt,
	}})
	if err != nil || receipt.IsError {
		t.Fatalf("native hook receipt = %+v, %v", receipt, err)
	}
	select {
	case sent := <-sendDone:
		if sent.err != nil || !strings.Contains(sent.output, `"disposition":"queued"`) || !strings.Contains(sent.output, `"queue_location":"native"`) ||
			!strings.Contains(prompt, "native process fixture") {
			t.Fatalf("exact native hook did not complete the original admission: %s, %v", sent.output, sent.err)
		}
	case <-time.After(5 * time.Second):
		deliveries, _ := harness.run(projectPath, nil, "chat", "deliveries", "--recipient", memberID, "--json")
		t.Fatalf("blocking send did not observe the exact native hook receipt; deliveries=%s", deliveries)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		deliveries, runErr := harness.run(projectPath, nil, "chat", "deliveries", "--recipient", memberID, "--state", "succeeded", "--json")
		if runErr == nil && strings.Contains(deliveries, `"state":"succeeded"`) {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("native session-message delivery did not reach succeeded")
}

// claudeJoinSession joins a Claude BYOC conversation through its join tool.
func claudeJoinSession(t *testing.T, session *mcp.ClientSession, sessionID string) {
	t.Helper()
	joined, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "join", Arguments: map[string]any{
		"session_id": sessionID, "idempotency_key": "blackbox-join",
	}})
	joinedJSON, _ := json.Marshal(joined.StructuredContent)
	if err != nil || joined.IsError || !strings.Contains(string(joinedJSON), `"outcome":"joined_ready"`) {
		t.Fatalf("join = %s %s, %v", joinedJSON, claudeToolText(joined), err)
	}
}

func claudeToolText(result *mcp.CallToolResult) string {
	if result == nil {
		return ""
	}
	var parts []string
	for _, content := range result.Content {
		if text, ok := content.(*mcp.TextContent); ok {
			parts = append(parts, text.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func TestManagedClaudeConnectorDeliveryBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping managed Claude connector process fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "claude-managed-connector")
	harness.deferDown(t, projectPath)

	const (
		sessionID = "123e4567-e89b-12d3-a456-426614174000"
		bindingID = "bnd_0123456789abcdef0123456789abcdef"
	)
	driver := newClaudeDriverFixture(t)
	rearmed := armClaudeManagedFixture(t, harness, projectPath, driver, sessionID, bindingID)
	command := harness.command(projectPath, nil, "connector", "claude", "mcp",
		"--session-id", sessionID, "--binding-id", bindingID, "--driver-socket", driver.path)
	client := mcp.NewClient(&mcp.Implementation{Name: "claude-managed-blackbox", Version: "1"}, nil)
	connectCtx, cancelConnect := context.WithTimeout(context.Background(), 10*time.Second)
	session, err := client.Connect(connectCtx, &mcp.CommandTransport{Command: command}, nil)
	cancelConnect()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })

	attached, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "attach", Arguments: map[string]any{"native_subject": sessionID},
	})
	if err != nil || attached.IsError {
		t.Fatalf("attach = %+v, %v", attached, err)
	}
	status, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "status", Arguments: map[string]any{}})
	statusJSON, _ := json.Marshal(status.StructuredContent)
	if err != nil || status.IsError || !strings.Contains(string(statusJSON), `"control_mode":"managed"`) || strings.Contains(string(statusJSON), `"delivery_method"`) {
		t.Fatalf("status = %s, %v", statusJSON, err)
	}

	membersOutput := harness.mustRun(t, projectPath, "chat", "members", "--json")
	var members struct {
		Members []struct {
			ID          string `json:"id"`
			DisplayName string `json:"display_name"`
		} `json:"members"`
	}
	if err = json.Unmarshal([]byte(membersOutput), &members); err != nil {
		t.Fatal(err)
	}
	memberID := ""
	for _, member := range members.Members {
		if member.DisplayName == "Claude "+sessionID[:8] {
			memberID = member.ID
		}
	}
	if memberID == "" {
		t.Fatalf("Claude member not found: %s", membersOutput)
	}
	channelsOutput := harness.mustRun(t, projectPath, "chat", "channels", "--json")
	var channels struct {
		Channels []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"channels"`
	}
	if err = json.Unmarshal([]byte(channelsOutput), &channels); err != nil {
		t.Fatal(err)
	}
	channelID := ""
	for _, channel := range channels.Channels {
		if channel.Name == "global" {
			channelID = channel.ID
		}
	}
	if channelID == "" {
		t.Fatalf("global channel not found: %s", channelsOutput)
	}

	sendArgs := []string{"chat", "send", "--channel", channelID, "--to", memberID,
		"--text", "Perform the managed Claude fixture task.", "--priority", "normal",
		"--idempotency-key", "managed-claude-native-input", "--json"}
	sentJSON := harness.mustRun(t, projectPath, sendArgs...)
	var sent struct {
		Message struct {
			ID string `json:"id"`
		} `json:"message"`
		Recipients []struct {
			MemberID      string `json:"recipient_member_id"`
			DeliveryID    string `json:"delivery_id"`
			Disposition   string `json:"disposition"`
			QueueLocation string `json:"queue_location"`
		} `json:"recipient_results"`
	}
	if err = json.Unmarshal([]byte(sentJSON), &sent); err != nil || sent.Message.ID == "" || len(sent.Recipients) != 1 ||
		sent.Recipients[0].MemberID != memberID || sent.Recipients[0].DeliveryID == "" ||
		sent.Recipients[0].Disposition != "queued" || sent.Recipients[0].QueueLocation != "native" {
		t.Fatalf("managed Claude native receipt was not reflected in admission: %s, %v", sentJSON, err)
	}
	select {
	case request := <-driver.requests:
		if request.BindingID != bindingID || request.NativeSessionID != sessionID || request.InputID == "" ||
			request.CommandUUID == "" || !strings.Contains(request.Text, "Perform the managed Claude fixture task.") ||
			!strings.Contains(request.Text, "[Teamup message "+sent.Message.ID+"]") || strings.Count(request.Text, "[Teamup message ") != 1 {
			t.Fatalf("driver request = %+v", request)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("connector did not invoke private Claude driver")
	}

	deadline := time.Now().Add(3 * time.Second)
	for {
		deliveries := harness.mustRun(t, projectPath, "chat", "deliveries", "--recipient", memberID, "--state", "succeeded", "--json")
		var envelope struct {
			Deliveries []json.RawMessage `json:"deliveries"`
		}
		if err = json.Unmarshal([]byte(deliveries), &envelope); err != nil {
			t.Fatal(err)
		}
		if len(envelope.Deliveries) == 1 {
			var delivery struct {
				ID          string `json:"id"`
				MessageID   string `json:"message_id"`
				RecipientID string `json:"recipient_member_id"`
			}
			if err = json.Unmarshal(envelope.Deliveries[0], &delivery); err != nil || delivery.ID != sent.Recipients[0].DeliveryID ||
				delivery.MessageID != sent.Message.ID || delivery.RecipientID != memberID {
				t.Fatalf("native receipt committed a different delivery: %s, %v", envelope.Deliveries[0], err)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Claude delivery did not succeed: %s", deliveries)
		}
		time.Sleep(25 * time.Millisecond)
	}

	// This fake native driver deliberately survives the server. This cut tests
	// service-authority rotation for the same captured physical acquisition,
	// not real session-manager native-process crash recovery (covered elsewhere).
	driver.contextMu.RLock()
	oldContext := *driver.managed
	driver.contextMu.RUnlock()
	harness.mustRun(t, projectPath, "server", "down", "--force")
	harness.mustRun(t, projectPath, "server", "up", "-d")
	select {
	case armErr := <-rearmed:
		if armErr != nil {
			t.Fatalf("same acquisition could not refresh service authority: %v", armErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("restarted service did not publish its fresh managed context")
	}
	driver.contextMu.RLock()
	freshContext := *driver.managed
	driver.contextMu.RUnlock()
	if freshContext.SessionHandle == oldContext.SessionHandle || freshContext.Owner != oldContext.Owner {
		t.Fatal("service restart did not rotate authority while preserving the exact acquisition")
	}
	oldBody, err := connectorchat.BootstrapBodyWithManagedContext(connectorchat.Profile{
		AdapterID: claude.ManagedAdapterID, AdapterVersion: claude.ManagedAdapterVersion,
		SubjectNamespace: "claude", DisplayPrefix: "Claude", Description: "Claude managed conversation",
	}, sessionID, &oldContext)
	if err != nil {
		t.Fatal(err)
	}
	api := newExternalAPIClient(externalStatus(t, harness, projectPath).SocketPath)
	code, rejected := api.request(t, http.MethodPost, "/v1/sessions/agent", string(oldBody), oldContext.SessionHandle, nil)
	if code != http.StatusUnauthorized || !bytes.Contains(rejected, []byte(`"code":"unauthenticated"`)) {
		t.Fatalf("cached pre-restart authority was not rejected: status=%d body=%s", code, rejected)
	}
	if err = session.Close(); err != nil {
		t.Fatal(err)
	}
	command = harness.command(projectPath, nil, "connector", "claude", "mcp",
		"--session-id", sessionID, "--binding-id", bindingID, "--driver-socket", driver.path)
	connectCtx, cancelConnect = context.WithTimeout(context.Background(), 10*time.Second)
	session, err = client.Connect(connectCtx, &mcp.CommandTransport{Command: command}, nil)
	cancelConnect()
	if err != nil {
		t.Fatal(err)
	}
	attached, err = session.CallTool(context.Background(), &mcp.CallToolParams{Name: "attach", Arguments: map[string]any{"native_subject": sessionID}})
	if err != nil || attached.IsError {
		t.Fatalf("fresh authority failed exact same-session attachment: %+v, %v", attached, err)
	}
	membersAfterRestart := harness.mustRun(t, projectPath, "chat", "members", "--json")
	if !strings.Contains(membersAfterRestart, memberID) || strings.Count(membersAfterRestart, "Claude "+sessionID[:8]) != 1 {
		t.Fatalf("same Claude session did not recover as one stable member: %s", membersAfterRestart)
	}
	replayed := harness.mustRun(t, projectPath, sendArgs...)
	if !strings.Contains(replayed, `"idempotency_replayed":true`) || !strings.Contains(replayed, sent.Message.ID) ||
		!strings.Contains(replayed, sent.Recipients[0].DeliveryID) || !strings.Contains(replayed, `"queue_location":"native"`) {
		t.Fatalf("restart lost the committed original native admission: %s", replayed)
	}
	select {
	case duplicate := <-driver.requests:
		t.Fatalf("native input was repeated after committed receipt/restart replay: %+v", duplicate)
	case <-time.After(300 * time.Millisecond):
	}
}

func TestManagedClaudeConnectorDriverFailureBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping managed Claude connector process fixture in short mode")
	}
	for _, test := range []struct {
		name, mode, state, code string
		closeBeforeSend         bool
	}{
		{name: "driver absent before request", state: "pending", code: "native_not_executed", closeBeforeSend: true},
		{name: "response lost after request", mode: "drop_after_request", state: "outcome_unknown", code: "native_result_unknown"},
	} {
		t.Run(test.name, func(t *testing.T) {
			harness := newRuntimeHarness(t)
			projectPath := harness.newProject(t, "claude-driver-failure")
			harness.deferDown(t, projectPath)
			const (
				sessionID = "123e4567-e89b-12d3-a456-426614174000"
				bindingID = "bnd_0123456789abcdef0123456789abcdef"
			)
			driver := newClaudeDriverFixtureMode(t, test.mode)
			armClaudeManagedFixture(t, harness, projectPath, driver, sessionID, bindingID)
			command := harness.command(projectPath, nil, "connector", "claude", "mcp",
				"--session-id", sessionID, "--binding-id", bindingID, "--driver-socket", driver.path)
			client := mcp.NewClient(&mcp.Implementation{Name: "claude-failure-blackbox", Version: "1"}, nil)
			connectCtx, cancelConnect := context.WithTimeout(context.Background(), 10*time.Second)
			session, err := client.Connect(connectCtx, &mcp.CommandTransport{Command: command}, nil)
			cancelConnect()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = session.Close() })
			attached, err := session.CallTool(context.Background(), &mcp.CallToolParams{
				Name: "attach", Arguments: map[string]any{"native_subject": sessionID},
			})
			if err != nil || attached.IsError {
				t.Fatalf("attach=%+v err=%v", attached, err)
			}

			memberID := blackboxMemberID(t, harness, projectPath, "Claude "+sessionID[:8])
			channelID := blackboxChannelID(t, harness, projectPath, "global")
			if test.closeBeforeSend {
				driver.close()
			}
			harness.mustRun(t, projectPath, "chat", "send", "--channel", channelID, "--to", memberID,
				"--text", "Exercise the private driver failure boundary.", "--priority", "normal", "--json")
			deadline := time.Now().Add(5 * time.Second)
			for {
				output := harness.mustRun(t, projectPath, "chat", "deliveries", "--recipient", memberID, "--state", test.state, "--json")
				if strings.Contains(output, `"code":"`+test.code+`"`) {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("delivery did not reach %s/%s: %s", test.state, test.code, output)
				}
				time.Sleep(25 * time.Millisecond)
			}
		})
	}
}

func TestManagedClaudeServerShutdownDuringNativeExecutionBecomesUnknown(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping managed Claude connector process fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	harness.env = append(harness.env, "TEAMUP_TEST_EFFECT_DRAIN=100ms", "TEAMUP_TEST_SHUTDOWN_BUDGET=1s")
	projectPath := harness.newProject(t, "claude-connector-exit")
	harness.deferDown(t, projectPath)
	const (
		sessionID = "123e4567-e89b-12d3-a456-426614174000"
		bindingID = "bnd_0123456789abcdef0123456789abcdef"
	)
	driver := newClaudeDriverFixtureMode(t, "block_after_request")
	armClaudeManagedFixture(t, harness, projectPath, driver, sessionID, bindingID)
	command := harness.command(projectPath, nil, "connector", "claude", "mcp",
		"--session-id", sessionID, "--binding-id", bindingID, "--driver-socket", driver.path)
	client := mcp.NewClient(&mcp.Implementation{Name: "claude-exit-blackbox", Version: "1"}, nil)
	connectCtx, cancelConnect := context.WithTimeout(context.Background(), 10*time.Second)
	session, err := client.Connect(connectCtx, &mcp.CommandTransport{Command: command}, nil)
	cancelConnect()
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	t.Cleanup(func() {
		if !closed {
			_ = session.Close()
		}
	})
	attached, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "attach", Arguments: map[string]any{"native_subject": sessionID},
	})
	if err != nil || attached.IsError {
		t.Fatalf("attach=%+v err=%v", attached, err)
	}
	memberID := blackboxMemberID(t, harness, projectPath, "Claude "+sessionID[:8])
	channelID := blackboxChannelID(t, harness, projectPath, "global")
	harness.mustRun(t, projectPath, "chat", "send", "--channel", channelID, "--to", memberID,
		"--text", "Hold the native execution boundary.", "--priority", "normal", "--json")
	select {
	case <-driver.requests:
	case <-time.After(5 * time.Second):
		t.Fatal("connector did not cross the private driver request boundary")
	}
	harness.mustRun(t, projectPath, "server", "down", "--force")
	driver.releaseBlockedRequest()
	_ = session.Close()
	closed = true
	harness.mustRun(t, projectPath, "server", "up", "-d") // hold the server: reads never start it or extend its 200ms test idle timeout
	deadline := time.Now().Add(5 * time.Second)
	for {
		output := harness.mustRun(t, projectPath, "chat", "deliveries", "--recipient", memberID, "--state", "outcome_unknown", "--json")
		if strings.Contains(output, `"code":"server_shutdown"`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("server shutdown did not reconcile execution: %s", output)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func blackboxMemberID(t *testing.T, harness *runtimeHarness, projectPath, displayName string) string {
	t.Helper()
	output := harness.mustRun(t, projectPath, "chat", "members", "--json")
	var page struct {
		Members []struct {
			ID          string `json:"id"`
			DisplayName string `json:"display_name"`
		} `json:"members"`
	}
	if err := json.Unmarshal([]byte(output), &page); err != nil {
		t.Fatal(err)
	}
	for _, member := range page.Members {
		if member.DisplayName == displayName {
			return member.ID
		}
	}
	t.Fatalf("member %q not found: %s", displayName, output)
	return ""
}

func blackboxChannelID(t *testing.T, harness *runtimeHarness, projectPath, name string) string {
	t.Helper()
	output := harness.mustRun(t, projectPath, "chat", "channels", "--json")
	var page struct {
		Channels []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"channels"`
	}
	if err := json.Unmarshal([]byte(output), &page); err != nil {
		t.Fatal(err)
	}
	for _, channel := range page.Channels {
		if channel.Name == name {
			return channel.ID
		}
	}
	t.Fatalf("channel %q not found: %s", name, output)
	return ""
}

type claudeDriverRequest struct {
	Version         int    `json:"version"`
	BindingID       string `json:"binding_id"`
	NativeSessionID string `json:"native_session_id"`
	InputID         string `json:"input_id"`
	Method          string `json:"method"`
	CommandUUID     string `json:"command_uuid"`
	Text            string `json:"text"`
}

type claudeDriverFixture struct {
	path      string
	listener  *net.UnixListener
	requests  chan claudeDriverRequest
	done      chan struct{}
	once      sync.Once
	mode      string
	release   chan struct{}
	relOnce   sync.Once
	contextMu sync.RWMutex
	managed   *connectorchat.ManagedContext
}

func newClaudeDriverFixture(t *testing.T) *claudeDriverFixture {
	return newClaudeDriverFixtureMode(t, "")
}

func newClaudeDriverFixtureMode(t *testing.T, mode string) *claudeDriverFixture {
	t.Helper()
	directory, err := os.MkdirTemp("", "tu-claude-driver.")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "driver.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	listener.SetUnlinkOnClose(true)
	if err = os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	fixture := &claudeDriverFixture{
		path: path, listener: listener, requests: make(chan claudeDriverRequest, 8),
		done: make(chan struct{}), mode: mode, release: make(chan struct{}),
	}
	go fixture.serve()
	t.Cleanup(func() {
		fixture.close()
		_ = os.RemoveAll(directory)
	})
	return fixture
}

func (fixture *claudeDriverFixture) serve() {
	defer close(fixture.done)
	for {
		connection, err := fixture.listener.AcceptUnix()
		if err != nil {
			return
		}
		var request claudeDriverRequest
		err = json.NewDecoder(bufio.NewReader(connection)).Decode(&request)
		if err == nil {
			if request.Method == "managed-context" {
				fixture.contextMu.RLock()
				managed := fixture.managed
				fixture.contextMu.RUnlock()
				response := map[string]any{"version": request.Version, "native_session_id": request.NativeSessionID, "outcome": "failed", "code": "managed_context_unavailable"}
				if managed != nil && request.BindingID == managed.Owner.BindingID && request.NativeSessionID == managed.SubjectValue && request.InputID == "" {
					response = map[string]any{"version": request.Version, "native_session_id": request.NativeSessionID, "outcome": "succeeded", "managed_context": managed}
				}
				_ = json.NewEncoder(connection).Encode(response)
				_ = connection.Close()
				continue
			}
			fixture.requests <- request
			if fixture.mode == "drop_after_request" {
				_ = connection.Close()
				continue
			}
			if fixture.mode == "block_after_request" {
				<-fixture.release
			}
			response := map[string]any{
				"version": request.Version, "input_id": request.InputID, "command_uuid": request.CommandUUID,
				"native_session_id": request.NativeSessionID, "outcome": "succeeded", "receipt_state": "queued",
			}
			_ = json.NewEncoder(connection).Encode(response)
		}
		_ = connection.Close()
	}
}

// This subprocess receives the real enabled-service bootstrap over the normal
// private FD. It forwards it through a test-owned private socket, never argv,
// native configuration, model input or a persistent credential file.
func TestClaudeManagedServiceFixtureProcess(t *testing.T) {
	if os.Getenv("TEAMUP_BOOTSTRAP_FD") == "" {
		return
	}
	bootstrap := os.NewFile(3, "service-bootstrap")
	var document map[string]any
	if err := json.NewDecoder(bootstrap).Decode(&document); err != nil {
		t.Fatal(err)
	}
	_ = bootstrap.Close()
	connection, err := net.Dial("unix", os.Args[len(os.Args)-1])
	if err != nil {
		t.Fatal(err)
	}
	if err := json.NewEncoder(connection).Encode(document); err != nil {
		t.Fatal(err)
	}
	_ = connection.Close()
	client := newExternalAPIClient(document["socket_path"].(string))
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for range ticker.C {
		code, _ := client.request(t, http.MethodPost, "/v1/session:heartbeat", "", document["session_handle"].(string), nil)
		if code != http.StatusOK {
			return
		}
	}
}

func armClaudeManagedFixture(t *testing.T, harness *runtimeHarness, projectPath string, driver *claudeDriverFixture, subject, bindingID string) <-chan error {
	t.Helper()
	directory, err := os.MkdirTemp("", "tu-csvc.")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(directory, 0700); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(directory, "s.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close(); _ = os.RemoveAll(directory) })
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bundle := t.TempDir()
	script := fmt.Sprintf("#!/bin/sh\nexec %q -test.run=^TestClaudeManagedServiceFixtureProcess$ -- %q\n", binary, socket)
	if err := os.WriteFile(filepath.Join(bundle, "fixture-service"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	manifest := map[string]any{"manifest_version": 2, "plugin_id": "teamup.session-manager", "component_kind": "service", "display_name": "Managed fixture authority", "plugin_version": "1.0.0", "protocol": map[string]int{"min": 2, "max": 2}, "entrypoint": map[string]any{"executable": "fixture-service", "arguments": []string{}}, "managed_adapters": []any{map[string]string{"adapter_id": "claude-stream-json", "adapter_version": "1", "subject_namespace": "claude"}}, "operations": []any{}}
	encoded, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundle, "manifest.json"), encoded, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundle, "THIRD_PARTY_NOTICES.txt"), []byte("Test fixture only.\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := plugininstall.InstallLocal(context.Background(), projectPath, bundle); err != nil {
		t.Fatal(err)
	}
	armed := make(chan error, 4)
	go func() {
		for {
			connection, err := listener.AcceptUnix()
			if err != nil {
				return
			}
			var bootstrap struct {
				SocketPath    string `json:"socket_path"`
				SessionHandle string `json:"session_handle"`
			}
			err = json.NewDecoder(connection).Decode(&bootstrap)
			_ = connection.Close()
			if err != nil {
				armed <- err
				continue
			}
			api := newExternalAPIClient(bootstrap.SocketPath)
			// The fixture plays the manager: register the binding before claiming it.
			registration, _ := json.Marshal(map[string]any{"mode": "new", "binding_id": bindingID, "origin": "spawn", "command_id": "cmd_fixture_acquisition"})
			if code, data := api.request(t, http.MethodPost, "/v1/managed/bindings:register", string(registration), bootstrap.SessionHandle, nil); code != http.StatusOK {
				armed <- fmt.Errorf("binding registration status=%d body=%s", code, data)
				continue
			}
			body, _ := json.Marshal(map[string]any{"subject_namespace": "claude", "subject_value": subject, "display_name": "Claude " + subject[:8], "description": nil, "binding_id": bindingID, "acquisition_id": "cmd_fixture_acquisition/1", "expected_revision": 0})
			code, data := api.request(t, http.MethodPost, "/v1/managed/control-owners:claim", string(body), bootstrap.SessionHandle, nil)
			if code != http.StatusOK {
				armed <- fmt.Errorf("managed claim status=%d body=%s", code, data)
				continue
			}
			var claimed struct {
				MemberID string                            `json:"member_id"`
				Owner    connectorchat.ManagedControlOwner `json:"owner"`
			}
			if err := json.Unmarshal(data, &claimed); err != nil {
				armed <- err
				continue
			}
			managed := connectorchat.ManagedContext{SessionHandle: bootstrap.SessionHandle, SubjectNamespace: "claude", SubjectValue: subject, Owner: claimed.Owner}
			if err := managed.Validate("claude", subject); err != nil {
				armed <- err
				continue
			}
			driver.contextMu.Lock()
			driver.managed = &managed
			driver.contextMu.Unlock()
			armed <- nil
		}
	}()
	harness.mustRun(t, projectPath, "plugin", "enable", "teamup.session-manager", "--json")
	select {
	case err := <-armed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("service did not provide exact managed claim context")
	}
	return armed
}

func (fixture *claudeDriverFixture) close() {
	fixture.once.Do(func() {
		fixture.releaseBlockedRequest()
		_ = fixture.listener.Close()
		<-fixture.done
	})
}

func (fixture *claudeDriverFixture) releaseBlockedRequest() {
	fixture.relOnce.Do(func() { close(fixture.release) })
}
