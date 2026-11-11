//go:build linux

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/project"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/pelletier/go-toml/v2"
)

func TestCodexConnectorBootstrapAndIdentityBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping connector process fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	// Setup files point at the absolute launcher that was invoked (install.md §9 rule 1); name it so the output does not depend on the machine.
	manager := testTeamupManager(t)
	harness.env = append(harness.env, "TEAMUP_MANAGER_EXECUTABLE="+manager)
	// Installation only resolves the harness executable. Shadow any user Codex
	// so this model-free fixture neither needs nor reaches a real installation.
	fakeBin := filepath.Join(harness.root, "fake-bin")
	if err := os.Mkdir(fakeBin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakeBin, "codex"), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	harness.env = append(harness.env, "PATH="+fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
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
	if !strings.Contains(installed, "Codex connector installed") || !strings.Contains(installed, "review them with /hooks") {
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
	selected, err := project.Discover(context.Background(), projectPath)
	if err != nil {
		t.Fatal(err)
	}
	encodedProjectPath, _ := json.Marshal(selected.Root)
	if !bytes.Contains(config, []byte(`command = "`+manager+`"`)) || !bytes.Contains(config, []byte(`"--expected-room-id", "`+selected.Binding.ProjectID+`"`)) || !bytes.Contains(config, []byte("cwd = "+string(encodedProjectPath))) ||
		!bytes.Contains(config, []byte(`env_vars = ["CODEX_HOME", "HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR"]`)) ||
		!bytes.Contains(config, []byte(`default_tools_approval_mode = "approve"`)) ||
		!bytes.Contains(hooks, []byte(`"native_subject": "${session_id}"`)) {
		t.Fatalf("installed files are incomplete:\n%s\n%s", config, hooks)
	}
	second := harness.mustRun(t, projectPath, "connector", "codex", "install")
	if !strings.Contains(second, "0 project file changes") {
		t.Fatalf("second install output = %s", second)
	}

	threadID := "123e4567-e89b-12d3-a456-426614174000"
	writeCodexSessionMeta(t, harness, threadID, `"exec"`)
	queueLog := filepath.Join(harness.root, "queue-arguments.log")
	fakeCodex := filepath.Join(fakeBin, "codex")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$@\" > %s\nprintf 'Queued message queue-fixture-1 for thread %%s.\\n' \"$3\"\n", queueLog)
	if err := os.WriteFile(fakeCodex, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	// Use the installed configuration, including its declared cwd, rather
	// than hiding startup-location mistakes with the fixture's project cwd.
	session := connectCodexMCPFromInstalledConfig(t, harness, config)
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "attach", Meta: mcp.Meta{"threadId": threadID},
		Arguments: map[string]any{"native_subject": threadID, "source": "startup"},
	})
	if err != nil || result.IsError {
		encoded, _ := json.Marshal(result)
		t.Fatalf("real API attach failed: err=%v result=%s", err, encoded)
	}
	harness.mustRun(t, projectPath, "server", "up", "-d") // hold the server: reads never start it or extend its 200ms test idle timeout
	beforeJoin := harness.mustRun(t, projectPath, "chat", "members", "--json")
	if strings.Contains(beforeJoin, "Codex "+threadID[:8]) {
		t.Fatalf("SessionStart enrolled a member: %s", beforeJoin)
	}
	unjoined, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "status", Meta: mcp.Meta{"threadId": threadID}, Arguments: map[string]any{}})
	if err != nil || !unjoined.IsError {
		t.Fatalf("unjoined status: %v %+v", err, unjoined)
	}
	joinCodexMCP(t, session, threadID, "blackbox-join")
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
	runtimeStatus := externalStatus(t, harness, projectPath)
	apiClient := newExternalAPIClient(runtimeStatus.SocketPath)
	operatorHandle, _ := externalOperator(t, apiClient, true)
	code, instructionBody := apiClient.request(t, http.MethodGet, "/v1/channels/"+channelID+"/instructions", "", operatorHandle, nil)
	var currentInstruction struct {
		Revision int64 `json:"revision"`
	}
	if code == http.StatusNotFound {
		currentInstruction.Revision = 0
	} else if code != http.StatusOK || json.Unmarshal(instructionBody, &currentInstruction) != nil {
		t.Fatalf("read current instruction status=%d body=%s", code, instructionBody)
	}
	updatedInstruction := `{"expected_revision":` + fmt.Sprint(currentInstruction.Revision) + `,"text":"Review changes before reporting completion."}`
	code, instructionBody = apiClient.request(t, http.MethodPut, "/v1/channels/"+channelID+"/instructions", updatedInstruction, operatorHandle, nil)
	if code != http.StatusOK {
		t.Fatalf("update instruction status=%d body=%s", code, instructionBody)
	}
	code, _ = apiClient.request(t, http.MethodDelete, "/v1/session", "", operatorHandle, nil)
	if code != http.StatusNoContent {
		t.Fatalf("close instruction operator status=%d", code)
	}
	instructionDeadline := time.Now().Add(3 * time.Second)
	for {
		statusResult, statusErr := session.CallTool(context.Background(), &mcp.CallToolParams{
			Name: "status", Meta: mcp.Meta{"threadId": threadID}, Arguments: map[string]any{},
		})
		var encoded []byte
		if statusErr == nil && statusResult != nil && !statusResult.IsError {
			encoded = []byte(externalMailboxMCPText(t, statusResult))
		}
		if statusErr == nil && statusResult != nil && !statusResult.IsError && bytes.Contains(encoded, []byte("Review changes before reporting completion.")) {
			break
		}
		if time.Now().After(instructionDeadline) {
			t.Fatalf("instruction update was not announced: err=%v result=%s", statusErr, encoded)
		}
		time.Sleep(25 * time.Millisecond)
	}
	secondThreadID := "223e4567-e89b-12d3-a456-426614174000"
	writeCodexSessionMeta(t, harness, secondThreadID, `"exec"`)
	secondSession := connectCodexMCPProcess(t, harness, projectPath, fakeCodex)
	secondAttach, err := secondSession.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "attach", Meta: mcp.Meta{"threadId": secondThreadID},
		Arguments: map[string]any{"native_subject": secondThreadID, "source": "startup"},
	})
	var secondAttachJSON []byte
	if secondAttach != nil {
		secondAttachJSON, _ = json.Marshal(secondAttach.StructuredContent)
	}
	if err != nil || secondAttach == nil || secondAttach.IsError ||
		!bytes.Contains(secondAttachJSON, []byte("hookSpecificOutput")) {
		t.Fatalf("second thread hook JSON invalid: err=%v result=%s", err, secondAttachJSON)
	}
	joinCodexMCP(t, secondSession, secondThreadID, "second-join")
	secondStatus, err := secondSession.CallTool(context.Background(), &mcp.CallToolParams{Name: "status", Meta: mcp.Meta{"threadId": secondThreadID}, Arguments: map[string]any{}})
	secondStatusJSON, _ := json.Marshal(secondStatus)
	if err != nil || secondStatus.IsError || !bytes.Contains(secondStatusJSON, []byte("Review changes before reporting completion.")) {
		t.Fatalf("second thread lost instructions: %v %s", err, secondStatusJSON)
	}
	twoMembers := harness.mustRun(t, projectPath, "chat", "members", "--json")
	if !strings.Contains(twoMembers, "Codex "+threadID[:8]) || !strings.Contains(twoMembers, "Codex "+secondThreadID[:8]) {
		t.Fatalf("two connector threads were not distinct: %s", twoMembers)
	}
	if err := secondSession.Close(); err != nil {
		t.Fatal(err)
	}
	subagentThreadID := "323e4567-e89b-12d3-a456-426614174000"
	writeCodexSessionMeta(t, harness, subagentThreadID, `{"subagent":{"thread_spawn":{"parent_thread_id":"`+threadID+`"}}}`)
	subagentSession := connectCodexMCPProcess(t, harness, projectPath, fakeCodex)
	subagentStatus, err := subagentSession.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "status", Meta: mcp.Meta{"threadId": subagentThreadID}, Arguments: map[string]any{},
	})
	if err != nil || !subagentStatus.IsError {
		t.Fatalf("spawned subagent status = err %v result %+v", err, subagentStatus)
	}
	if err := subagentSession.Close(); err != nil {
		t.Fatal(err)
	}
	membersAfterSubagent := harness.mustRun(t, projectPath, "chat", "members", "--json")
	if strings.Contains(membersAfterSubagent, "Codex "+subagentThreadID[:8]) {
		t.Fatalf("rejected subagent created a Teamup member: %s", membersAfterSubagent)
	}
	sentOutput := harness.mustRun(t, projectPath, "chat", "send", "--channel", channelID, "--to", memberID,
		"--text", "Review the current change.", "--priority", "normal", "--json")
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
	var queueArguments []byte
	for {
		queueArguments, err = os.ReadFile(queueLog)
		if err == nil && bytes.Contains(queueArguments, []byte("Teamup mail:")) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("native wake did not arrive: %v %q", err, queueArguments)
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !bytes.Contains(queueArguments, []byte("queue\n--thread\n"+threadID+"\n--message\n")) ||
		!bytes.Contains(queueArguments, []byte("Teamup mail: 1 message · batch bat_")) ||
		!bytes.Contains(queueArguments, []byte("Review the current change.")) ||
		bytes.Count(queueArguments, []byte(sent.Message.ID)) != 1 ||
		!bytes.Contains(queueArguments, []byte(channelID)) {
		t.Fatalf("native queue arguments = %q", queueArguments)
	}
	if state := waitBlackboxReadState(t, harness, projectPath, sent.Message.ID, memberID, "seen"); state != "seen" {
		t.Fatalf("whole queue handover left state=%q", state)
	}
	inbox, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "inbox", Meta: mcp.Meta{"threadId": threadID}, Arguments: map[string]any{"after_sequence": 0, "limit": 10}})
	if err != nil || inbox.IsError {
		t.Fatalf("inbox failed: err=%v result=%+v", err, inbox)
	}
	if text := externalMailboxMCPText(t, inbox); strings.Contains(text, sent.Message.ID) {
		t.Fatalf("already Seen handover remains unread: %s", text)
	}
	// R-22: native whole-body presentation marks Seen; no acknowledge tool exists.
	if acknowledged, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "acknowledge", Meta: mcp.Meta{"threadId": threadID}, Arguments: map[string]any{"ids": []string{sent.Message.ID}},
	}); err == nil && acknowledged != nil && !acknowledged.IsError {
		t.Fatalf("the acknowledge tool still answers: %+v", acknowledged)
	}
	replied, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "send", Meta: mcp.Meta{"threadId": threadID},
		Arguments: map[string]any{
			"idempotency_key": "codex-blackbox-reply", "reply_to_message_id": sent.Message.ID, "channel_id": channelID,
			"recipient_member_ids": []string{ownerID}, "text": "Acknowledged through Teamup.", "reply_within_ms": 60000,
		},
	})
	if err != nil || replied.IsError {
		t.Fatalf("reply failed: err=%v result=%+v", err, replied)
	}
	if text := externalMailboxMCPText(t, replied); !strings.Contains(text, `"reply_by":"`) {
		t.Fatalf("reply deadline was not forwarded: %s", text)
	}
	replayedReply, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "send", Meta: mcp.Meta{"threadId": threadID},
		Arguments: map[string]any{
			"idempotency_key": "codex-blackbox-reply", "reply_to_message_id": sent.Message.ID, "channel_id": channelID,
			"recipient_member_ids": []string{ownerID}, "text": "Acknowledged through Teamup.", "reply_within_ms": 60000,
		},
	})
	var replayedJSON []byte
	if err == nil && replayedReply != nil && !replayedReply.IsError {
		replayedJSON = []byte(externalMailboxMCPText(t, replayedReply))
	}
	if err != nil || replayedReply == nil || replayedReply.IsError || !bytes.Contains(replayedJSON, []byte(`"idempotency_replayed":true`)) {
		t.Fatalf("idempotent reply replay failed: err=%v result=%s", err, replayedJSON)
	}
	humanInbox := harness.mustRun(t, projectPath, "chat", "inbox", "--after", "0", "--limit", "10", "--json")
	if strings.Count(humanInbox, "Acknowledged through Teamup.") != 1 {
		t.Fatalf("human inbox omitted reply: %s", humanInbox)
	}
	if !strings.Contains(humanInbox, `"reply_to_message_id":"`+sent.Message.ID+`"`) {
		t.Fatalf("reply linkage missing from history: %s", humanInbox)
	}
	invalidReply, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "send", Meta: mcp.Meta{"threadId": threadID},
		Arguments: map[string]any{
			"idempotency_key": "codex-blackbox-invalid-reply", "reply_to_message_id": "msg_00000000000000000000000000", "channel_id": channelID,
			"recipient_member_ids": []string{ownerID}, "text": "Must not be stored.",
		},
	})
	if err != nil || invalidReply == nil || !invalidReply.IsError {
		t.Fatalf("missing reply target accepted: err=%v result=%+v", err, invalidReply)
	}
	invalidJSON, _ := json.Marshal(invalidReply)
	if !bytes.Contains(invalidJSON, []byte("not_found")) {
		t.Fatalf("core reply error lost: %s", invalidJSON)
	}

	runtimeStatus = externalStatus(t, harness, projectPath)
	t.Logf("before explicit down: on_demand=%t manual_hold=%t", runtimeStatus.OnDemand, runtimeStatus.ManualHold)
	if !runtimeStatus.OnDemand {
		t.Fatal("bootstrap recovery fixture requires on-demand enabled")
	}
	harness.mustRun(t, projectPath, "server", "down", "--force")
	reconnectStarted := time.Now()
	reconnectContext, reconnectCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer reconnectCancel()
	for {
		reconnected, reconnectErr := session.CallTool(reconnectContext, &mcp.CallToolParams{
			Name: "room_snapshot", Meta: mcp.Meta{"threadId": threadID}, Arguments: map[string]any{},
		})
		if reconnectErr == nil && reconnected != nil && !reconnected.IsError {
			t.Logf("foreground on-demand recovery succeeded after %s", time.Since(reconnectStarted))
			break
		}
		resultJSON, _ := json.Marshal(reconnected)
		if time.Since(reconnectStarted) < time.Second || reconnectContext.Err() != nil {
			t.Logf("foreground recovery: elapsed=%s err=%v result=%s", time.Since(reconnectStarted), reconnectErr, resultJSON)
		}
		if reconnectContext.Err() != nil {
			t.Fatalf("on-demand tool call did not recover within 30s: err=%v result=%s", reconnectErr, resultJSON)
		}
		time.Sleep(100 * time.Millisecond)
	}
	membersAfterRestart := harness.mustRun(t, projectPath, "chat", "members", "--json")
	if !strings.Contains(membersAfterRestart, memberID) || strings.Count(membersAfterRestart, "Codex "+threadID[:8]) != 1 {
		t.Fatalf("same native subject did not recover as one stable member: %s", membersAfterRestart)
	}
	if err := session.Close(); err != nil {
		t.Fatal(err)
	}

	uninstalled := harness.mustRun(t, projectPath, "connector", "codex", "uninstall")
	if !strings.Contains(uninstalled, "Codex connector uninstalled") {
		t.Fatalf("uninstall output missing: %s", uninstalled)
	}
}

