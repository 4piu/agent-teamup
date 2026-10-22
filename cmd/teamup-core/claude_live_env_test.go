//go:build linux

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

// claudeCredentialVariables are the CLAUDE_* names a child Claude may need to
// authenticate or select its provider and configuration directory. Source:
// the Claude Code environment-variable reference and the names present in the
// Claude Code 2.1.288 executable. *_FILE_DESCRIPTOR variants are omitted
// because a child started by exec does not inherit the parent's descriptor.
var claudeCredentialVariables = map[string]bool{
	"CLAUDE_CONFIG_DIR":                            true,
	"CLAUDE_CODE_OAUTH_TOKEN":                      true,
	"CLAUDE_CODE_OAUTH_REFRESH_TOKEN":              true,
	"CLAUDE_CODE_OAUTH_SCOPES":                     true,
	"CLAUDE_CODE_OAUTH_CLIENT_ID":                  true,
	"CLAUDE_CODE_API_KEY_HELPER_TTL_MS":            true,
	"CLAUDE_CODE_CLIENT_CERT":                      true,
	"CLAUDE_CODE_CLIENT_KEY":                       true,
	"CLAUDE_CODE_CLIENT_KEY_PASSPHRASE":            true,
	"CLAUDE_CODE_USE_BEDROCK":                      true,
	"CLAUDE_CODE_USE_VERTEX":                       true,
	"CLAUDE_CODE_USE_FOUNDRY":                      true,
	"CLAUDE_CODE_USE_MANTLE":                       true,
	"CLAUDE_CODE_USE_GATEWAY":                      true,
	"CLAUDE_CODE_USE_ANTHROPIC_AWS":                true,
	"CLAUDE_CODE_USE_ANTHROPIC_GOOGLE_CLOUD":       true,
	"CLAUDE_CODE_SKIP_BEDROCK_AUTH":                true,
	"CLAUDE_CODE_SKIP_VERTEX_AUTH":                 true,
	"CLAUDE_CODE_SKIP_FOUNDRY_AUTH":                true,
	"CLAUDE_CODE_SKIP_MANTLE_AUTH":                 true,
	"CLAUDE_CODE_SKIP_ANTHROPIC_AWS_AUTH":          true,
	"CLAUDE_CODE_SKIP_ANTHROPIC_GOOGLE_CLOUD_AUTH": true,
}

// claudeChildEnvironment removes a parent Claude session's markers, such as
// CLAUDE_CODE_CHILD_SESSION or CLAUDE_PID, so a live test's Claude starts as
// an independent root session. Credential and provider names are kept;
// ANTHROPIC_* and every other variable pass through unchanged.
func claudeChildEnvironment(base []string) []string {
	result := make([]string, 0, len(base))
	for _, value := range base {
		name := strings.SplitN(value, "=", 2)[0]
		if (strings.HasPrefix(name, "CLAUDE_") || name == "CLAUDECODE") && !claudeCredentialVariables[name] {
			continue
		}
		result = append(result, value)
	}
	return result
}

// liveClaudeEnvironment is the environment for a live test's child Claude:
// the developer's credentials with this harness's isolated Teamup state. It
// starts from hostEnvironment because the harness has already replaced HOME
// in this process.
func liveClaudeEnvironment(harness *runtimeHarness) []string {
	return claudeChildEnvironment(replaceEnvironment(hostEnvironment, harness.env,
		"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR"))
}

// installClaudeConnector installs through the test-owned manager, as a real
// install does, so .mcp.json records that absolute manager rather than a bare
// "teamup" resolved from the developer's PATH.
func installClaudeConnector(t *testing.T, harness *runtimeHarness, projectPath string, arguments ...string) string {
	t.Helper()
	command := append([]string{"connector", "claude", "install"}, arguments...)
	output, err := harness.run(projectPath, []string{"TEAMUP_MANAGER_EXECUTABLE=" + testTeamupManager(t)}, command...)
	if err != nil {
		t.Fatalf("teamup %v: %v\n%s", command, err, output)
	}
	return output
}

