//go:build linux

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/claude"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/plugininstall"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// configTreeSnapshot renders every file under the config folder as
// "relative name, mode, content" lines in name order; a missing folder is the
// empty snapshot.
func configTreeSnapshot(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		fmt.Fprintf(&b, "%s %v %q\n", rel, info.Mode(), data)
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return b.String()
}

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
	// The runtime config is the whole .teamup/config folder (P2 D1); the
	// oracle compares every file in it, not one file that may be absent.
	configDir := filepath.Join(selected.Root, ".teamup", "config")
	configBefore := configTreeSnapshot(t, configDir)

	dryRun := harness.mustRun(t, projectPath, "connector", "claude", "install", "--dry-run")
	if !strings.Contains(dryRun, "Dry run only; no files were changed.") {
		t.Fatalf("dry-run output = %s", dryRun)
	}
	if configAfter := configTreeSnapshot(t, configDir); configAfter != configBefore {
		t.Fatalf("dry run changed project runtime config\nbefore=%s\nafter=%s", configBefore, configAfter)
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
	firstConfig := configTreeSnapshot(t, configDir)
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
		// Wake-ups need no receipt, so the prompt hook no longer passes the
		// submitted prompt; its result adds the unread summary instead.
		bytes.Contains(firstSettings, []byte(`${prompt}`)) ||
		!bytes.Contains(firstSettings, []byte(`"StopFailure"`)) ||
		!bytes.Contains(firstSettings, []byte(`"PreToolUse"`)) ||
		!bytes.Contains(firstSettings, []byte(`"native_subject": "${session_id}"`)) {
		t.Fatalf("Claude hook bootstrap = %s, %v", firstSettings, err)
	}

	second := harness.mustRun(t, projectPath, "connector", "claude", "install")
	if !strings.Contains(second, "Claude connector installed for project "+selected.Binding.ProjectID) {
		t.Fatalf("second install output = %s", second)
	}
	secondConfig := configTreeSnapshot(t, configDir)
	if secondConfig != firstConfig {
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
			!strings.Contains(connector.EvidenceStatus, "no live wake-up run") || len(connector.NativeRoutes) != 3 ||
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
	// Hold the server: the mailbox checks below are reads, and reads never
	// start it or extend its short test idle timeout.
	harness.mustRun(t, projectPath, "server", "up", "-d")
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
	if err != nil || status.IsError {
		t.Fatalf("status = %+v, %v", status, err)
	}
	statusJSON := blackboxReceiptJSON(t, blackboxInboxText(status, err))
	if !strings.Contains(statusJSON, `"native_subject":"`+sessionID+`"`) ||
		strings.Contains(statusJSON, `"delivery_method"`) {
		t.Fatalf("status = %s, %v", statusJSON, err)
	}
	membersOutput := harness.mustRun(t, projectPath, "chat", "members", "--json")
	var members struct {
		Members []struct {
			ID          string `json:"id"`
			DisplayName string `json:"display_name"`
			Membership  string `json:"membership"`
			ControlMode string `json:"control_mode"`
			Presence    string `json:"presence"`
			Activity    *struct {
				Status     string          `json:"status"`
				ObservedAt json.RawMessage `json:"observed_at"`
				Historical bool            `json:"historical"`
			} `json:"activity"`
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
				member.Presence != "online" || member.Activity == nil || member.Activity.Status != "unknown" ||
				string(member.Activity.ObservedAt) != "null" || member.Activity.Historical {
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
	// Without a native route the message waits in the recipient's mailbox; the
	// prompt hook is how the conversation learns of it.
	sent := decodeBlackboxAdmission(t, harness.mustRun(t, projectPath, "chat", "send", "--channel", channelID, "--to", memberID,
		"--text", "pull-only instruction", "--priority", "normal", "--json"), memberID)
	summary := blackboxUnreadSummary(t, harness, projectPath, sent.Message.SenderMemberID)
	assertClaudePromptContext(t, session, sessionID, summary)
	inbox, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "inbox", Arguments: map[string]any{"session_id": sessionID, "after_sequence": 0, "limit": 10},
	})
	inboxText := blackboxInboxText(inbox, err)
	if err != nil || inbox.IsError || !strings.Contains(inboxText, "pull-only instruction") {
		t.Fatalf("pull-only inbox = %s, %v", inboxText, err)
	}
	// Reading is not acknowledging.
	if state := blackboxReadState(t, harness, projectPath, sent.Message.ID, memberID); state != "unread" {
		t.Fatalf("pull-only read state after inbox read = %q", state)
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

func TestClaudeBYOCConnectorUsesNativeSessionSocketForWakeUps(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Claude native-session process fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "claude-native-session-connector")
	harness.deferDown(t, projectPath)
	harness.mustRun(t, projectPath, "connector", "claude", "install")
	// Hold the server: the mailbox checks below are reads, and reads never
	// start it or extend its short test idle timeout.
	harness.mustRun(t, projectPath, "server", "up", "-d")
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
	// Every wake-up is one connection carrying the auth frame and one user
	// message. Accept all of them so a repeated submission is observable.
	prompts := make(chan string, 8)
	socketErrors := make(chan error, 8)
	go func() {
		for {
			connection, acceptErr := listener.AcceptUnix()
			if acceptErr != nil {
				return
			}
			scanner := bufio.NewScanner(connection)
			var auth map[string]any
			if !scanner.Scan() || json.Unmarshal(scanner.Bytes(), &auth) != nil || auth["type"] != "auth" || auth["token"] != "fixture-token" {
				socketErrors <- errors.New("invalid Claude socket auth frame")
				_ = connection.Close()
				continue
			}
			var frame struct {
				Type    string `json:"type"`
				Message struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				} `json:"message"`
			}
			if !scanner.Scan() || json.Unmarshal(scanner.Bytes(), &frame) != nil || frame.Type != "user" || frame.Message.Role != "user" || frame.Message.Content == "" {
				socketErrors <- errors.New("invalid Claude socket message frame")
				_ = connection.Close()
				continue
			}
			prompts <- frame.Message.Content
			_ = connection.Close()
		}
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
	if err != nil || status.IsError {
		t.Fatalf("status = %+v, %v", status, err)
	}
	statusJSON := blackboxReceiptJSON(t, blackboxInboxText(status, err))
	if !strings.Contains(statusJSON, `"member":`) || strings.Contains(statusJSON, `"delivery_method"`) {
		t.Fatalf("native status = %s, %v", statusJSON, err)
	}
	memberID := blackboxMemberID(t, harness, projectPath, "Claude "+sessionID[:8])
	channelID := blackboxChannelID(t, harness, projectPath, "global")

	// The send returns at admission; nothing waits for Claude.
	sent := decodeBlackboxAdmission(t, harness.mustRun(t, projectPath, "chat", "send", "--channel", channelID, "--to", memberID,
		"--text", "native process fixture", "--priority", "normal", "--json"), memberID)
	summary := blackboxUnreadSummary(t, harness, projectPath, sent.Message.SenderMemberID)
	select {
	case prompt := <-prompts:
		// Each socket wake-up is numbered so Claude Code's peer guard never
		// sees two identical bodies from this connector.
		numbered := regexp.MustCompile(`^` + regexp.QuoteMeta(summary) + ` \(wake [1-9][0-9]*\)$`)
		if !numbered.MatchString(prompt) || strings.Contains(prompt, "native process fixture") {
			t.Fatalf("native wake-up = %q, want content-free summary %q with a wake number", prompt, summary)
		}
	case socketErr := <-socketErrors:
		t.Fatal(socketErr)
	case <-time.After(5 * time.Second):
		t.Fatal("Claude connector did not write the native session socket")
	}
	assertNoClaudeSocketWake(t, prompts, socketErrors)
	// A wake-up reads nothing: the message stays unread until the agent
	// acknowledges it.
	if state := blackboxReadState(t, harness, projectPath, sent.Message.ID, memberID); state != "unread" {
		t.Fatalf("read state after wake-up = %q", state)
	}
	// Claude's prompt hook for the submitted wake-up adds the same summary.
	assertClaudePromptContext(t, session, sessionID, summary)

	inbox, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "inbox", Arguments: map[string]any{"session_id": sessionID, "after_sequence": 0, "limit": 10},
	})
	inboxText := blackboxInboxText(inbox, err)
	if err != nil || inbox.IsError || !strings.Contains(inboxText, "native process fixture") {
		t.Fatalf("inbox = %s, %v", inboxText, err)
	}
	// Reading is not acknowledging, and a read starts no further wake-up.
	if state := blackboxReadState(t, harness, projectPath, sent.Message.ID, memberID); state != "unread" {
		t.Fatalf("read state after inbox read = %q", state)
	}
	assertNoClaudeSocketWake(t, prompts, socketErrors)
}

// assertNoClaudeSocketWake fails if the native socket receives another
// submission within a short settling window.
func assertNoClaudeSocketWake(t *testing.T, prompts <-chan string, socketErrors <-chan error) {
	t.Helper()
	select {
	case prompt := <-prompts:
		t.Fatalf("unexpected repeated native wake-up %q", prompt)
	case socketErr := <-socketErrors:
		t.Fatal(socketErr)
	case <-time.After(300 * time.Millisecond):
	}
}

// assertClaudePromptContext runs the UserPromptSubmit hook and checks the
// unread summary it adds as context; an empty want means no context at all.
func assertClaudePromptContext(t *testing.T, session *mcp.ClientSession, sessionID, want string) {
	t.Helper()
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "session_event", Arguments: map[string]any{
		"native_subject": sessionID, "event": "user_prompt_submit",
	}})
	if err != nil || result.IsError {
		t.Fatalf("prompt hook = %+v %s, %v", result, claudeToolText(result), err)
	}
	text := claudeToolText(result)
	if want == "" {
		if strings.Contains(text, "additionalContext") {
			t.Fatalf("prompt hook added context with nothing unread: %s", text)
		}
		return
	}
	var output struct {
		HookSpecificOutput struct {
			HookEventName     string `json:"hookEventName"`
			AdditionalContext string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(text), &output); err != nil || output.HookSpecificOutput.HookEventName != "UserPromptSubmit" ||
		output.HookSpecificOutput.AdditionalContext != want {
		t.Fatalf("prompt hook context = %s, want %q (%v)", text, want, err)
	}
}

