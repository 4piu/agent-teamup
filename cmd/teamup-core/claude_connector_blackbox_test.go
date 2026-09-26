//go:build linux

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/claude"
	"github.com/4piu/agent-teamup/internal/httpapi"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/project"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestClaudeBootstrapAndAuthorizationBlackBox(t *testing.T) {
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
	if !strings.Contains(dryRun, "adapter authorization: install teamup.claude/1 (claude-code-session-v1)") ||
		!strings.Contains(dryRun, "Dry run only; no files were changed.") {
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
	assertClaudeDiagnosticState(t, harness.mustRun(t, projectPath, "diagnostics", "--json"), "installed", "authorized")
	firstMCP, err := os.ReadFile(filepath.Join(projectPath, ".mcp.json"))
	if err != nil || !bytes.Contains(firstMCP, []byte(`"TEAMUP_CLAUDE_CONNECTOR": "byoc-v1"`)) {
		t.Fatalf("Claude MCP bootstrap = %s, %v", firstMCP, err)
	}
	settingsPath := filepath.Join(projectPath, ".claude", "settings.json")
	firstSettings, err := os.ReadFile(settingsPath)
	if err != nil || !bytes.Contains(firstSettings, []byte(`"tool": "session_check"`)) ||
		!bytes.Contains(firstSettings, []byte(`"tool": "session_event"`)) ||
		!bytes.Contains(firstSettings, []byte(`"UserPromptSubmit"`)) ||
		!bytes.Contains(firstSettings, []byte(`"prompt": "${prompt}"`)) ||
		!bytes.Contains(firstSettings, []byte(`"StopFailure"`)) ||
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
	assertClaudeDiagnosticState(t, harness.mustRun(t, projectPath, "diagnostics", "--json"), "not_installed", "not_authorized")
	removedMCP, err := os.ReadFile(filepath.Join(projectPath, ".mcp.json"))
	if err != nil || bytes.Contains(removedMCP, []byte(`"teamup"`)) {
		t.Fatalf("Claude MCP uninstall = %s, %v", removedMCP, err)
	}
	removedSettings, err := os.ReadFile(settingsPath)
	if err != nil || bytes.Contains(removedSettings, []byte(`"session_check"`)) || bytes.Contains(removedSettings, []byte(`"session_event"`)) {
		t.Fatalf("Claude hook uninstall = %s, %v", removedSettings, err)
	}
}