// lockedBuffer lets a failure message read child stderr while exec may still
// be copying into it.
type lockedBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (buffer *lockedBuffer) Write(data []byte) (int, error) {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	return buffer.buffer.Write(data)
}

func (buffer *lockedBuffer) String() string {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	return buffer.buffer.String()
}

// environmentValue returns the last value for name, as exec would use it.
func environmentValue(environment []string, name string) string {
	value := ""
	for _, entry := range environment {
		if strings.HasPrefix(entry, name+"=") {
			value = strings.TrimPrefix(entry, name+"=")
		}
	}
	return value
}

func TestClaudeChildEnvironmentKeepsEveryCredentialVariable(t *testing.T) {
	var base []string
	for name := range claudeCredentialVariables {
		base = append(base, name+"=dummy")
	}
	sort.Strings(base)
	dropped := []string{"CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR=3", "CLAUDE_CODE_API_KEY_FILE_DESCRIPTOR=4"}
	got := claudeChildEnvironment(append(append([]string{}, base...), dropped...))
	if len(base) != 22 || strings.Join(got, "\n") != strings.Join(base, "\n") {
		t.Fatalf("credential variables = %d kept:\n%s", len(base), strings.Join(got, "\n"))
	}
}

func TestClaudeChildEnvironmentDropsParentSessionMarkers(t *testing.T) {
	got := claudeChildEnvironment([]string{
		"CLAUDE_CODE_CHILD_SESSION=1", "CLAUDE_PID=4242", "CLAUDE_CODE_ENTRYPOINT=claude-vscode",
		"CLAUDE_EFFORT=medium", "CLAUDECODE=1", "CLAUDE_CODE_SESSION_ID=parent",
		"CLAUDE_CODE_OAUTH_TOKEN=dummy-oauth", "CLAUDE_CONFIG_DIR=/dummy/claude",
		"CLAUDE_CODE_USE_BEDROCK=1", "CLAUDE_CODE_SKIP_VERTEX_AUTH=1",
		"ANTHROPIC_API_KEY=dummy-key", "PATH=/usr/bin", "HOME=/home/dummy",
	})
	want := []string{
		"CLAUDE_CODE_OAUTH_TOKEN=dummy-oauth", "CLAUDE_CONFIG_DIR=/dummy/claude",
		"CLAUDE_CODE_USE_BEDROCK=1", "CLAUDE_CODE_SKIP_VERTEX_AUTH=1",
		"ANTHROPIC_API_KEY=dummy-key", "PATH=/usr/bin", "HOME=/home/dummy",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("child environment =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// The installed Claude MCP command must be the test-owned manager, and that
// manager must delegate to the project core and serve the Teamup tools. This is
// the model-free half of every Claude live test's launch path.
func TestClaudeInstalledMCPLaunchesTestOwnedManager(t *testing.T) {
	manager := testTeamupManager(t)
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "claude-installed-mcp")
	harness.deferDown(t, projectPath)
	installClaudeConnector(t, harness, projectPath)
	// The child Claude must keep the developer's HOME, where its credentials
	// live, while Teamup state stays in the harness XDG directories.
	if want, got := environmentValue(hostEnvironment, "HOME"), environmentValue(liveClaudeEnvironment(harness), "HOME"); want == "" || got != want ||
		got == environmentValue(harness.env, "HOME") {
		t.Fatalf("live Claude HOME = %q, host HOME = %q, harness HOME = %q", got, want, environmentValue(harness.env, "HOME"))
	}
	if got := environmentValue(liveClaudeEnvironment(harness), "XDG_STATE_HOME"); got != environmentValue(harness.env, "XDG_STATE_HOME") {
		t.Fatalf("live Claude XDG_STATE_HOME = %q, want harness value", got)
	}

	var config struct {
		MCPServers map[string]struct {
			Command string            `json:"command"`
			Args    []string          `json:"args"`
			Env     map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	data, err := os.ReadFile(filepath.Join(projectPath, ".mcp.json"))
	if err != nil || json.Unmarshal(data, &config) != nil {
		t.Fatalf("read installed .mcp.json: %v\n%s", err, data)
	}
	server, ok := config.MCPServers["teamup"]
	if !ok || server.Command != manager {
		t.Fatalf("installed Teamup MCP command = %q, want test-owned manager %q", server.Command, manager)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, server.Command, server.Args...)
	command.Dir = projectPath
	command.Env = liveClaudeEnvironment(harness)
	for key, value := range server.Env {
		command.Env = append(command.Env, key+"="+value)
	}
	// Claude supplies its own session UUID to MCP children.
	liveSessionID := uuid.NewString()
	command.Env = append(command.Env, "CLAUDE_CODE_SESSION_ID="+liveSessionID)
	stderr := &lockedBuffer{}
	command.Stderr = stderr
	stdin, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	// Stop the server on every path, including a failed assertion below.
	t.Cleanup(func() {
		_ = stdin.Close()
		cancel()
		_ = command.Wait()
	})
	write := func(message string) {
		if _, err := io.WriteString(stdin, message+"\n"); err != nil {
			t.Fatalf("write MCP message: %v; stderr=%s", err, stderr.String())
		}
	}
	write(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"teamup-test","version":"0"}}}`)
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 1<<20), 1<<20)
	var names []string
	for listed := false; !listed && scanner.Scan(); {
		var response struct {
			ID     int `json:"id"`
			Result struct {
				Tools []struct {
					Name string `json:"name"`
				} `json:"tools"`
			} `json:"result"`
		}
		if json.Unmarshal(scanner.Bytes(), &response) != nil {
			continue
		}
		switch response.ID {
		case 1:
			write(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
			write(`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`)
		case 2:
			for _, tool := range response.Result.Tools {
				names = append(names, tool.Name)
			}
			listed = true
		}
	}
	sort.Strings(names)
	want := "acknowledge archive_channel create_channel history inbox join leave message question_batch_submit question_batch_withdraw question_batches react_add react_remove reactions read_instructions room_snapshot send session_check session_event set_channel_agents set_instruction set_room_instructions status update_channel worker_add worker_clear worker_compact worker_conversation worker_message worker_remove"
	if strings.Join(names, " ") != want {
		t.Fatalf("Teamup MCP tools = %v, want %s; scan=%v stderr=%s", names, want, scanner.Err(), stderr.String())
	}

	// P1b containment: MCP initialization alone enrolls nothing. Listing the
	// room through the CLI must show no agent member.
	harness.mustRun(t, projectPath, "server", "up", "-d") // hold the server: reads never start it or extend its 200ms test idle timeout
	if _, err := decodeLiveRoster(
		[]byte(harness.mustRun(t, projectPath, "chat", "members", "--json")),
		[]byte(harness.mustRun(t, projectPath, "chat", "channels", "--json")), false); err != nil {
		t.Fatalf("initialization alone enrolled a member: %v; stderr=%s", err, stderr.String())
	}
	// P6: an unjoined conversation is refused and creates no member; an
	// explicit join enrolls and attaches it.
	await := func(id int) string {
		for scanner.Scan() {
			var response struct {
				ID int `json:"id"`
			}
			if json.Unmarshal(scanner.Bytes(), &response) == nil && response.ID == id {
				return scanner.Text()
			}
		}
		t.Fatalf("no response %d: %v; stderr=%s", id, scanner.Err(), stderr.String())
		return ""
	}
	write(fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"status","arguments":{"session_id":%q}}}`, liveSessionID))
	if refused := await(3); !strings.Contains(refused, `"isError":true`) || !strings.Contains(refused, "has not joined") {
		t.Fatalf("unjoined status = %s", refused)
	}
	if _, err := decodeLiveRoster(
		[]byte(harness.mustRun(t, projectPath, "chat", "members", "--json")),
		[]byte(harness.mustRun(t, projectPath, "chat", "channels", "--json")), false); err != nil {
		t.Fatalf("an unjoined call enrolled a member: %v; stderr=%s", err, stderr.String())
	}
	write(fmt.Sprintf(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"join","arguments":{"session_id":%q,"idempotency_key":"live-join"}}}`, liveSessionID))
	if joined := await(4); strings.Contains(joined, `"isError":true`) || !strings.Contains(joined, "joined_ready") {
		t.Fatalf("join = %s", joined)
	}
	waitForLiveRoster(t, harness, projectPath, true, stderr)
	// S1: after an explicit down, an attached connector's background traffic
	// (heartbeat, events, status) never restarts the server; it waits dormant.
	harness.mustRun(t, projectPath, "server", "down")
	time.Sleep(1500 * time.Millisecond)
	if status := harness.mustRun(t, projectPath, "server", "status"); statusField(status, "State") != "not_running" {
		t.Fatalf("background connector traffic restarted the server: %s; stderr=%s", status, stderr.String())
	}
	// A tool call is a use: it starts the server and the member reattaches.
	write(fmt.Sprintf(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"status","arguments":{"session_id":%q}}}`, liveSessionID))
	if status := await(5); strings.Contains(status, `"isError":true`) {
		t.Fatalf("status after down = %s", status)
	}
	waitForLiveRoster(t, harness, projectPath, true, stderr)
}