// claudeJoinSession joins a Claude BYOC conversation through its join tool.
func claudeJoinSession(t *testing.T, session *mcp.ClientSession, sessionID string) {
	t.Helper()
	joined, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "join", Arguments: map[string]any{
		"session_id": sessionID, "idempotency_key": "blackbox-join",
	}})
	if err != nil || joined == nil || joined.IsError {
		t.Fatalf("join = %+v, %v", joined, err)
	}
	text := claudeToolText(joined)
	if joined.StructuredContent != nil || len(joined.Content) != 1 || !strings.Contains(text, `"outcome":"joined_ready"`) || !strings.Contains(text, `"room_instructions":`) {
		t.Fatalf("join is not one whole text receipt: %s", text)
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

func TestManagedClaudeConnectorWakeUpBlackBox(t *testing.T) {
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
	// Hold the server: the mailbox checks below are reads, and reads never
	// start it or extend its short test idle timeout.
	harness.mustRun(t, projectPath, "server", "up", "-d")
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
		t.Fatalf("attach = %+v, %v: %s", attached, err, claudeToolText(attached))
	}
	status, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "status", Arguments: map[string]any{}})
	if err != nil || status.IsError {
		t.Fatalf("status = %+v, %v", status, err)
	}
	statusJSON := blackboxReceiptJSON(t, blackboxInboxText(status, err))
	if !strings.Contains(statusJSON, `"control_mode":"managed"`) || strings.Contains(statusJSON, `"delivery_method"`) {
		t.Fatalf("status = %s, %v", statusJSON, err)
	}
	memberID := blackboxMemberID(t, harness, projectPath, "Claude "+sessionID[:8])
	channelID := blackboxChannelID(t, harness, projectPath, "global")
	// The managed connector publishes its controller's activity to the real
	// core (owner, 2026-10-14: managed Claude only showed "unknown").
	expectBlackboxActivity(t, harness, projectPath, memberID, "idle")

	sendArgs := []string{"chat", "send", "--channel", channelID, "--to", memberID,
		"--text", "Perform the managed Claude fixture task.", "--priority", "normal",
		"--idempotency-key", "managed-claude-native-input", "--json"}
	sent := decodeBlackboxAdmission(t, harness.mustRun(t, projectPath, sendArgs...), memberID)
	summary := blackboxUnreadSummary(t, harness, projectPath, sent.Message.SenderMemberID)
	// The managed route starts a turn with the content-free summary; the
	// driver's success only ends that native call.
	first := expectClaudeDriverWake(t, driver, bindingID, sessionID, summary)
	if state := blackboxReadState(t, harness, projectPath, sent.Message.ID, memberID); state != "unread" {
		t.Fatalf("read state after managed wake-up = %q", state)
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
	// The mail survived the restart unread but was already covered by the
	// first wake-up, so the fresh attachment is not woken for it alone; the
	// next batch wakes it with a fresh native input.
	select {
	case repeat := <-driver.requests:
		t.Fatalf("managed Claude was woken again after the restart: %+v", repeat)
	case <-time.After(300 * time.Millisecond):
	}
	next := decodeBlackboxAdmission(t, harness.mustRun(t, projectPath, "chat", "send", "--channel", channelID, "--to", memberID,
		"--text", "Perform the second managed Claude fixture task.", "--priority", "normal", "--json"), memberID)
	batch := blackboxTwoUnreadSummary(blackboxUnreadSummary(t, harness, projectPath, next.Message.SenderMemberID))
	if again := expectClaudeDriverWake(t, driver, bindingID, sessionID, batch); again.InputID == first.InputID || batch == summary {
		t.Fatalf("restart batch wake-up reused native input %s", again.InputID)
	}
	replayed := harness.mustRun(t, projectPath, sendArgs...)
	if !strings.Contains(replayed, `"idempotency_replayed":true`) || !strings.Contains(replayed, sent.Message.ID) {
		t.Fatalf("restart lost the committed original admission: %s", replayed)
	}

	// An idempotent replay admits nothing new, so it wakes nobody; the
	// message is still waiting in the mailbox for the agent to read.
	select {
	case duplicate := <-driver.requests:
		t.Fatalf("managed Claude was woken again by an idempotent replay: %+v", duplicate)
	case <-time.After(300 * time.Millisecond):
	}
	inbox, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "inbox", Arguments: map[string]any{"after_sequence": 0, "limit": 10}})
	inboxText := blackboxInboxText(inbox, err)
	if err != nil || inbox.IsError || !strings.Contains(inboxText, "Perform the managed Claude fixture task.") {
		t.Fatalf("managed inbox = %s, %v", inboxText, err)
	}
	if state := blackboxReadState(t, harness, projectPath, sent.Message.ID, memberID); state != "unread" {
		t.Fatalf("read state after restart and inbox read = %q", state)
	}
	// Only an explicit acknowledge of the exact ID marks it read.
	acknowledged, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "acknowledge", Arguments: map[string]any{"ids": []string{sent.Message.ID}}})
	if receipt := blackboxInboxText(acknowledged, err); err != nil || acknowledged.IsError || !strings.Contains(receipt, `"acknowledged"`) {
		t.Fatalf("managed acknowledge = %s, %v", receipt, err)
	}
	if state := blackboxReadState(t, harness, projectPath, sent.Message.ID, memberID); state != "acknowledged" {
		t.Fatalf("read state after acknowledge = %q", state)
	}
}