func assertClaudeDiagnosticState(t *testing.T, output, installState, authorizationState string) {
	t.Helper()
	var report struct {
		Connectors []struct {
			AdapterID          string `json:"adapter_id"`
			InstallState       string `json:"install_state"`
			AuthorizationState string `json:"authorization_state"`
			EvidenceStatus     string `json:"evidence_status"`
			Methods            []struct {
				MethodID string `json:"method_id"`
			} `json:"methods"`
		} `json:"connectors"`
	}
	if err := json.Unmarshal([]byte(output), &report); err != nil {
		t.Fatalf("decode diagnostics: %v; output=%s", err, output)
	}
	for _, connector := range report.Connectors {
		if connector.AdapterID != claude.AdapterID {
			continue
		}
		if connector.InstallState != installState || connector.AuthorizationState != authorizationState ||
			connector.EvidenceStatus != "passing" || len(connector.Methods) != 3 ||
			connector.Methods[0].MethodID != claude.CompatibilityMethodID || connector.Methods[1].MethodID != claude.QueueMethodID ||
			connector.Methods[2].MethodID != claude.SessionMessageMethodID {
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

	const sessionID = "123e4567-e89b-12d3-a456-426614174000"
	command := harness.command(projectPath, []string{
		"CLAUDE_CODE_SESSION_ID=" + sessionID,
		"CLAUDE_PROJECT_DIR=" + projectPath,
	}, "connector", "claude", "mcp")
	client := mcp.NewClient(&mcp.Implementation{Name: "claude-byoc-blackbox", Version: "1"}, nil)
	connectCtx, cancelConnect := context.WithTimeout(context.Background(), 10*time.Second)
	session, err := client.Connect(connectCtx, &mcp.CommandTransport{Command: command}, nil)
	cancelConnect()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })

	status, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "status", Arguments: map[string]any{}})
	statusJSON, _ := json.Marshal(status.StructuredContent)
	if err != nil || status.IsError || !strings.Contains(string(statusJSON), `"native_subject":"`+sessionID+`"`) ||
		strings.Contains(string(statusJSON), `"delivery_method"`) {
		t.Fatalf("status = %s, %v", statusJSON, err)
	}
	membersOutput := harness.mustRun(t, projectPath, "chat", "members", "--json")
	if !strings.Contains(membersOutput, `"display_name":"Claude `+sessionID[:8]+`"`) ||
		!strings.Contains(membersOutput, `"online":true`) {
		t.Fatalf("BYOC member = %s", membersOutput)
	}
	var members struct {
		Members []struct {
			ID          string `json:"id"`
			DisplayName string `json:"display_name"`
		} `json:"members"`
	}
	if err := json.Unmarshal([]byte(membersOutput), &members); err != nil {
		t.Fatal(err)
	}
	memberID := ""
	for _, member := range members.Members {
		if member.DisplayName == "Claude "+sessionID[:8] {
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
		"--text", "pull-only instruction", "--allow-offline-agent", "--json")
	if strings.Contains(sent, `"deliveries":[{`) {
		t.Fatalf("pull-only send fabricated native delivery: %s", sent)
	}
	inbox, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "inbox", Arguments: map[string]any{"after_sequence": 0, "limit": 10},
	})
	inboxJSON, _ := json.Marshal(inbox.StructuredContent)
	if err != nil || inbox.IsError || !strings.Contains(string(inboxJSON), "pull-only instruction") {
		t.Fatalf("pull-only inbox = %s, %v", inboxJSON, err)
	}

	wrongCommand := harness.command(projectPath, []string{
		"CLAUDE_CODE_SESSION_ID=not-a-uuid",
		"CLAUDE_PROJECT_DIR=" + projectPath,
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
	status, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "status", Arguments: map[string]any{}})
	statusJSON, _ := json.Marshal(status.StructuredContent)
	if err != nil || status.IsError || !strings.Contains(string(statusJSON), `"delivery_method":"`+claude.SessionMessageMethodID+`"`) {
		t.Fatalf("native status = %s, %v", statusJSON, err)
	}
	memberID := blackboxMemberID(t, harness, projectPath, "Claude "+sessionID[:8])
	channelID := blackboxChannelID(t, harness, projectPath, "global")
	harness.mustRun(t, projectPath, "chat", "send", "--channel", channelID, "--to", memberID,
		"--text", "native process fixture", "--delivery-method", claude.SessionMessageMethodID,
		"--contract-version", "1", "--delivery-arguments", "{}", "--json")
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
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		deliveries, runErr := harness.run(projectPath, nil, "chat", "deliveries", "--recipient", memberID, "--state", "succeeded", "--json")
		if runErr == nil && strings.Contains(deliveries, `"terminal_code":"native_session_message_observed"`) {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("native session-message delivery did not reach succeeded")
}

func TestManagedClaudeConnectorDeliveryBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping managed Claude connector process fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "claude-managed-connector")
	harness.deferDown(t, projectPath)
	// This connector-only fixture has no session-manager service. Authorize
	// its exact managed triple explicitly; production derives the same grant
	// from the enabled manager manifest instead of BYOC configuration.
	permission := httpapi.AgentAdapterPermission{
		AdapterID: claude.ManagedAdapterID, AdapterVersion: claude.ManagedAdapterVersion, SubjectNamespace: claude.SubjectNamespace,
	}
	if _, err := runtimecore.ConfigureAgentAdapter(context.Background(), projectPath, permission, true); err != nil {
		t.Fatal(err)
	}

	const (
		sessionID = "123e4567-e89b-12d3-a456-426614174000"
		bindingID = "bnd_0123456789abcdef0123456789abcdef"
	)
	driver := newClaudeDriverFixture(t)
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
	if err != nil || status.IsError || !strings.Contains(string(statusJSON), `"delivery_method":"claude/queue-message"`) {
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

	harness.mustRun(t, projectPath, "chat", "send", "--channel", channelID, "--to", memberID,
		"--text", "Perform the managed Claude fixture task.", "--delivery-method", claude.QueueMethodID,
		"--contract-version", "1", "--delivery-arguments", "{}", "--json")
	select {
	case request := <-driver.requests:
		if request.BindingID != bindingID || request.NativeSessionID != sessionID || request.DeliveryID == "" ||
			request.CommandUUID == "" || !strings.Contains(request.Text, "Perform the managed Claude fixture task.") {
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
			if !strings.Contains(string(envelope.Deliveries[0]), "queued_command_uuid") || !strings.Contains(string(envelope.Deliveries[0]), sessionID) {
				t.Fatalf("delivery result omitted native receipt: %s", envelope.Deliveries[0])
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Claude delivery did not succeed: %s", deliveries)
		}
		time.Sleep(25 * time.Millisecond)
	}

	harness.mustRun(t, projectPath, "server", "down", "--force")
	reconnectDeadline := time.Now().Add(5 * time.Second)
	for {
		snapshot, snapshotErr := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "room_snapshot", Arguments: map[string]any{}})
		if snapshotErr == nil && snapshot != nil && !snapshot.IsError {
			break
		}
		if time.Now().After(reconnectDeadline) {
			t.Fatalf("managed Claude connector did not recover after server restart: err=%v result=%+v", snapshotErr, snapshot)
		}
		time.Sleep(100 * time.Millisecond)
	}
	membersAfterRestart := harness.mustRun(t, projectPath, "chat", "members", "--json")
	if !strings.Contains(membersAfterRestart, memberID) || strings.Count(membersAfterRestart, "Claude "+sessionID[:8]) != 1 {
		t.Fatalf("same Claude session did not recover as one stable member: %s", membersAfterRestart)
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
		{name: "driver absent before request", state: "failed", code: "native_not_executed", closeBeforeSend: true},
		{name: "response lost after request", mode: "drop_after_request", state: "outcome_unknown", code: "native_result_unknown"},
	} {
		t.Run(test.name, func(t *testing.T) {
			harness := newRuntimeHarness(t)
			projectPath := harness.newProject(t, "claude-driver-failure")
			harness.deferDown(t, projectPath)
			permission := httpapi.AgentAdapterPermission{
				AdapterID: claude.ManagedAdapterID, AdapterVersion: claude.ManagedAdapterVersion, SubjectNamespace: claude.SubjectNamespace,
			}
			if _, err := runtimecore.ConfigureAgentAdapter(context.Background(), projectPath, permission, true); err != nil {
				t.Fatal(err)
			}
			const (
				sessionID = "123e4567-e89b-12d3-a456-426614174000"
				bindingID = "bnd_0123456789abcdef0123456789abcdef"
			)
			driver := newClaudeDriverFixtureMode(t, test.mode)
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
				"--text", "Exercise the private driver failure boundary.", "--delivery-method", claude.QueueMethodID,
				"--contract-version", "1", "--delivery-arguments", "{}", "--json")
			deadline := time.Now().Add(5 * time.Second)
			for {
				output := harness.mustRun(t, projectPath, "chat", "deliveries", "--recipient", memberID, "--state", test.state, "--json")
				if strings.Contains(output, `"terminal_code":"`+test.code+`"`) {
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
	permission := httpapi.AgentAdapterPermission{
		AdapterID: claude.ManagedAdapterID, AdapterVersion: claude.ManagedAdapterVersion, SubjectNamespace: claude.SubjectNamespace,
	}
	if _, err := runtimecore.ConfigureAgentAdapter(context.Background(), projectPath, permission, true); err != nil {
		t.Fatal(err)
	}
	const (
		sessionID = "123e4567-e89b-12d3-a456-426614174000"
		bindingID = "bnd_0123456789abcdef0123456789abcdef"
	)
	driver := newClaudeDriverFixtureMode(t, "block_after_request")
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
		"--text", "Hold the native execution boundary.", "--delivery-method", claude.QueueMethodID,
		"--contract-version", "1", "--delivery-arguments", "{}", "--json")
	select {
	case <-driver.requests:
	case <-time.After(5 * time.Second):
		t.Fatal("connector did not cross the private driver request boundary")
	}
	harness.mustRun(t, projectPath, "server", "down", "--force")
	driver.releaseBlockedRequest()
	_ = session.Close()
	closed = true
	deadline := time.Now().Add(5 * time.Second)
	for {
		output := harness.mustRun(t, projectPath, "chat", "deliveries", "--recipient", memberID, "--state", "outcome_unknown", "--json")
		if strings.Contains(output, `"terminal_code":"server_shutdown"`) {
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
	DeliveryID      string `json:"delivery_id"`
	CommandUUID     string `json:"command_uuid"`
	Text            string `json:"text"`
}

type claudeDriverFixture struct {
	path     string
	listener *net.UnixListener
	requests chan claudeDriverRequest
	done     chan struct{}
	once     sync.Once
	mode     string
	release  chan struct{}
	relOnce  sync.Once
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
			fixture.requests <- request
			if fixture.mode == "drop_after_request" {
				_ = connection.Close()
				continue
			}
			if fixture.mode == "block_after_request" {
				<-fixture.release
			}
			response := map[string]any{
				"version": request.Version, "delivery_id": request.DeliveryID, "command_uuid": request.CommandUUID,
				"native_session_id": request.NativeSessionID, "outcome": "succeeded", "receipt_state": "queued",
			}
			_ = json.NewEncoder(connection).Encode(response)
		}
		_ = connection.Close()
	}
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