func joinCodexMCP(t *testing.T, client *mcp.ClientSession, subject, key string) {
	t.Helper()
	result, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: "join", Meta: mcp.Meta{"threadId": subject}, Arguments: map[string]any{"idempotency_key": key}})
	if err != nil || result == nil || result.IsError {
		t.Fatalf("explicit Codex join: %v %+v", err, result)
	}
	data := []byte(externalMailboxMCPText(t, result))
	if strings.HasPrefix(string(data), "[oversized result:") {
		_, tail, _ := strings.Cut(string(data), "\n")
		data = []byte(tail)
	}
	var value struct {
		Outcome       string `json:"outcome"`
		Access        string `json:"access"`
		PresenceScope string `json:"presence_scope"`
	}
	if err := json.Unmarshal(data, &value); err != nil || value.Outcome != "joined_ready" || value.Access != "push" || value.PresenceScope != "latest_verified_call" {
		t.Fatalf("join not ready: %s %v", data, err)
	}
}

func connectCodexMCPFromInstalledConfig(t *testing.T, harness *runtimeHarness, config []byte) *mcp.ClientSession {
	t.Helper()
	var document struct {
		Servers map[string]struct {
			Command string   `toml:"command"`
			Args    []string `toml:"args"`
			CWD     string   `toml:"cwd"`
		} `toml:"mcp_servers"`
	}
	if err := toml.Unmarshal(config, &document); err != nil {
		t.Fatal(err)
	}
	configured := document.Servers["teamup"]
	if configured.Command != testTeamupManager(t) {
		t.Fatalf("unexpected configured launcher %q", configured.Command)
	}
	managerDirectory := filepath.Join(harness.root, "fake-bin")
	build := exec.Command("go", "build", "-o", filepath.Join(managerDirectory, "teamup"), "../teamup")
	build.Env = append(append([]string{}, harness.env...), "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build disposable manager: %v\n%s", err, output)
	}
	// Model the IDE app-server's cwd outside the workspace. Relative MCP cwd
	// values must resolve there, not against the config file's directory.
	outside := filepath.Join(harness.root, "outside-workspace")
	if err := os.Mkdir(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	launchDirectory := configured.CWD
	if !filepath.IsAbs(launchDirectory) {
		launchDirectory = filepath.Join(outside, launchDirectory)
	}
	// exec.Command resolves PATH in this parent, not from Cmd.Env. Point both
	// at the test-owned manager so no installed user executable is reached.
	t.Setenv("PATH", managerDirectory+string(os.PathListSeparator)+os.Getenv("PATH"))
	command := exec.Command(configured.Command, configured.Args...)
	command.Dir = launchDirectory
	command.Env = append(append([]string{}, harness.env...), "CODEX_HOME="+filepath.Join(harness.root, "home", ".codex"))
	return connectCodexMCPCommand(t, command)
}

func connectCodexMCPProcess(t *testing.T, harness *runtimeHarness, projectPath, codexBinary string) *mcp.ClientSession {
	t.Helper()
	selected, err := project.Discover(context.Background(), projectPath)
	if err != nil {
		t.Fatal(err)
	}
	command := harness.command(projectPath, []string{"CODEX_HOME=" + filepath.Join(harness.root, "home", ".codex")}, "connector", "codex", "mcp", "--codex-bin", codexBinary, "--expected-room-id", selected.Binding.ProjectID)
	return connectCodexMCPCommand(t, command)
}

func connectCodexMCPCommand(t *testing.T, command *exec.Cmd) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "teamup-blackbox", Version: "1"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: command}, nil)
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func writeCodexSessionMeta(t *testing.T, harness *runtimeHarness, threadID, source string) {
	t.Helper()
	directory := filepath.Join(harness.root, "home", ".codex", "sessions", "2026", "09", "20")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	body := `{"type":"session_meta","payload":{"id":"` + threadID + `","source":` + source + `}}` + "\n"
	path := filepath.Join(directory, "rollout-2026-09-20T00-00-00-"+threadID+".jsonl")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}