// expectClaudeDriverWake waits for one private driver request and checks it
// is a wake-up: a fresh input carrying only the unread summary.
func expectClaudeDriverWake(t *testing.T, driver *claudeDriverFixture, bindingID, sessionID, summary string) claudeDriverRequest {
	t.Helper()
	select {
	case request := <-driver.requests:
		if request.BindingID != bindingID || request.NativeSessionID != sessionID || !strings.HasPrefix(request.InputID, "inp_") ||
			request.CommandUUID == "" || request.Text != summary {
			t.Fatalf("driver request = %+v, want wake-up %q", request, summary)
		}
		return request
	case <-time.After(5 * time.Second):
		t.Fatal("connector did not invoke private Claude driver")
		return claudeDriverRequest{}
	}
}

func TestManagedClaudeConnectorDriverFailureBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping managed Claude connector process fixture in short mode")
	}
	for _, test := range []struct {
		name, mode      string
		closeBeforeSend bool
	}{
		{name: "driver absent before request", closeBeforeSend: true},
		{name: "response lost after request", mode: "drop_after_request"},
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
			harness.mustRun(t, projectPath, "server", "up", "-d") // hold the server for the read-state checks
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
			sent := decodeBlackboxAdmission(t, harness.mustRun(t, projectPath, "chat", "send", "--channel", channelID, "--to", memberID,
				"--text", "Exercise the private driver failure boundary.", "--priority", "normal", "--json"), memberID)
			if test.closeBeforeSend {
				time.Sleep(300 * time.Millisecond)
			} else {
				expectClaudeDriverWake(t, driver, bindingID, sessionID, blackboxUnreadSummary(t, harness, projectPath, sent.Message.SenderMemberID))
			}
			// A failed wake-up loses nothing: the message stays unread in the
			// mailbox and the agent can still read it.
			if state := blackboxReadState(t, harness, projectPath, sent.Message.ID, memberID); state != "unread" {
				t.Fatalf("read state after driver failure = %q", state)
			}
			inbox, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "inbox", Arguments: map[string]any{"after_sequence": 0, "limit": 10}})
			inboxText := blackboxInboxText(inbox, err)
			if err != nil || inbox.IsError || !strings.Contains(inboxText, "Exercise the private driver failure boundary.") {
				t.Fatalf("inbox after driver failure = %s, %v", inboxText, err)
			}
		})
	}
}