// waitForLiveRoster polls, with a bounded deadline, until the server is
// running and the room has exactly one BYOC agent (or none).
func waitForLiveRoster(t *testing.T, harness *runtimeHarness, projectPath string, wantAgent bool, stderr *lockedBuffer) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	var last string
	for time.Now().Before(deadline) {
		status, statusErr := harness.run(projectPath, nil, "server", "status", "--json")
		if statusErr == nil && strings.Contains(status, `"state":"running"`) {
			members, membersErr := harness.run(projectPath, nil, "chat", "members", "--json")
			channels, channelsErr := harness.run(projectPath, nil, "chat", "channels", "--json")
			if membersErr == nil && channelsErr == nil {
				if _, err := decodeLiveRoster([]byte(members), []byte(channels), wantAgent); err == nil {
					return
				} else {
					last = err.Error()
				}
			}
		} else {
			last = status
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("room did not reach running with agent=%v: %s; connector stderr=%s", wantAgent, last, stderr.String())
}

// Closing the MCP connection right after initialization must not leave the
// early bind's logical session behind to hold the on-demand server.
func TestClaudeEarlyBindCleansUpOnImmediateClose(t *testing.T) {
	testTeamupManager(t)
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "claude-early-close")
	harness.deferDown(t, projectPath)
	installClaudeConnector(t, harness, projectPath)
	var config struct {
		MCPServers map[string]struct {
			Command string            `json:"command"`
			Args    []string          `json:"args"`
			Env     map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	data, err := os.ReadFile(filepath.Join(projectPath, ".mcp.json"))
	if err != nil || json.Unmarshal(data, &config) != nil {
		t.Fatalf("read installed .mcp.json: %v", err)
	}
	server := config.MCPServers["teamup"]
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, server.Command, server.Args...)
	command.Dir = projectPath
	command.Env = liveClaudeEnvironment(harness)
	for key, value := range server.Env {
		command.Env = append(command.Env, key+"="+value)
	}
	command.Env = append(command.Env, "CLAUDE_CODE_SESSION_ID="+uuid.NewString())
	stderr := &lockedBuffer{}
	command.Stderr = stderr
	// Initialize, mark initialized, then end input at once: the connector
	// shuts down while its early bind may still be in setup.
	command.Stdin = strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"teamup-test","version":"0"}}}` + "\n" +
		`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n")
	command.Stdout = io.Discard
	if err := command.Run(); err != nil {
		t.Fatalf("connector did not exit cleanly after input closed: %v; stderr=%s", err, stderr.String())
	}
	// A known stopped server, or a running one whose agents are all offline,
	// means no logical session was left behind. Anything else, including a
	// failed or undecodable status, is not evidence of cleanup.
	deadline := time.Now().Add(10 * time.Second)
	for {
		output, statusErr := harness.run(projectPath, nil, "server", "status", "--json")
		var status struct {
			State string `json:"state"`
		}
		decodeErr := json.Unmarshal([]byte(output), &status)
		if statusErr == nil && decodeErr == nil && status.State == "not_running" {
			return
		}
		if statusErr == nil && decodeErr == nil && status.State == "running" && noAgentOnline(harness, projectPath) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("closed connector cleanup not confirmed: status=%s err=%v decode=%v; stderr=%s", output, statusErr, decodeErr, stderr.String())
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// With a channel instruction already set, a Claude BYOC agent's first room
// tool may be a send: it succeeds without a prior read, and its real-core
// result presents the current instruction.
func TestClaudeFirstSendPresentsChannelInstructions(t *testing.T) {
	testTeamupManager(t)
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "claude-first-send")
	harness.deferDown(t, projectPath)
	installClaudeConnector(t, harness, projectPath)
	harness.mustRun(t, projectPath, "server", "up", "-d") // hold the server: reads never start it or extend its 200ms test idle timeout
	roster, err := decodeLiveRoster(
		[]byte(harness.mustRun(t, projectPath, "chat", "members", "--json")),
		[]byte(harness.mustRun(t, projectPath, "chat", "channels", "--json")), false)
	if err != nil {
		t.Fatal(err)
	}
	harness.mustRun(t, projectPath, "server", "up", "-d")
	apiClient := newExternalAPIClient(externalStatus(t, harness, projectPath).SocketPath)
	operatorHandle, _ := externalOperator(t, apiClient, true)
	const instruction = "Reply in one sentence."
	code, body := apiClient.request(t, http.MethodPut, "/v1/channels/"+roster.globalID+"/instructions",
		`{"expected_revision":0,"text":"`+instruction+`"}`, operatorHandle, nil)
	if code != http.StatusOK {
		t.Fatalf("set instruction status=%d body=%s", code, body)
	}
	if code, _ = apiClient.request(t, http.MethodDelete, "/v1/session", "", operatorHandle, nil); code != http.StatusNoContent {
		t.Fatalf("close operator status=%d", code)
	}

	var config struct {
		MCPServers map[string]struct {
			Command string            `json:"command"`
			Args    []string          `json:"args"`
			Env     map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	data, err := os.ReadFile(filepath.Join(projectPath, ".mcp.json"))
	if err != nil || json.Unmarshal(data, &config) != nil {
		t.Fatalf("read installed .mcp.json: %v", err)
	}
	server := config.MCPServers["teamup"]
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, server.Command, server.Args...)
	command.Dir = projectPath
	command.Env = liveClaudeEnvironment(harness)
	for key, value := range server.Env {
		command.Env = append(command.Env, key+"="+value)
	}
	liveSessionID := uuid.NewString()
	command.Env = append(command.Env, "CLAUDE_CODE_SESSION_ID="+liveSessionID)
	stderr := &lockedBuffer{}
	command.Stderr = stderr
	stdin, _ := command.StdinPipe()
	stdout, _ := command.StdoutPipe()
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stdin.Close(); cancel(); _ = command.Wait() })
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 1<<20), 1<<20)
	call := func(id int, message string) []byte {
		t.Helper()
		if _, err := io.WriteString(stdin, message+"\n"); err != nil {
			t.Fatalf("write: %v; stderr=%s", err, stderr.String())
		}
		for scanner.Scan() {
			var response struct {
				ID int `json:"id"`
			}
			if json.Unmarshal(scanner.Bytes(), &response) == nil && response.ID == id {
				return append([]byte(nil), scanner.Bytes()...)
			}
		}
		t.Fatalf("no response %d: %v; stderr=%s", id, scanner.Err(), stderr.String())
		return nil
	}
	call(1, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"teamup-test","version":"0"}}}`)
	if _, err := io.WriteString(stdin, `{"jsonrpc":"2.0","method":"notifications/initialized"}`+"\n"); err != nil {
		t.Fatal(err)
	}
	if joined := call(5, fmt.Sprintf(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"join","arguments":{"session_id":%q,"idempotency_key":"live-join"}}}`, liveSessionID)); bytes.Contains(joined, []byte(`"isError":true`)) {
		t.Fatalf("join = %s", joined)
	}
	send := fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"send","arguments":{"session_id":%q,"idempotency_key":"first-send","channel_id":%q,"recipient_member_ids":[%q],"text":"first"}}}`,
		liveSessionID, roster.globalID, roster.humanID)
	var result struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			StructuredContent json.RawMessage `json:"structuredContent"`
		} `json:"result"`
	}
	raw := call(2, send)
	if err := json.Unmarshal(raw, &result); err != nil || result.Result.IsError ||
		len(result.Result.Content) != 1 || result.Result.Content[0].Type != "text" || result.Result.StructuredContent != nil {
		t.Fatalf("first send failed: %s; stderr=%s", raw, stderr.String())
	}
	_, updates := parseBlackboxToolText(t, result.Result.Content[0].Text)
	if len(updates) != 1 || updates[0]["text"] != instruction {
		t.Fatalf("first send did not present the channel instruction: %s", raw)
	}
}

// The owner's /resume zombie, model-free: a bound Claude BYOC process whose
// conversation switches must leave the room and stay out, with no session
// re-created by its delivery pump or heartbeat.
func TestClaudeConversationSwitchLeavesNoZombieMember(t *testing.T) {
	testTeamupManager(t)
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "claude-switch-zombie")
	harness.deferDown(t, projectPath)
	installClaudeConnector(t, harness, projectPath)
	var config struct {
		MCPServers map[string]struct {
			Command string            `json:"command"`
			Args    []string          `json:"args"`
			Env     map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	data, err := os.ReadFile(filepath.Join(projectPath, ".mcp.json"))
	if err != nil || json.Unmarshal(data, &config) != nil {
		t.Fatalf("read installed .mcp.json: %v", err)
	}
	server := config.MCPServers["teamup"]
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, server.Command, server.Args...)
	command.Dir = projectPath
	command.Env = liveClaudeEnvironment(harness)
	for key, value := range server.Env {
		command.Env = append(command.Env, key+"="+value)
	}
	liveSessionID := uuid.NewString()
	command.Env = append(command.Env, "CLAUDE_CODE_SESSION_ID="+liveSessionID)
	// A disposable, never-contacted messaging socket selects the
	// session-message profile, whose polling delivery pump drove the zombie.
	socketDirectory, err := os.MkdirTemp("", "tu-msg-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDirectory) })
	listener, err := net.Listen("unix", filepath.Join(socketDirectory, "s"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	command.Env = append(command.Env,
		"CLAUDE_CODE_MESSAGING_SOCKET="+filepath.Join(socketDirectory, "s"),
		"CLAUDE_CODE_MESSAGING_TOKEN=test-token")
	stderr := &lockedBuffer{}
	command.Stderr = stderr
	stdin, _ := command.StdinPipe()
	stdout, _ := command.StdoutPipe()
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stdin.Close(); cancel(); _ = command.Wait() })
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 1<<20), 1<<20)
	call := func(id int, message string) string {
		t.Helper()
		if _, err := io.WriteString(stdin, message+"\n"); err != nil {
			t.Fatalf("write: %v; stderr=%s", err, stderr.String())
		}
		for scanner.Scan() {
			var response struct {
				ID int `json:"id"`
			}
			if json.Unmarshal(scanner.Bytes(), &response) == nil && response.ID == id {
				return scanner.Text()
			}
		}
		t.Fatalf("no response %d: %v; stderr=%s", id, scanner.Err(), stderr.String())
		return ""
	}
	call(1, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"teamup-test","version":"0"}}}`)
	if _, err := io.WriteString(stdin, `{"jsonrpc":"2.0","method":"notifications/initialized"}`+"\n"); err != nil {
		t.Fatal(err)
	}
	if joined := call(2, fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"join","arguments":{"session_id":%q,"idempotency_key":"live-join"}}}`, liveSessionID)); strings.Contains(joined, `"isError":true`) {
		t.Fatalf("join = %s", joined)
	}
	waitForLiveRoster(t, harness, projectPath, true, stderr)
	before, err := decodeLiveRoster(
		[]byte(harness.mustRun(t, projectPath, "chat", "members", "--json")),
		[]byte(harness.mustRun(t, projectPath, "chat", "channels", "--json")), true)
	if err != nil {
		t.Fatal(err)
	}

	switched := call(3, fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"session_check","arguments":{"native_subject":%q}}}`, uuid.NewString()))
	// P6: the switch is recorded and takes the previous conversation offline.
	if strings.Contains(switched, `"isError":true`) || !strings.Contains(switched, `"matched":true`) {
		t.Fatalf("conversation switch = %s", switched)
	}
	// A late call naming the switched-away conversation is refused and must
	// not reattach it (the watch below proves it stays offline).
	if late := call(4, fmt.Sprintf(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"status","arguments":{"session_id":%q}}}`, liveSessionID)); !strings.Contains(late, `"isError":true`) || !strings.Contains(late, "not the conversation") {
		t.Fatalf("late call for the switched-away conversation = %s", late)
	}
	// The exact original member must go offline and stay offline across the
	// pump's polling and reconnect backoff, with no presence demand held and
	// no replacement agent member created.
	offline := func() (bool, string) {
		members, err := harness.run(projectPath, nil, "chat", "members", "--json")
		if err != nil {
			return false, err.Error()
		}
		var page struct {
			Members []struct {
				ID       string `json:"id"`
				Kind     string `json:"kind"`
				Presence string `json:"presence"`
			} `json:"members"`
		}
		if json.Unmarshal([]byte(members), &page) != nil {
			return false, members
		}
		agents := 0
		for _, member := range page.Members {
			if member.Kind != "agent" {
				continue
			}
			agents++
			if member.ID != before.agentID || member.Presence != "offline" {
				return false, members
			}
		}
		if agents != 1 {
			return false, members
		}
		return true, members
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if ok, _ := offline(); ok {
			break
		}
		if time.Now().After(deadline) {
			_, members := offline()
			t.Fatalf("switched-away member did not go offline: %s; stderr=%s", members, stderr.String())
		}
		time.Sleep(100 * time.Millisecond)
	}
	watch := time.Now().Add(6 * time.Second)
	for time.Now().Before(watch) {
		if ok, members := offline(); !ok {
			t.Fatalf("switched-away member came back: %s; stderr=%s", members, stderr.String())
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// noAgentOnline reports whether every agent member is offline, read through
// the CLI against an already running server.
func noAgentOnline(harness *runtimeHarness, projectPath string) bool {
	output, err := harness.run(projectPath, nil, "chat", "members", "--json")
	if err != nil {
		return false
	}
	var page struct {
		Members []struct {
			Kind     string `json:"kind"`
			Presence string `json:"presence"`
		} `json:"members"`
	}
	if json.Unmarshal([]byte(output), &page) != nil {
		return false
	}
	for _, member := range page.Members {
		if member.Kind == "agent" && member.Presence != "offline" {
			return false
		}
	}
	return true
}

// claudeMCPProcess is one installed Teamup MCP process for a Claude session.
type claudeMCPProcess struct {
	t       *testing.T
	command *exec.Cmd
	stdin   io.WriteCloser
	scanner *bufio.Scanner
	stderr  *lockedBuffer
	cancel  context.CancelFunc
}

func startClaudeMCP(t *testing.T, harness *runtimeHarness, projectPath, sessionID string) *claudeMCPProcess {
	t.Helper()
	var config struct {
		MCPServers map[string]struct {
			Command string            `json:"command"`
			Args    []string          `json:"args"`
			Env     map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	data, err := os.ReadFile(filepath.Join(projectPath, ".mcp.json"))
	if err != nil || json.Unmarshal(data, &config) != nil {
		t.Fatalf("read installed .mcp.json: %v", err)
	}
	server := config.MCPServers["teamup"]
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	command := exec.CommandContext(ctx, server.Command, server.Args...)
	command.Dir = projectPath
	command.Env = liveClaudeEnvironment(harness)
	for key, value := range server.Env {
		command.Env = append(command.Env, key+"="+value)
	}
	command.Env = append(command.Env, "CLAUDE_CODE_SESSION_ID="+sessionID)
	process := &claudeMCPProcess{t: t, command: command, stderr: &lockedBuffer{}, cancel: cancel}
	command.Stderr = process.stderr
	if process.stdin, err = command.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(process.stop)
	process.scanner = bufio.NewScanner(stdout)
	process.scanner.Buffer(make([]byte, 1<<20), 1<<20)
	return process
}

func (process *claudeMCPProcess) call(id int, message string) string {
	process.t.Helper()
	if _, err := io.WriteString(process.stdin, message+"\n"); err != nil {
		process.t.Fatalf("write MCP message: %v; stderr=%s", err, process.stderr.String())
	}
	for process.scanner.Scan() {
		var response struct {
			ID int `json:"id"`
		}
		if json.Unmarshal(process.scanner.Bytes(), &response) == nil && response.ID == id {
			return process.scanner.Text()
		}
	}
	process.t.Fatalf("no response %d; stderr=%s", id, process.stderr.String())
	return ""
}

// stop closes stdin, as Claude does on exit, and kills the process only if it
// has not exited on its own.
func (process *claudeMCPProcess) stop() {
	_ = process.stdin.Close()
	done := make(chan struct{})
	go func() { _ = process.command.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		process.cancel()
		<-done
	}
	process.cancel()
}

// agentOnline reports whether some agent member is present (not offline).
func agentOnline(harness *runtimeHarness, projectPath string) bool {
	output, err := harness.run(projectPath, nil, "chat", "members", "--json")
	if err != nil {
		return false
	}
	var page struct {
		Members []struct {
			Kind     string `json:"kind"`
			Presence string `json:"presence"`
		} `json:"members"`
	}
	if json.Unmarshal([]byte(output), &page) != nil {
		return false
	}
	for _, member := range page.Members {
		if member.Kind == "agent" && member.Presence != "offline" {
			return true
		}
	}
	return false
}

func waitUntil(t *testing.T, what string, check func() bool, stderr *lockedBuffer) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if check() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("%s never happened; connector stderr=%s", what, stderr.String())
}

// A joined conversation whose MCP process restarts is back online with no
// Teamup tool call: the new process reattaches the startup conversation from
// Claude's environment, looking only for the running server.
func TestClaudeRestartedConnectorReattachesWithoutAToolCall(t *testing.T) {
	testTeamupManager(t)
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "claude-restart-reattach")
	harness.deferDown(t, projectPath)
	installClaudeConnector(t, harness, projectPath)
	sessionID := uuid.NewString()

	first := startClaudeMCP(t, harness, projectPath, sessionID)
	first.call(1, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"teamup-test","version":"0"}}}`)
	if joined := first.call(2, fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"join","arguments":{"session_id":%q,"idempotency_key":"restart-join"}}}`, sessionID)); strings.Contains(joined, `"isError":true`) {
		t.Fatalf("join = %s", joined)
	}
	waitUntil(t, "joined member online", func() bool { return agentOnline(harness, projectPath) }, first.stderr)
	first.stop()
	waitUntil(t, "member offline after the process exits", func() bool { return noAgentOnline(harness, projectPath) }, first.stderr)

	// The restarted process gets no tool call, not even initialize.
	second := startClaudeMCP(t, harness, projectPath, sessionID)
	waitUntil(t, "restarted member online without a tool call", func() bool { return agentOnline(harness, projectPath) }, second.stderr)
}

// A conversation that never joined stays out of the room when its MCP process
// starts; the startup reattach never enrolls it.
func TestClaudeStartupReattachNeverEnrolls(t *testing.T) {
	testTeamupManager(t)
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "claude-startup-no-enroll")
	harness.deferDown(t, projectPath)
	installClaudeConnector(t, harness, projectPath)
	harness.mustRun(t, projectPath, "server", "ensure")
	process := startClaudeMCP(t, harness, projectPath, uuid.NewString())
	time.Sleep(3 * time.Second)
	harness.mustRun(t, projectPath, "server", "up", "-d") // hold the server: reads never start it or extend its 200ms test idle timeout
	if _, err := decodeLiveRoster(
		[]byte(harness.mustRun(t, projectPath, "chat", "members", "--json")),
		[]byte(harness.mustRun(t, projectPath, "chat", "channels", "--json")), false); err != nil {
		t.Fatalf("startup enrolled an unjoined conversation: %v; stderr=%s", err, process.stderr.String())
	}
}