// blackboxAdmission is what a send returns in the mailbox model: the admitted
// message with one read state per recipient, and no per-recipient delivery.
type blackboxAdmission struct {
	Message struct {
		ID               string `json:"id"`
		AcceptedSequence int64  `json:"accepted_sequence"`
		SenderMemberID   string `json:"sender_member_id"`
		ReadState        []struct {
			MemberID string `json:"member_id"`
			State    string `json:"state"`
		} `json:"read_state"`
	} `json:"message"`
}

// decodeBlackboxAdmission checks a send returned at admission with the single
// recipient unread.
func decodeBlackboxAdmission(t *testing.T, output, recipientID string) blackboxAdmission {
	t.Helper()
	var admission blackboxAdmission
	if err := json.Unmarshal([]byte(output), &admission); err != nil || admission.Message.ID == "" ||
		admission.Message.AcceptedSequence < 1 || admission.Message.SenderMemberID == "" ||
		len(admission.Message.ReadState) != 1 || admission.Message.ReadState[0].MemberID != recipientID ||
		admission.Message.ReadState[0].State != "unread" ||
		strings.Contains(output, `"recipient_results"`) || strings.Contains(output, `"delivery_id"`) {
		t.Fatalf("admission = %s, %v", output, err)
	}
	return admission
}

// blackboxReadState returns one recipient's mailbox state for a message.
func blackboxReadState(t *testing.T, harness *runtimeHarness, projectPath, messageID, memberID string) string {
	t.Helper()
	output := harness.mustRun(t, projectPath, "chat", "show", messageID, "--json")
	type readState struct {
		MemberID string `json:"member_id"`
		State    string `json:"state"`
	}
	var shown struct {
		ReadState []readState `json:"read_state"`
		Message   *struct {
			ReadState []readState `json:"read_state"`
		} `json:"message"`
	}
	if err := json.Unmarshal([]byte(output), &shown); err != nil {
		t.Fatalf("show %s: %v; output=%s", messageID, err, output)
	}
	states := shown.ReadState
	if shown.Message != nil {
		states = shown.Message.ReadState
	}
	for _, state := range states {
		if state.MemberID == memberID {
			return state.State
		}
	}
	t.Fatalf("message %s has no read state for %s: %s", messageID, memberID, output)
	return ""
}

// blackboxUnreadSummary is the wake-up line for one unread message from the
// given sender, as connectorchat.FormatMailboxSummary renders it.
func blackboxUnreadSummary(t *testing.T, harness *runtimeHarness, projectPath, senderID string) string {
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
		if member.ID == senderID {
			return "Teamup: 1 unread; from " + member.DisplayName + ". Read inbox."
		}
	}
	t.Fatalf("sender %s not found: %s", senderID, output)
	return ""
}

// blackboxTwoUnreadSummary is the content-free line for a batch of two unread
// messages from the sender blackboxUnreadSummary names.
func blackboxTwoUnreadSummary(oneUnread string) string {
	return strings.Replace(oneUnread, "1 unread", "2 unread", 1)
}

func expectBlackboxActivity(t *testing.T, harness *runtimeHarness, projectPath, memberID, want string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	last := ""
	for time.Now().Before(deadline) {
		var page struct {
			Members []struct {
				ID       string `json:"id"`
				Activity *struct {
					Status     string  `json:"status"`
					ObservedAt *string `json:"observed_at"`
				} `json:"activity"`
			} `json:"members"`
		}
		if err := json.Unmarshal([]byte(harness.mustRun(t, projectPath, "chat", "members", "--json")), &page); err != nil {
			t.Fatal(err)
		}
		for _, member := range page.Members {
			if member.ID == memberID && member.Activity != nil {
				last = member.Activity.Status
				if last == want && member.Activity.ObservedAt != nil {
					return
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("member %s activity = %q, want %q with an observation time", memberID, last, want)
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
		done: make(chan struct{}), mode: mode,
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
			// The connector's activity read is answered here, apart from the
			// delivery requests the tests inspect.
			if request.Method == "status" {
				response := map[string]any{"version": request.Version, "native_session_id": request.NativeSessionID, "outcome": "failed", "code": "invalid_request", "summary": "rejected"}
				if request.InputID == "" && request.CommandUUID == "" && request.Text == "" {
					response = map[string]any{"version": request.Version, "native_session_id": request.NativeSessionID, "outcome": "succeeded",
						"status": "idle", "observed_at": time.Now().UTC().Format(time.RFC3339Nano)}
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
	emptySchema := map[string]any{"type": "object", "additionalProperties": false}
	manifest := map[string]any{"manifest_version": 2, "plugin_id": "teamup.session-manager", "component_kind": "service", "display_name": "Managed fixture authority", "plugin_version": "1.0.0", "protocol": map[string]int{"min": 2, "max": 2}, "entrypoint": map[string]any{"executable": "fixture-service", "arguments": []string{}}, "managed_adapters": []any{map[string]string{"adapter_id": "claude-stream-json", "adapter_version": "1", "subject_namespace": "claude"}}, "operations": []any{map[string]any{"id": "worker.spawn", "version": 1, "description": "Fixture spawn authority", "destructive": true, "allowed_callers": []string{"operator"}, "input_schema": emptySchema, "result_schema": emptySchema}}}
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
	var authorityCommandID string
	var authorityDocument map[string]any
	var authorityOwner connectorchat.ManagedControlOwner
	go func() {
		for {
			connection, err := listener.AcceptUnix()
			if err != nil {
				return
			}
			var bootstrap struct {
				SocketPath    string `json:"socket_path"`
				SessionHandle string `json:"session_handle"`
				ServiceID     string `json:"service_id"`
			}
			err = json.NewDecoder(connection).Decode(&bootstrap)
			_ = connection.Close()
			if err != nil {
				armed <- err
				continue
			}
			api := newExternalAPIClient(bootstrap.SocketPath)
			var code int
			var data []byte
			publication := `{"ready":true,"operations":[{"id":"worker.spawn","version":1,"allowed_callers":["operator"]}]}`
			if code, data := api.request(t, http.MethodPost, "/v1/services/"+bootstrap.ServiceID+":health-and-operations", publication, bootstrap.SessionHandle, nil); code != http.StatusOK {
				armed <- fmt.Errorf("service publication status=%d body=%s", code, data)
				continue
			}
			if authorityOwner.BindingID != "" {
				managed := connectorchat.ManagedContext{SessionHandle: bootstrap.SessionHandle, SubjectNamespace: "claude", SubjectValue: subject, Owner: authorityOwner}
				driver.contextMu.Lock()
				driver.managed = &managed
				driver.contextMu.Unlock()
				armed <- nil
				continue
			}
			if authorityCommandID == "" {
				operator, _ := externalOperator(t, api, false)
				code, data = api.request(t, http.MethodPost, "/v1/services/"+bootstrap.ServiceID+"/commands", `{"operation_id":"worker.spawn","operation_version":1,"arguments":{}}`, operator, map[string]string{"Idempotency-Key": "fixture-spawn-authority"})
				if code != http.StatusCreated {
					armed <- fmt.Errorf("spawn admission status=%d body=%s", code, data)
					continue
				}
				code, data = api.request(t, http.MethodPost, "/v1/service-commands:claim", "", bootstrap.SessionHandle, nil)
				var claimedCommand struct {
					Command struct {
						ID              string         `json:"command_id"`
						EffectAuthority map[string]any `json:"effect_authority"`
					} `json:"command"`
				}
				if code != http.StatusOK || json.Unmarshal(data, &claimedCommand) != nil || claimedCommand.Command.ID == "" {
					armed <- fmt.Errorf("spawn dispatch status=%d body=%s", code, data)
					continue
				}
				authorityCommandID, authorityDocument = claimedCommand.Command.ID, claimedCommand.Command.EffectAuthority
			}
			registration, _ := json.Marshal(map[string]any{"mode": "new", "binding_id": bindingID, "origin": "spawn", "command_id": authorityCommandID, "effect_authority": authorityDocument})
			if code, data := api.request(t, http.MethodPost, "/v1/managed/bindings:register", string(registration), bootstrap.SessionHandle, nil); code != http.StatusOK {
				armed <- fmt.Errorf("binding registration status=%d body=%s", code, data)
				continue
			}
			body, _ := json.Marshal(map[string]any{"subject_namespace": "claude", "subject_value": subject, "display_name": "Claude " + subject[:8], "description": nil, "binding_id": bindingID, "acquisition_id": authorityCommandID + "/1", "expected_revision": 0, "effect_authority": authorityDocument})
			code, data = api.request(t, http.MethodPost, "/v1/managed/control-owners:claim", string(body), bootstrap.SessionHandle, nil)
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
			claimed.Owner.EffectAuthority = connectorchat.EffectAuthority{CommandID: authorityCommandID, Epoch: 1}
			authorityOwner = claimed.Owner
			if code, report := api.request(t, http.MethodPost, "/v1/service-commands/"+authorityCommandID+":report-result", `{"report_key":"fixture-spawn-result","kind":"ordinary","outcome":"succeeded","result":{},"effect_authority":{"command_id":"`+authorityCommandID+`","epoch":1}}`, bootstrap.SessionHandle, nil); code != http.StatusOK {
				armed <- fmt.Errorf("spawn result status=%d body=%s", code, report)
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
		_ = fixture.listener.Close()
		<-fixture.done
	})
}

// blackboxInboxText is a mailbox tool's single text result; mailbox tools
// return no structured content.
func blackboxInboxText(result *mcp.CallToolResult, err error) string {
	if err != nil || result == nil {
		return ""
	}
	if result.StructuredContent != nil {
		return "unexpected structured content"
	}
	return claudeToolText(result)
}
